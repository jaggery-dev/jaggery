package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/jaggery-dev/jaggery/internal/discovery"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/identity"
)

// The house root and house key for HTTPS on the house's names (track T,
// tech-specs/local-https.md). T1: the machines make one, agree on it and pass
// the key to the machines that can hold the names. Nothing serves HTTPS with
// it yet (T2).

const httpsHelp = `usage: jag https status    the house root for HTTPS, and which machines hold its key
       jag https root      print the house root, to save as a .crt file
       jag https trust     add the house root to this machine's trust store
       jag https rotate    replace the house root, after a machine holding its key was lost

Machines holding the house key serve https://jaggery.local, https://ai.local
and app names on port 443. A device opens them without a warning once it
trusts the house root: open http://jaggery.local/trust on a phone or another
computer for the steps, or run jag https trust on a house machine (it shows
the root's fingerprint and the commands, and asks first). Programs can use the
root too: jag https root > house.crt, then
curl --cacert house.crt https://ai.local/v1/models. http:// keeps working
everywhere.

The house root is the house's own certificate authority. The machine
answering for jaggery.local makes it by itself; every machine in the house
keeps the root, and machines that aren't laptops keep the key that signs
certificates. A laptop keeps the key only if it made it. Compare the
fingerprint here with the one a phone shows when it trusts the house.

jag https rotate makes a new root and key; the house moves to it within a
minute, and every device has to trust the house again. Do it when a machine
that held the key is lost or leaves the house (jag forget says when).
`

// housePath is where an approved machine fetches the house root, with the
// house key when it may hold it.
const housePath = "/v1/https/house"

// houseRootWait is how long a machine holds the names before it makes a house
// root: long enough for a house that has one to say so.
const houseRootWait = 2 * time.Minute

// keyPlan is what syncHouseKey does next.
type keyPlan struct {
	make bool
	// fetch: take want from one of from, with the key when withKey.
	fetch   bool
	want    housekey.Info
	withKey bool
	from    []house.Machine
}

// planHouseKey decides, from the snapshot, what this machine should do about
// the house root. own is the root it keeps, if any; heldFor is how long it
// has held the names. Every machine picks the same root: the best of its own
// and those its reachable approved peers report.
func planHouseKey(snap house.Snapshot, own *housekey.Info, heldFor time.Duration) keyPlan {
	laptop := snap.Self.Inventory.Laptop
	var best *housekey.Info
	if own != nil {
		best = own
	}
	for _, p := range housePeers(snap) {
		if info := p.Inventory.HTTPS; info != nil && (best == nil || housekey.Better(*info, *best)) {
			best = info
		}
	}
	switch {
	case best == nil:
		// Nobody has one: the name holder makes it, once it has held the
		// names a while and isn't cut off from a house that might have one.
		return keyPlan{make: heldFor >= houseRootWait && !snap.Isolated()}
	case own != nil && own.Fingerprint == best.Fingerprint && (own.HasKey || laptop):
		return keyPlan{}
	}
	plan := keyPlan{fetch: true, want: *best, withKey: !laptop}
	for _, p := range housePeers(snap) {
		if info := p.Inventory.HTTPS; info != nil && info.Fingerprint == best.Fingerprint && (info.HasKey || !plan.withKey) {
			plan.from = append(plan.from, p)
		}
	}
	if len(plan.from) == 0 && own != nil && own.Fingerprint == best.Fingerprint {
		return keyPlan{} // ours is right; nobody reachable has the key to add
	}
	if len(plan.from) == 0 {
		// Only machines with the root alone have it: take that, and the key
		// when one who has it is back.
		plan.withKey = false
		for _, p := range housePeers(snap) {
			if info := p.Inventory.HTTPS; info != nil && info.Fingerprint == best.Fingerprint {
				plan.from = append(plan.from, p)
			}
		}
	}
	return plan
}

// housePeers are the machines whose root counts: approved, reachable and
// speaking this machine's protocol.
func housePeers(snap house.Snapshot) []house.Machine {
	var out []house.Machine
	for _, p := range snap.Peers {
		if p.Trust == home.Approved && p.Reachable && !p.Incompatible {
			out = append(out, p)
		}
	}
	return out
}

// holderSince is when this machine last started holding the names.
var holderSince time.Time

