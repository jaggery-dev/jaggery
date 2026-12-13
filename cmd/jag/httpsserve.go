package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaggery-dev/jaggery/internal/discovery"
	"github.com/jaggery-dev/jaggery/internal/housekey"
)

// HTTPS on the house's names (T2 of tech-specs/local-https.md). Every
// machine holding the house key listens on 443 with the same handler as
// port 80, and signs a certificate for each name the house answers for the
// first time it is asked: jaggery.local, ai.local and the app names. Any
// key holder serves them, not just the name holder, so a phone whose cache
// still points at the last holder gets a good certificate too. Nothing
// redirects to HTTPS and there is no HSTS (decision 2).

const httpsPort = 443

var (
	// houseNow is the house root this machine keeps, refreshed every scan.
	houseNow atomic.Pointer[housekey.House]
	// servesHTTPS: the agent listens on 443.
	servesHTTPS atomic.Bool
	// lanServer is the agent's LAN server, which 443 shares with 80.
	lanServer *http.Server
	// issued holds the certificates this machine made, in memory only:
	// they never leave it, and a restart makes new ones.
	issued = &leafCache{certs: map[string]*tls.Certificate{}}
)

// leafCache keeps one certificate per name, for the current house key.
type leafCache struct {
	mu    sync.Mutex
	root  string
	certs map[string]*tls.Certificate
}

// get returns a certificate for name, making one when there is none, when
// fewer than 30 days are left, or when the house's root changed.
func (c *leafCache) get(h *housekey.House, name string, now time.Time) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fp := h.Info().Fingerprint; fp != c.root {
		c.root, c.certs = fp, map[string]*tls.Certificate{}
	}
	if cert, ok := c.certs[name]; ok && cert.Leaf.NotAfter.Sub(now) > housekey.Renew {
		return cert, nil
	}
	cert, err := h.Issue(name, now)
	if err != nil {
		return nil, err
	}
	c.certs[name] = cert
	return cert, nil
}

// houseName reports whether the house answers for name: one of the shared
// names or an app name.
func houseName(name string) bool {
	for _, n := range discovery.SharedNames {
		if name == strings.TrimSuffix(n, ".") {
			return true
		}
	}
	if t := appNameTable.Load(); t != nil {
		_, ok := t.Lookup(name)
		return ok
	}
	return false
}

// certificateFor picks the certificate for a TLS handshake by the name the
// device asked for. A device that names nothing gets jaggery.local's.
func certificateFor(house func() *housekey.House, isHouseName func(string) bool, now func() time.Time) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
		if name == "" {
			name = "jaggery.local"
		}
		if !isHouseName(name) {
			return nil, fmt.Errorf("%q isn't a name the house answers for", name)
		}
		h := house()
		if h == nil || !h.HasKey() {
			return nil, errors.New("this machine doesn't hold the house key")
		}
		return issued.get(h, name, now())
	}
}

// httpsTLS is the TLS setup for 443. HTTP/1.1 only: apps' WebSockets need
// it, and Go's HTTP/2 server doesn't carry them.
func httpsTLS() *tls.Config {
	return &tls.Config{
		GetCertificate: certificateFor(houseNow.Load, houseName, time.Now),
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"http/1.1"},
	}
}

var httpsTried struct {
	at     time.Time
	warned bool
}

// ensureHTTPS starts 443 once this machine holds the house key. A port that
// can't be opened is tried again every few minutes; the reason is printed
// once.
func ensureHTTPS(now time.Time) {
	h := houseNow.Load()
	if servesHTTPS.Load() || lanServer == nil || h == nil || !h.HasKey() || now.Sub(httpsTried.at) < 5*time.Minute {
		return
	}
	httpsTried.at = now
	if err := serveHTTPS(lanServer, httpsPort, httpsTLS()); err != nil {
		if !httpsTried.warned {
			httpsTried.warned = true
			fmt.Printf("port %d     not served: %s\n", httpsPort, portHint(err, "http://jaggery.local still works"))
		}
		return
	}
	servesHTTPS.Store(true)
	fmt.Printf("port %d     serving https://jaggery.local, https://ai.local and app names to devices that trust the house root\n", httpsPort)
}

// serveHTTPS adds a TLS listener on port to server.
func serveHTTPS(server *http.Server, port int, cfg *tls.Config) error {
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	go func() {
		if err := server.Serve(tls.NewListener(listener, cfg)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "warning: HTTPS port stopped:", err)
			servesHTTPS.Store(false)
		}
	}()
	return nil
}
