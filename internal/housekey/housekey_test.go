package housekey

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/xml"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// leaf signs a server certificate for the names with the house key, the way
// the name holder will (T2), and verifies it against the root as a browser
// would.
func leaf(t *testing.T, h *House, dns []string, ips []net.IP) error {
	t.Helper()
	cert, key, err := h.Signer()
	if err != nil {
		t.Fatal(err)
	}
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		DNSNames:     dns,
		IPAddresses:  ips,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(90 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, cert, &lk.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := x509.ParseCertificate(der)
	roots, inters := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(h.RootCert())
	inters.AddCert(cert)
	name := ""
	if len(dns) > 0 {
		name = dns[0]
	}
	_, err = l.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inters, DNSName: name, CurrentTime: now})
	return err
}

// The house key signs .local names, and nothing a browser would take for a
// real website or an address, even if it leaks.
func TestHouseKeySignsOnlyLocalNames(t *testing.T) {
	h, err := New(1, "nas", now)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		dns  []string
		ips  []net.IP
		want bool
	}{
		{[]string{"ai.local"}, nil, true},
		{[]string{"jaggery.local", "chat.local"}, nil, true},
		{[]string{"example.com"}, nil, false},
		{[]string{"ai.local", "example.com"}, nil, false},
		{[]string{"local.example.com"}, nil, false},
		{[]string{"ai.local"}, []net.IP{net.ParseIP("192.0.2.10")}, false},
		{[]string{"ai.local"}, []net.IP{net.ParseIP("2001:db8::1")}, false},
	}
	for _, c := range cases {
		err := leaf(t, h, c.dns, c.ips)
		if (err == nil) != c.want {
			t.Errorf("names %v, addresses %v: verify error %v, want accepted %v", c.dns, c.ips, err, c.want)
		}
	}
}

// The root's private key is never kept: nothing in what New returns is a key
// for the root's certificate.
func TestRootKeyIsNotKept(t *testing.T) {
	h, err := New(1, "nas", now)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.ParsePKCS8PrivateKey(h.Key)
	if err != nil {
		t.Fatal(err)
	}
	if key.(*ecdsa.PrivateKey).PublicKey.Equal(h.RootCert().PublicKey) {
		t.Fatal("the key kept is the root's")
	}
}

func TestBetterPicksOneHouseRoot(t *testing.T) {
	old := Info{Fingerprint: "BB", Generation: 1, Made: now}
	cases := []struct {
		name string
		a, b Info
		want bool
	}{
		{"a rotated root wins", Info{Fingerprint: "CC", Generation: 2, Made: now.Add(time.Hour)}, old, true},
		{"the older of one generation wins", Info{Fingerprint: "CC", Generation: 1, Made: now.Add(-time.Hour)}, old, true},
		{"a newer one loses", Info{Fingerprint: "AA", Generation: 1, Made: now.Add(time.Hour)}, old, false},
		{"then the lower fingerprint", Info{Fingerprint: "AA", Generation: 1, Made: now}, old, true},
		{"never better than itself", old, old, false},
	}
	for _, c := range cases {
		if got := Better(c.a, c.b); got != c.want {
			t.Errorf("%s: Better = %v", c.name, got)
		}
		if c.want && Better(c.b, c.a) {
			t.Errorf("%s: both ways", c.name)
		}
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); err != ErrNone {
		t.Fatalf("empty state: %v", err)
	}
	h, _ := New(1, "nas", now)
	if err := Save(dir, h); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, fileName))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Info() != h.Info() || !got.HasKey() {
		t.Fatalf("loaded %+v, want %+v", got.Info(), h.Info())
	}

	if err := Save(dir, h.RootOnly()); err != nil {
		t.Fatal(err)
	}
	got, err = Load(dir)
	if err != nil || got.HasKey() || got.Info().Fingerprint != h.Info().Fingerprint {
		t.Fatalf("root only: %+v, %v", got, err)
	}
	if _, _, err := got.Signer(); err == nil {
		t.Fatal("a root-only copy signed")
	}

	_ = os.WriteFile(filepath.Join(dir, fileName), []byte(`{"schema":9}`), 0o600)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "jag update") {
		t.Fatalf("newer file: %v", err)
	}
}