// syncHouseKey runs after each scan: it makes the house root, takes the
// house's choice from a peer, or fetches the house key it should hold.
func syncHouseKey(ctx context.Context, id *identity.Identity, store *home.Store, dir string, now time.Time) {
	defer refreshHouseNow(dir)
	snap := loadHouse()
	if snap.Holder != id.ID {
		holderSince = time.Time{}
	} else if holderSince.IsZero() {
		holderSince = now
	}
	var heldFor time.Duration
	if !holderSince.IsZero() {
		heldFor = now.Sub(holderSince)
	}

	own, err := housekey.Load(dir)
	if err != nil && !errors.Is(err, housekey.ErrNone) {
		fmt.Fprintln(os.Stderr, "warning: the house root kept here can't be read, so it is left alone:", err)
		return
	}
	var ownInfo *housekey.Info
	if own != nil {
		info := own.Info()
		ownInfo = &info
	}

	plan := planHouseKey(snap, ownInfo, heldFor)
	switch {
	case plan.make:
		h, err := housekey.New(1, id.Name, now)
		if err == nil {
			err = housekey.Save(dir, h)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "warning: could not make the house root for HTTPS:", err)
			return
		}
		fmt.Printf("made the house root for HTTPS: %s\n", h.Info().Fingerprint)
	case plan.fetch:
		for _, p := range plan.from {
			fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			h, err := fetchHouse(fetchCtx, id, store, p)
			cancel()
			if err != nil || h.Info().Fingerprint != plan.want.Fingerprint {
				continue
			}
			if snap.Self.Inventory.Laptop {
				h = h.RootOnly()
			}
			if ownInfo != nil && ownInfo.Fingerprint == plan.want.Fingerprint && !h.HasKey() {
				return // nothing new
			}
			if err := housekey.Save(dir, h); err != nil {
				fmt.Fprintln(os.Stderr, "warning: could not keep the house root:", err)
				return
			}
			switch {
			case ownInfo != nil && ownInfo.Fingerprint != plan.want.Fingerprint:
				fmt.Printf("the house picked another root for HTTPS, from %s: %s\n"+
					"  devices that trusted %s must trust the house again\n", p.Name, plan.want.Fingerprint, ownInfo.Fingerprint)
			case h.HasKey():
				fmt.Printf("received the house key for HTTPS from %s\n", p.Name)
			default:
				fmt.Printf("received the house root for HTTPS from %s\n", p.Name)
			}
			return
		}
	}
}

// refreshHouseNow loads the house root for the HTTPS port.
func refreshHouseNow(dir string) {
	h, err := housekey.Load(dir)
	if err != nil {
		houseNow.Store(nil)
		return
	}
	houseNow.Store(h)
}

// fetchHouse asks an approved peer for the house root over mutual TLS.
func fetchHouse(ctx context.Context, id *identity.Identity, store *home.Store, m house.Machine) (*housekey.House, error) {
	peer, err := store.Get(m.MachineID)
	if err != nil || len(peer.Addrs) == 0 || !peer.Verified() {
		return nil, fmt.Errorf("%s has no known address or key", m.Name)
	}
	client, err := peerHTTPClient(id, ed25519.PublicKey(peer.PublicKey), 5*time.Second)
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(peer.Addrs[0].String(), strconv.Itoa(discovery.SecurePort))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr+housePath, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer drainClose(resp)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", m.Name, resp.Status)
	}
	var h housekey.House
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&h); err != nil {
		return nil, err
	}
	if err := h.Check(); err != nil {
		return nil, fmt.Errorf("%s sent a house root that isn't right: %w", m.Name, err)
	}
	return &h, nil
}

