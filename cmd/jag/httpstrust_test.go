package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/inventory"
)

func TestTrustPagesOfferTheRootOnly(t *testing.T) {
	dir := t.TempDir()
	mux := http.NewServeMux()
	registerTrust(mux, func() (string, error) { return dir, nil })
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	if w := get("/trust"); w.Code != 200 || !strings.Contains(w.Body.String(), "no certificate yet") {
		t.Fatalf("no root: %d %s", w.Code, w.Body)
	}
	if w := get("/trust/house.crt"); w.Code != http.StatusNotFound {
		t.Fatalf("no root, .crt: %d", w.Code)
	}

	h, _ := housekey.New(1, "nas", t0)
	if err := housekey.Save(dir, h); err != nil {
		t.Fatal(err)
	}
	if w := get("/trust"); !strings.Contains(w.Body.String(), h.Info().Fingerprint) {
		t.Errorf("the page doesn't show the fingerprint")
	}
	crt := get("/trust/house.crt")
	if !bytes.Equal(crt.Body.Bytes(), h.Root) || crt.Header().Get("Content-Type") != "application/x-x509-ca-cert" {
		t.Errorf(".crt: %s, %d bytes", crt.Header().Get("Content-Type"), crt.Body.Len())
	}
	profile := get("/trust/house.mobileconfig")
	if !bytes.Equal(profile.Body.Bytes(), h.MobileConfig()) || profile.Header().Get("Content-Type") != "application/x-apple-aspen-config" {
		t.Errorf("profile: %s", profile.Header().Get("Content-Type"))
	}
	for _, w := range []*httptest.ResponseRecorder{crt, profile} {
		if bytes.Contains(w.Body.Bytes(), h.Key) || bytes.Contains(w.Body.Bytes(), h.Cert) {
			t.Error("a download carries the house key")
		}
	}
}

func TestTrustPlan(t *testing.T) {
	has := func(dirs ...string) func(string) bool {
		return func(p string) bool {
			for _, d := range dirs {
				if p == d {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		name, goos string
		exists     func(string) bool
		want       string
	}{
		{"macOS", "darwin", has(), "sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain /s/house-root.crt"},
		{"Debian", "linux", has("/usr/local/share/ca-certificates"), "sudo install -m 0644 /s/house-root.crt /usr/local/share/ca-certificates/jaggery-house.crt; sudo update-ca-certificates"},
		{"Fedora", "linux", has("/etc/pki/ca-trust/source/anchors"), "sudo install -m 0644 /s/house-root.crt /etc/pki/ca-trust/source/anchors/jaggery-house.crt; sudo update-ca-trust"},
		{"Arch", "linux", has("/etc/ca-certificates/trust-source/anchors"), "sudo install -m 0644 /s/house-root.crt /etc/ca-certificates/trust-source/anchors/jaggery-house.crt; sudo update-ca-trust"},
		{"an unknown Linux", "linux", has(), ""},
		{"Windows", "windows", has(), ""},
	}
	for _, c := range cases {
		var got []string
		for _, s := range trustPlan(c.goos, "/s/house-root.crt", c.exists) {
			got = append(got, s.String())
		}
		if strings.Join(got, "; ") != c.want {
			t.Errorf("%s: %q, want %q", c.name, strings.Join(got, "; "), c.want)
		}
	}
}

// Without a yes, nothing is written or run.
func TestHTTPSTrustAsksFirst(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	if err := httpsTrust(strings.NewReader("\n"), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "jag https status") {
		t.Fatalf("no root: %v", err)
	}
	h, _ := housekey.New(1, "nas", t0)
	_ = housekey.Save(dir, h)
	var out bytes.Buffer
	err := httpsTrust(strings.NewReader("n\n"), &out)
	if err != nil && strings.Contains(err.Error(), "doesn't know how") {
		t.Skip("this system has no known trust store")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), h.Info().Fingerprint) || !strings.Contains(out.String(), "left as it was") {
		t.Errorf("output:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "house-root.crt")); err == nil {
		t.Error("wrote the root without a yes")
	}
}

func TestCheckHTTPS(t *testing.T) {
	root := &housekey.Info{Fingerprint: "AA", HasKey: true}
	holder := func(i inventory.Report) house.Snapshot {
		return house.Snapshot{
			Self:   house.Machine{MachineID: "self", Name: "laptop", Inventory: inventory.Report{HTTPS: root}},
			Peers:  []house.Machine{{MachineID: "nas-id", Name: "nas", Inventory: i}},
			Holder: "nas-id",
		}
	}
	cases := []struct {
		name string
		snap house.Snapshot
		want checkState
		has  string
	}{
		{"no root anywhere", house.Snapshot{Self: house.Machine{MachineID: "self"}, Holder: "self"}, warn, "no root"},
		{"the holder serves", holder(inventory.Report{HTTPS: root, ServesHTTPS: true}), pass, "nas serves https://jaggery.local"},
		{"the holder can't open 443", holder(inventory.Report{HTTPS: root}), warn, "doesn't serve port 443"},
		{"the holder has no key", holder(inventory.Report{HTTPS: rootOnly(*root)}), warn, "doesn't hold the house key"},
	}
	for _, c := range cases {
		r := checkHTTPS(c.snap)
		if r.state != c.want || !strings.Contains(r.detail, c.has) {
			t.Errorf("%s: %v %q", c.name, r.state, r.detail)
		}
		if r.state != pass && r.fix == "" {
			t.Errorf("%s: no fix", c.name)
		}
	}
}
