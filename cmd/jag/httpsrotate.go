package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/identity"
)

// Replacing the house root (T3 of tech-specs/local-https.md, decision 6).
// Rotation stays at a terminal: every device has to trust the house again.

// rotateNote records machines forgotten here while they held the house key,
// and the root they held, so jag doctor can say to rotate until it's done.
// It is a new file: older builds don't read it.
const rotateNote = "https-rotate.json"

type rotateAdvice struct {
	Root     string   `json:"root"` // the fingerprint they could sign for
	Machines []string `json:"machines"`
}

// noteForgottenKeyHolder is called by jag forget: if the machine held the
// house key, it says so and records it. It returns the advice to print, or "".
func noteForgottenKeyHolder(dir string, snap house.Snapshot, machineID, name string) string {
	var held *housekey.Info
	for _, p := range snap.Peers {
		if p.MachineID == machineID {
			held = p.Inventory.HTTPS
		}
	}
	if held == nil || !held.HasKey {
		return ""
	}
	advice := loadRotateAdvice(dir)
	if advice.Root != held.Fingerprint {
		advice = rotateAdvice{Root: held.Fingerprint}
	}
	advice.Machines = appendUnique(advice.Machines, name)
	if raw, err := json.Marshal(advice); err == nil {
		_ = os.WriteFile(filepath.Join(dir, rotateNote), raw, 0o600)
	}
	return fmt.Sprintf("%s held the house key for HTTPS. If it was lost or left for good, replace the key so\n"+
		"it can't sign for the house's names: jag https rotate", name)
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func loadRotateAdvice(dir string) rotateAdvice {
	var a rotateAdvice
	raw, err := os.ReadFile(filepath.Join(dir, rotateNote))
	if err == nil {
		_ = json.Unmarshal(raw, &a)
	}
	return a
}

// checkRotate is jag doctor's reminder: machines forgotten here held the
// key to the root the house still uses.
func checkRotate(dir string, own *housekey.Info) (checkResult, bool) {
	a := loadRotateAdvice(dir)
	if own == nil || len(a.Machines) == 0 || a.Root != own.Fingerprint {
		return checkResult{}, false
	}
	return checkResult{"house key", warn,
		fmt.Sprintf("%s held the house key before being forgotten, and the house still uses it", strings.Join(a.Machines, ", ")),
		"if it was lost or left for good: jag https rotate"}, true
}

// nextGeneration is one more than any generation this machine or a peer it
// knows of reports, so the new root wins the house's choice.
func nextGeneration(snap house.Snapshot, own *housekey.Info) int {
	gen := 0
	if own != nil {
		gen = own.Generation
	}
	for _, p := range snap.Peers {
		if p.Inventory.HTTPS != nil && p.Inventory.HTTPS.Generation > gen {
			gen = p.Inventory.HTTPS.Generation
		}
	}
	return gen + 1
}

// mayRotateHere: a laptop may make the house key only in a house of laptops
// (decision 5).
func mayRotateHere(snap house.Snapshot) (bool, string) {
	if !snap.Self.Inventory.Laptop {
		return true, ""
	}
	for _, p := range housePeers(snap) {
		if p.Inventory.OS != "" && !p.Inventory.Laptop {
			return false, p.Name
		}
	}
	return true, ""
}

func httpsRotate(in io.Reader, out io.Writer, now time.Time) error {
	if jsonOutput {
		return errJSONNotHere("jag https rotate")
	}
	id, err := identity.Load()
	if err != nil {
		return err
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	snap, err := house.Load(dir)
	if err != nil {
		return errNotRunning(err)
	}
	if ok, other := mayRotateHere(snap); !ok {
		return fmt.Errorf("this machine is a laptop, which doesn't keep the house key while another machine can: run jag https rotate on %s", other)
	}
	var ownInfo *housekey.Info
	if h, err := housekey.Load(dir); err == nil {
		info := h.Info()
		ownInfo = &info
	} else if !errors.Is(err, housekey.ErrNone) {
		return err
	}

	if ownInfo != nil {
		fmt.Fprintf(out, "house root now   %s\n\n", ownInfo.Fingerprint)
	}
	fmt.Fprintln(out, "This makes a new house root and key, and the whole house moves to it within a")
	fmt.Fprintln(out, "minute. Every device that trusts the house has to trust it again (open")
	fmt.Fprintln(out, "http://jaggery.local/trust), and should remove the old one, so a machine that")
	fmt.Fprintln(out, "kept the old key can't sign for the house's names on it.")
	fmt.Fprint(out, "\nReplace the house root? [y/N] ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		fmt.Fprintln(out, "left as it was")
		return nil
	}

	h, err := housekey.New(nextGeneration(snap, ownInfo), id.Name, now)
	if err != nil {
		return err
	}
	if err := housekey.Save(dir, h); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, rotateNote))
	fmt.Fprintf(out, "\nnew house root   %s (generation %d)\n", h.Info().Fingerprint, h.Generation)
	fmt.Fprintln(out, "the house moves to it within a minute: jag https status shows each machine.")
	fmt.Fprintln(out, "Then, on each device: trust the new one at http://jaggery.local/trust, and remove")
	fmt.Fprintf(out, "the old one (iPhone and Mac: Settings → General → VPN & Device Management;\n")
	fmt.Fprintln(out, "Android: Settings → Security → Trusted credentials → User).")
	return nil
}
