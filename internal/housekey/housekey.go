// Package housekey is the house's certificate authority for HTTPS on its
// names (tech-specs/local-https.md, track T).
//
// A house root signs one intermediate, the house key, and its private key is
// then dropped: it is never written anywhere. Both carry critical name
// constraints (.local names only, no IP addresses), because browsers must
// check constraints on an intermediate but may skip them on a root a person
// installed. Only the house key travels, and only to machines that can hold
// the house's names; the root certificate, which has no secret in it, goes to
// every machine so any of them can offer it to a phone.
package housekey

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Suffix is the one name suffix the house's certificates may carry
// (decision 4): the one it answers for over mDNS.
const Suffix = "local"

// Lifetime is how long a root and its house key are valid.
const Lifetime = 10 * 365 * 24 * time.Hour

// Info is what a machine says about the house root it has, in its inventory.
// It carries no secret.
type Info struct {
	Fingerprint string    `json:"fingerprint"`
	Generation  int       `json:"generation"`
	Made        time.Time `json:"made"`
	MadeBy      string    `json:"made_by"`
	HasKey      bool      `json:"has_key,omitempty"`
}

// Better reports whether the house should pick a over b: the highest
// generation (jag https rotate raises it), then the oldest, then the lowest
// fingerprint. Every machine ranks the same facts, so they agree.
func Better(a, b Info) bool {
	if a.Generation != b.Generation {
		return a.Generation > b.Generation
	}
	if !a.Made.Equal(b.Made) {
		return a.Made.Before(b.Made)
	}
	return a.Fingerprint < b.Fingerprint
}

// House is a house root, with its house key when this machine holds it.
type House struct {
	Generation int       `json:"generation"`
	Made       time.Time `json:"made"`
	MadeBy     string    `json:"made_by"`
	Root       []byte    `json:"root"`           // DER
	Cert       []byte    `json:"cert,omitempty"` // the house key's certificate, DER
	Key        []byte    `json:"key,omitempty"`  // the house key, PKCS #8 DER
	root       *x509.Certificate
}

// HasKey reports whether this copy can sign.
func (h *House) HasKey() bool { return len(h.Key) > 0 }

// RootCert is the parsed root.
func (h *House) RootCert() *x509.Certificate { return h.root }

// Info is what goes in the inventory.
func (h *House) Info() Info {
	return Info{
		Fingerprint: Fingerprint(h.Root),
		Generation:  h.Generation,
		Made:        h.Made,
		MadeBy:      h.MadeBy,
		HasKey:      h.HasKey(),
	}
}

// RootOnly is a copy without the house key, for machines that mustn't hold it.
func (h *House) RootOnly() *House {
	return &House{Generation: h.Generation, Made: h.Made, MadeBy: h.MadeBy, Root: h.Root, root: h.root}
}

// RootPEM is the root as a .crt file holds it.
func (h *House) RootPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Root})
}

// Fingerprint is the SHA-256 of a certificate, in the form iPhones and Macs
// show it: pairs of hex digits, separated by spaces.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, " ")
}

// New makes a house root and its house key. The root's private key signs the
// house key's certificate and is then dropped.
func New(generation int, madeBy string, now time.Time) (*House, error) {
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	houseKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now = now.UTC().Truncate(time.Second)
	notAfter := now.Add(Lifetime)

	root := authority(fmt.Sprintf("Jaggery house root %d", generation), now, notAfter)
	root.MaxPathLen = 1
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &rootKey.PublicKey, rootKey)
	if err != nil {
		return nil, fmt.Errorf("making the house root: %w", err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		return nil, err
	}

	inter := authority(fmt.Sprintf("Jaggery house key %d", generation), now, notAfter)
	inter.MaxPathLenZero = true
	certDER, err := x509.CreateCertificate(rand.Reader, inter, rootCert, &houseKey.PublicKey, rootKey)
	if err != nil {
		return nil, fmt.Errorf("making the house key: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(houseKey)
	if err != nil {
		return nil, err
	}
	return &House{
		Generation: generation,
		Made:       now,
		MadeBy:     madeBy,
		Root:       rootDER,
		Cert:       certDER,
		Key:        keyDER,
		root:       rootCert,
	}, nil
}

// authority is a CA certificate limited to .local names and no addresses.
func authority(name string, notBefore, notAfter time.Time) *x509.Certificate {
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return &x509.Certificate{
		SerialNumber:                serial,
		Subject:                     pkix.Name{CommonName: name, Organization: []string{"Jaggery"}},
		NotBefore:                   notBefore.Add(-time.Hour), // clocks in a house differ a little
		NotAfter:                    notAfter,
		IsCA:                        true,
		BasicConstraintsValid:       true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         []string{Suffix},
		ExcludedIPRanges: []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
		},
	}
}

var (
	errNotRoot  = errors.New("the house root isn't a self-signed certificate authority limited to .local names")
	errBadKey   = errors.New("the house key doesn't match its certificate, or isn't signed by the root")
	errNoLimits = errors.New("the house key isn't limited to .local names")
)

// Check parses h and makes sure it is what New makes: a self-signed root
// limited to .local, and, when the key is there, a house key the root signed,
// limited the same way, whose private key matches its certificate. A copy from
// another machine is checked before it is kept.
func (h *House) Check() error {
	root, err := x509.ParseCertificate(h.Root)
	if err != nil {
		return fmt.Errorf("reading the house root: %w", err)
	}
	if !root.IsCA || root.CheckSignatureFrom(root) != nil || !limited(root) {
		return errNotRoot
	}
	h.root = root
	if !h.HasKey() {
		if len(h.Cert) > 0 {
			return errBadKey
		}
		return nil
	}
	cert, err := x509.ParseCertificate(h.Cert)
	if err != nil {
		return fmt.Errorf("reading the house key's certificate: %w", err)
	}
	if !cert.IsCA || cert.CheckSignatureFrom(root) != nil {
		return errBadKey
	}
	if !limited(cert) {
		return errNoLimits
	}
	key, err := x509.ParsePKCS8PrivateKey(h.Key)
	if err != nil {
		return fmt.Errorf("reading the house key: %w", err)
	}
	priv, ok := key.(*ecdsa.PrivateKey)
	pub, ok2 := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !ok2 || !priv.PublicKey.Equal(pub) {
		return errBadKey
	}
	return nil
}

// limited reports a certificate with exactly the constraints New gives.
func limited(c *x509.Certificate) bool {
	if !c.PermittedDNSDomainsCritical || len(c.PermittedDNSDomains) != 1 || c.PermittedDNSDomains[0] != Suffix {
		return false
	}
	return len(c.PermittedIPRanges) == 0 && len(c.ExcludedIPRanges) == 2
}

// LeafLifetime is how long a certificate for a name lasts; Renew is how
// much of it may be left before the name holder makes a new one.
const (
	LeafLifetime = 90 * 24 * time.Hour
	Renew        = 30 * 24 * time.Hour
)

// Issue signs a certificate for one name with the house key, with a new key
// of its own, ready for crypto/tls: the chain is the certificate and the
// house key's, which devices check against the root they trust.
func (h *House) Issue(name string, now time.Time) (*tls.Certificate, error) {
	if !strings.HasSuffix(name, "."+Suffix) || strings.Count(name, ".") != 1 {
		return nil, fmt.Errorf("%q isn't a .%s name", name, Suffix)
	}
	ca, caKey, err := h.Signer()
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	notAfter := now.Add(LeafLifetime)
	if notAfter.After(ca.NotAfter) {
		notAfter = ca.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("signing a certificate for %s: %w", name, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der, h.Cert}, PrivateKey: key, Leaf: leaf}, nil
}

// Signer is the house key and its certificate, to sign certificates for
// names.
func (h *House) Signer() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if !h.HasKey() {
		return nil, nil, errors.New("this machine doesn't hold the house key")
	}
	cert, err := x509.ParseCertificate(h.Cert)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(h.Key)
	if err != nil {
		return nil, nil, err
	}
	priv, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errBadKey
	}
	return cert, priv, nil
}

