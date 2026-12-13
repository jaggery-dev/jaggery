package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/housekey"
)

func TestCertificateForPicksByName(t *testing.T) {
	h, err := housekey.New(1, "nas", t0)
	if err != nil {
		t.Fatal(err)
	}
	names := func(n string) bool { return n == "jaggery.local" || n == "ai.local" || n == "chat.local" }
	get := certificateFor(func() *housekey.House { return h }, names, func() time.Time { return t0 })
	cases := []struct {
		sni, want string // want: the certificate's name, or "refused"
	}{
		{"ai.local", "ai.local"},
		{"AI.local.", "ai.local"},
		{"chat.local", "chat.local"},
		{"", "jaggery.local"},
		{"nas.local", "refused"},
		{"example.com", "refused"},
	}
	for _, c := range cases {
		cert, err := get(&tls.ClientHelloInfo{ServerName: c.sni})
		got := "refused"
		if err == nil {
			got = cert.Leaf.DNSNames[0]
		}
		if got != c.want {
			t.Errorf("SNI %q: %s, want %s", c.sni, got, c.want)
		}
	}
	rootOnly := certificateFor(func() *housekey.House { return h.RootOnly() }, names, func() time.Time { return t0 })
	if _, err := rootOnly(&tls.ClientHelloInfo{ServerName: "ai.local"}); err == nil {
		t.Error("a machine without the house key gave a certificate")
	}
}

func TestLeafCacheRenewsAndFollowsTheRoot(t *testing.T) {
	a, _ := housekey.New(1, "nas", t0)
	b, _ := housekey.New(2, "nas", t0)
	c := &leafCache{certs: map[string]*tls.Certificate{}}
	first, _ := c.get(a, "ai.local", t0)
	if again, _ := c.get(a, "ai.local", t0.Add(59*24*time.Hour)); again != first {
		t.Error("made a new certificate with 31 days left")
	}
	if renewed, _ := c.get(a, "ai.local", t0.Add(61*24*time.Hour)); renewed == first {
		t.Error("kept a certificate with 29 days left")
	}
	other, _ := c.get(b, "ai.local", t0.Add(61*24*time.Hour))
	if err := other.Leaf.CheckSignatureFrom(mustParseCert(t, b.Cert)); err != nil {
		t.Errorf("after the root changed, the certificate isn't from the new house key: %v", err)
	}
}

func mustParseCert(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Port 443 serves the LAN server's own handler, to a client that trusts only
// the house root, over HTTP/1.1.
func TestServeHTTPSSharesTheAgentHandler(t *testing.T) {
	h, _ := housekey.New(1, "nas", time.Now())
	houseNow.Store(h)
	defer houseNow.Store(nil)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s over %s, tls %v", r.Host, r.Proto, r.TLS != nil)
	})}
	defer server.Close()

	probe := httptest.NewUnstartedServer(nil)
	port := probe.Listener.Addr().(*net.TCPAddr).Port
	probe.Listener.Close()
	cfg := httpsTLS()
	cfg.GetCertificate = certificateFor(houseNow.Load, func(n string) bool { return n == "ai.local" }, time.Now)
	if err := serveHTTPS(server, port, cfg); err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(h.RootCert())
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", port))
		},
	}}
	resp, err := client.Get("https://ai.local/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := string(body); got != "ai.local over HTTP/1.1, tls true" {
		t.Errorf("got %q", got)
	}
	if _, err := client.Get("https://nas.local/"); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Errorf("a name the house doesn't answer for: %v", err)
	}
}