// A copy from another machine is kept only if it is what New makes.
func TestCheckRefusesWhatNewDoesNotMake(t *testing.T) {
	a, _ := New(1, "nas", now)
	b, _ := New(1, "desktop", now)

	swapped := *a
	swapped.Key = b.Key // a key that isn't the certificate's
	otherRoot := *a
	otherRoot.Cert, otherRoot.Key = b.Cert, b.Key // signed by another root
	certOnly := *a.RootOnly()
	certOnly.Cert = a.Cert

	unconstrained := func() *House {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := authority("x", now, now.Add(time.Hour))
		tmpl.PermittedDNSDomains, tmpl.ExcludedIPRanges = nil, nil
		der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
		return &House{Generation: 1, Made: now, Root: der}
	}()

	for name, h := range map[string]*House{
		"swapped key": &swapped, "another root's key": &otherRoot,
		"a certificate without its key": &certOnly, "a root without constraints": unconstrained,
		"not a certificate": {Root: []byte("nope")},
	} {
		if err := h.Check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, h := range map[string]*House{"whole": a, "root only": a.RootOnly()} {
		if err := h.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFingerprintLooksLikeAnIPhonesOwn(t *testing.T) {
	f := Fingerprint([]byte("x"))
	if len(f) != 32*3-1 || strings.ToUpper(f) != f || strings.Count(f, " ") != 31 {
		t.Fatalf("fingerprint %q", f)
	}
}

// A certificate Issue makes is one a device trusting the root accepts for
// that name, through a real TLS handshake, and for no other name.
func TestIssuedCertificateWorksOverTLS(t *testing.T) {
	h, _ := New(1, "nas", now)
	cert, err := h.Issue("chat.local", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := cert.Leaf.NotAfter.Sub(now); got != LeafLifetime {
		t.Errorf("lasts %v, want %v", got, LeafLifetime)
	}
	roots := x509.NewCertPool()
	roots.AddCert(h.RootCert())
	for name, want := range map[string]bool{"chat.local": true, "ai.local": false} {
		l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*cert}})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			if s, err := l.Accept(); err == nil {
				_ = s.(*tls.Conn).Handshake()
				s.Close()
			}
		}()
		c, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{RootCAs: roots, ServerName: name, Time: func() time.Time { return now }})
		if err == nil {
			c.Close()
		}
		l.Close()
		if (err == nil) != want {
			t.Errorf("%s: handshake error %v, want accepted %v", name, err, want)
		}
	}
	for _, bad := range []string{"example.com", "a.b.local", "local", "192.0.2.10"} {
		if _, err := h.Issue(bad, now); err == nil {
			t.Errorf("issued a certificate for %q", bad)
		}
	}
	if _, err := h.RootOnly().Issue("chat.local", now); err == nil {
		t.Error("a root-only copy issued a certificate")
	}
}

// The profile is a property list carrying exactly the root, with ids that
// stay the same for one root and differ for another.
func TestMobileConfig(t *testing.T) {
	h, _ := New(1, "nas", now)
	other, _ := New(1, "nas", now)
	raw := h.MobileConfig()
	var doc struct {
		Data []string `xml:"dict>array>dict>data"`
	}
	if err := xml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("not XML: %v\n%s", err, raw)
	}
	if len(doc.Data) != 1 || doc.Data[0] != base64.StdEncoding.EncodeToString(h.Root) {
		t.Fatalf("the profile doesn't carry the root: %v", doc.Data)
	}
	for _, want := range []string{"com.apple.security.root", "Jaggery house root 1", "<string>Configuration</string>"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %q", want)
		}
	}
	if !bytes.Equal(raw, h.MobileConfig()) {
		t.Error("the same root gave two profiles")
	}
	if bytes.Equal(raw, other.MobileConfig()) {
		t.Error("two roots gave one profile")
	}
}
