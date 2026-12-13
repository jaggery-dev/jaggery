package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jaggery-dev/jaggery/internal/dashboard"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/identity"
)

// Trusting the house (T3 of tech-specs/local-https.md): the /trust page
// offers the root to phones and computers, jag https trust adds it to this
// machine's own store, and jag doctor says when HTTPS isn't served.

// registerTrust adds /trust and its two downloads to the LAN server. They
// carry the root only, never the house key.
func registerTrust(mux *http.ServeMux, dir func() (string, error)) {
	root := func() *housekey.House {
		d, err := dir()
		if err != nil {
			return nil
		}
		h, err := housekey.Load(d)
		if err != nil {
			return nil
		}
		return h.RootOnly()
	}
	mux.HandleFunc("GET /trust", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		h := root()
		if h == nil {
			_, _ = w.Write(dashboard.Trust("", 0))
			return
		}
		_, _ = w.Write(dashboard.Trust(h.Info().Fingerprint, h.Generation))
	})
	download := func(name, kind string, body func(*housekey.House) []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			h := root()
			if h == nil {
				http.Error(w, "this house has no certificate yet: run jag https status on a machine in the house", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(body(h))
		}
	}
	mux.HandleFunc("GET /trust/house.crt", download("house.crt", "application/x-x509-ca-cert", func(h *housekey.House) []byte { return h.Root }))
	mux.HandleFunc("GET /trust/house.mobileconfig", download("jaggery-house.mobileconfig", "application/x-apple-aspen-config", (*housekey.House).MobileConfig))
}

// trustStep is one command jag https trust runs.
type trustStep []string

func (s trustStep) String() string { return strings.Join(s, " ") }

// trustPlan is how this system adds a root to its own trust store, or nil
// when jag doesn't know.
func trustPlan(goos, file string, exists func(string) bool) []trustStep {
	switch goos {
	case "darwin":
		return []trustStep{{"sudo", "security", "add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", file}}
	case "linux":
		for _, store := range []struct{ dir, update string }{
			{"/usr/local/share/ca-certificates", "update-ca-certificates"},   // Debian, Ubuntu, Raspberry Pi OS
			{"/etc/pki/ca-trust/source/anchors", "update-ca-trust"},          // Fedora, RHEL
			{"/etc/ca-certificates/trust-source/anchors", "update-ca-trust"}, // Arch
		} {
			if exists(store.dir) {
				return []trustStep{
					{"sudo", "install", "-m", "0644", file, filepath.Join(store.dir, "jaggery-house.crt")},
					{"sudo", store.update},
				}
			}
		}
	}
	return nil
}

func httpsTrust(in io.Reader, out io.Writer) error {
	if jsonOutput {
		return errJSONNotHere("jag https trust")
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	h, err := housekey.Load(dir)
	if errors.Is(err, housekey.ErrNone) {
		return codedError{"no_root", "jag https status", errors.New("this machine has no house root yet: the machine answering for jaggery.local makes one a few minutes after it starts holding the names; jag https status shows when it has")}
	}
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "house-root.crt")
	plan := trustPlan(runtime.GOOS, file, func(p string) bool { _, err := os.Stat(p); return err == nil })
	if plan == nil {
		return fmt.Errorf("jag https trust doesn't know how to add a certificate on this system: open http://jaggery.local/trust and follow the steps there")
	}

	fmt.Fprintf(out, "house root   %s\n\n", h.Info().Fingerprint)
	fmt.Fprintln(out, "Check it matches the one at http://jaggery.local/trust or in jag https status on")
	fmt.Fprintln(out, "another machine. Trusting it lets this machine open https://jaggery.local,")
	fmt.Fprintln(out, "https://ai.local and the house's apps; it can't be used for any other website.")
	fmt.Fprintln(out, "\nThis runs:")
	for _, s := range plan {
		fmt.Fprintf(out, "  %s\n", s)
	}
	fmt.Fprint(out, "\nTrust the house root on this machine? [y/N] ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		fmt.Fprintln(out, "left as it was")
		return nil
	}
	if err := os.WriteFile(file, h.RootPEM(), 0o644); err != nil {
		return err
	}
	for _, s := range plan {
		cmd := exec.Command(s[0], s[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s failed (%v): run it yourself, or follow the steps at http://jaggery.local/trust", s, err)
		}
	}
	fmt.Fprintln(out, "\nthis machine trusts the house root. Firefox may keep its own list: see http://jaggery.local/trust")
	return nil
}

// checkHTTPS is jag doctor's view of HTTPS on the names: whether the
// machine answering for them serves 443 with the house key.
func checkHTTPS(snap house.Snapshot) checkResult {
	const name = "https"
	holder := snap.Self
	if snap.Holder != "" && snap.Holder != snap.Self.MachineID {
		for _, p := range snap.Peers {
			if p.MachineID == snap.Holder {
				holder = p
			}
		}
	}
	inv := holder.Inventory
	switch {
	case snap.Self.Inventory.HTTPS == nil && inv.HTTPS == nil:
		return checkResult{name, warn, "the house has no root for HTTPS yet", "wait a few minutes after jag up on the machine answering for the names; jag https status shows it"}
	case inv.HTTPS == nil || !inv.HTTPS.HasKey:
		return checkResult{name, warn, fmt.Sprintf("%s answers for the names but doesn't hold the house key, so https:// fails while it does", holder.Name),
			"it passes once a machine that isn't a laptop answers for the names again; http:// works meanwhile"}
	case !inv.ServesHTTPS:
		fix := "on " + holder.Name + ", free port 443, or on Linux let jag bind it: sudo setcap cap_net_bind_service=+ep $(command -v jag); its log says why"
		return checkResult{name, warn, fmt.Sprintf("%s holds the house key but doesn't serve port 443", holder.Name), fix}
	}
	return checkResult{name, pass, fmt.Sprintf("%s serves https://jaggery.local; devices trust it from http://jaggery.local/trust", holder.Name), ""}
}