// The state file. It is new, so a rolled-back build simply doesn't read it;
// Schema is for this file's own changes.
const (
	fileName = "https.json"
	schema   = 1
)

type file struct {
	Schema int `json:"schema"`
	*House
}

// ErrNone is a machine with no house root yet.
var ErrNone = errors.New("this machine has no house root yet")

// Load reads the house root this machine keeps.
func Load(dir string) (*House, error) {
	raw, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNone
	}
	if err != nil {
		return nil, err
	}
	f := file{House: &House{}}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", fileName, err)
	}
	if f.Schema > schema {
		return nil, fmt.Errorf("%s was written by a newer Jaggery (schema %d): update with `jag update`", fileName, f.Schema)
	}
	if err := f.House.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	return f.House, nil
}

// Save keeps h, readable only by the agent's user.
func Save(dir string, h *House) error {
	raw, err := json.MarshalIndent(file{Schema: schema, House: h}, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, fileName)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, raw) {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// MobileConfig is a configuration profile that installs the root on an
// iPhone, iPad or Mac. Its ids come from the root's fingerprint, so opening
// the same root's profile again replaces it rather than adding another. It
// isn't signed: the device calls it unverified, and the fingerprint on the
// trust page is the check.
func (h *House) MobileConfig() []byte {
	sum := sha256.Sum256(h.Root)
	id := fmt.Sprintf("%X", sum[:8])
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>PayloadCertificateFileName</key>
			<string>jaggery-house.cer</string>
			<key>PayloadContent</key>
			<data>`)
	b.WriteString(base64.StdEncoding.EncodeToString(h.Root))
	fmt.Fprintf(&b, `</data>
			<key>PayloadDescription</key>
			<string>The house's certificate authority, limited to .local names.</string>
			<key>PayloadDisplayName</key>
			<string>Jaggery house root %[1]d</string>
			<key>PayloadIdentifier</key>
			<string>dev.jaggery.house-root.%[2]s</string>
			<key>PayloadType</key>
			<string>com.apple.security.root</string>
			<key>PayloadUUID</key>
			<string>%[3]s</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
		</dict>
	</array>
	<key>PayloadDescription</key>
	<string>Lets this device open https://jaggery.local, https://ai.local and the house's apps without a warning. It can't be used for any other website.</string>
	<key>PayloadDisplayName</key>
	<string>Jaggery house</string>
	<key>PayloadIdentifier</key>
	<string>dev.jaggery.house.%[2]s</string>
	<key>PayloadRemovalDisallowed</key>
	<false/>
	<key>PayloadType</key>
	<string>Configuration</string>
	<key>PayloadUUID</key>
	<string>%[4]s</string>
	<key>PayloadVersion</key>
	<integer>1</integer>
</dict>
</plist>
`, h.Generation, id, uuidFrom(sum[:], 1), uuidFrom(sum[:], 2))
	return b.Bytes()
}

// uuidFrom makes a version-4-shaped UUID from a hash and a salt, the same
// every time for the same root.
func uuidFrom(sum []byte, salt byte) string {
	u := sha256.Sum256(append([]byte{salt}, sum...))
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}