// houseHandler serves the house root to approved peers on the mutual-TLS
// port, with the house key only to a machine that may hold it: one this
// machine knows, reaches, and that isn't a laptop (decision 5).
func houseHandler(store *home.Store, dir func() (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, err := dir()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h, err := housekey.Load(d)
		if errors.Is(err, housekey.ErrNone) {
			http.Error(w, "no house root here", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !mayHoldHouseKey(loadHouse(), callerID(store, r)) {
			h = h.RootOnly()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}
}

// mayHoldHouseKey: the caller is an approved machine this one reaches, whose
// inventory says it isn't a laptop.
func mayHoldHouseKey(snap house.Snapshot, machineID string) bool {
	if machineID == "" {
		return false
	}
	for _, p := range housePeers(snap) {
		if p.MachineID == machineID {
			return p.Inventory.OS != "" && !p.Inventory.Laptop
		}
	}
	return false
}

// callerID is the machine id of the approved peer that made a mutual-TLS
// request, or "".
func callerID(store *home.Store, r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 || store == nil {
		return ""
	}
	key, ok := r.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return ""
	}
	peers, _ := store.List()
	for _, p := range peers {
		if p.Trust == home.Approved && bytes.Equal(p.PublicKey, key) {
			return p.MachineID
		}
	}
	return ""
}

// houseInfo is the house root this machine keeps, for its inventory.
func houseInfo(dir string) *housekey.Info {
	h, err := housekey.Load(dir)
	if err != nil {
		return nil
	}
	info := h.Info()
	return &info
}

// httpsStatus is what jag https status shows, and its --json data.
type httpsStatus struct {
	Root     *housekey.Info `json:"root,omitempty"`
	Machines []httpsMachine `json:"machines"`
}

type httpsMachine struct {
	Name      string         `json:"name"`
	Self      bool           `json:"self,omitempty"`
	Reachable bool           `json:"reachable"`
	Root      *housekey.Info `json:"root,omitempty"`
	// ServesHTTPS: it listens on 443.
	ServesHTTPS bool `json:"serves_https,omitempty"`
}

func httpsCmd(args []string) error {
	if len(args) != 1 || (args[0] != "status" && args[0] != "root" && args[0] != "trust" && args[0] != "rotate") {
		return usagef("jag https takes status, root, trust or rotate, for example jag https status")
	}
	switch args[0] {
	case "trust":
		return httpsTrust(os.Stdin, os.Stdout)
	case "rotate":
		return httpsRotate(os.Stdin, os.Stdout, time.Now())
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	h, err := housekey.Load(dir)
	if err != nil && !errors.Is(err, housekey.ErrNone) {
		return err
	}
	if args[0] == "root" {
		if jsonOutput {
			return errJSONNotHere("jag https root")
		}
		if h == nil {
			return codedError{"no_root", "jag https status", errors.New("this machine has no house root yet: the machine answering for jaggery.local makes one a few minutes after it starts holding the names; jag https status shows when it has")}
		}
		_, err := os.Stdout.Write(h.RootPEM())
		return err
	}
	st := httpsStatus{}
	if h != nil {
		info := h.Info()
		st.Root = &info
	}
	snap, err := house.Load(dir)
	if err == nil {
		self := snap.Self
		st.Machines = append(st.Machines, httpsMachine{Name: self.Name, Self: true, Reachable: true, Root: st.Root, ServesHTTPS: self.Inventory.ServesHTTPS})
		for _, p := range snap.Peers {
			if p.Trust != home.Approved {
				continue
			}
			st.Machines = append(st.Machines, httpsMachine{Name: p.Name, Reachable: p.Reachable, Root: p.Inventory.HTTPS, ServesHTTPS: p.Inventory.ServesHTTPS})
		}
	}
	if jsonOutput {
		return emitJSON(st)
	}
	printHTTPSStatus(os.Stdout, st)
	return nil
}

func printHTTPSStatus(w io.Writer, st httpsStatus) {
	if st.Root == nil {
		fmt.Fprintln(w, "no house root yet: the machine answering for jaggery.local makes one a few minutes")
		fmt.Fprintln(w, "after it starts holding the names. Check jag up is running: jag doctor")
	} else {
		fmt.Fprintf(w, "house root   %s\n", st.Root.Fingerprint)
		fmt.Fprintf(w, "             generation %d, made %s by %s\n", st.Root.Generation, st.Root.Made.Local().Format("2006-01-02"), st.Root.MadeBy)
		fmt.Fprintln(w, "             trust it: http://jaggery.local/trust on a phone, jag https trust here")
	}
	if len(st.Machines) == 0 {
		return
	}
	fmt.Fprintln(w)
	width := 0
	for _, m := range st.Machines {
		width = max(width, len(m.Name))
	}
	for _, m := range st.Machines {
		fmt.Fprintf(w, "%-*s  %s\n", width, m.Name, rootState(m, st.Root))
	}
}

// rootState is one machine's line: what it holds of the house's root.
func rootState(m httpsMachine, house *housekey.Info) string {
	var s string
	switch {
	case m.Root == nil:
		s = "no house root"
	case house != nil && m.Root.Fingerprint != house.Fingerprint:
		s = "another root: " + m.Root.Fingerprint[:23] + "…"
	case m.Root.HasKey && m.ServesHTTPS:
		s = "the house key, serving HTTPS on 443"
	case m.Root.HasKey:
		s = "the house key"
	default:
		s = "the root only"
	}
	if !m.Reachable {
		s += " (last heard; not reachable now)"
	}
	return s
}
