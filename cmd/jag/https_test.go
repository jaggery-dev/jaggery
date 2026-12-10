package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/inventory"
)

var (
	t0      = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	rootA   = housekey.Info{Fingerprint: "AA", Generation: 1, Made: t0, MadeBy: "nas", HasKey: true}
	rootB   = housekey.Info{Fingerprint: "BB", Generation: 1, Made: t0.Add(time.Hour), MadeBy: "desktop", HasKey: true}
	rootGen = housekey.Info{Fingerprint: "CC", Generation: 2, Made: t0.Add(2 * time.Hour), MadeBy: "nas", HasKey: true}
)

func peerWith(name string, root *housekey.Info, laptop bool) house.Machine {
	return house.Machine{MachineID: name + "-id", Name: name, Trust: home.Approved, Reachable: true,
		Inventory: inventory.Report{OS: "linux", Laptop: laptop, HTTPS: root}}
}

func rootOnly(i housekey.Info) *housekey.Info { i.HasKey = false; return &i }

func names(ms []house.Machine) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Name)
	}
	return strings.Join(out, ",")
}

func TestPlanHouseKey(t *testing.T) {
	cases := []struct {
		name    string
		laptop  bool
		own     *housekey.Info
		peers   []house.Machine
		heldFor time.Duration
		want    string // make, nothing, or fetch <fingerprint> <key|root> from <names>
	}{
		{"nobody has one, holder for a while", false, nil, []house.Machine{peerWith("desktop", nil, false)}, 3 * time.Minute, "make"},
		{"nobody has one, holder just now", false, nil, nil, 30 * time.Second, "nothing"},
		{"nobody has one, not the holder", false, nil, nil, 0, "nothing"},
		{"a laptop alone, holding the names", true, nil, nil, 3 * time.Minute, "make"},
		{"a peer has one: take it with the key", false, nil, []house.Machine{peerWith("nas", &rootA, false)}, 3 * time.Minute, "fetch AA key from nas"},
		{"a laptop takes the root only", true, nil, []house.Machine{peerWith("nas", &rootA, false)}, 0, "fetch AA root from nas"},
		{"ours is the house's, with the key", false, &rootA, []house.Machine{peerWith("desktop", &rootA, false)}, 0, "nothing"},
		{"a laptop's own, made by it, stays", true, &rootA, []house.Machine{peerWith("desktop", &rootA, false)}, 0, "nothing"},
		{"ours lost to an older one", false, &rootB, []house.Machine{peerWith("nas", &rootA, false)}, 0, "fetch AA key from nas"},
		{"ours won", false, &rootA, []house.Machine{peerWith("desktop", &rootB, false)}, 0, "nothing"},
		{"a rotated root wins over an older one", false, &rootA, []house.Machine{peerWith("nas", &rootGen, false)}, 0, "fetch CC key from nas"},
		{"root only here: fetch the key from who has it", false, rootOnly(rootA),
			[]house.Machine{peerWith("laptop", rootOnly(rootA), true), peerWith("nas", &rootA, false)}, 0, "fetch AA key from nas"},
		{"root only here, nobody reachable has the key", false, rootOnly(rootA), []house.Machine{peerWith("laptop", rootOnly(rootA), true)}, 0, "nothing"},
		{"only a root-only copy reachable: take the root", false, nil, []house.Machine{peerWith("laptop", rootOnly(rootA), true)}, 0, "fetch AA root from laptop"},
	}
	for _, c := range cases {
		snap := house.Snapshot{Self: house.Machine{MachineID: "self", Inventory: inventory.Report{Laptop: c.laptop}}, Peers: c.peers}
		p := planHouseKey(snap, c.own, c.heldFor)
		got := "nothing"
		switch {
		case p.make:
			got = "make"
		case p.fetch:
			kind := "root"
			if p.withKey {
				kind = "key"
			}
			got = "fetch " + p.want.Fingerprint + " " + kind + " from " + names(p.from)
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// Machines that can't be reached, aren't approved or speak another protocol
// don't count: a root they last reported may be gone.
func TestPlanHouseKeyIgnoresPeersThatDontCount(t *testing.T) {
	away := peerWith("nas", &rootA, false)
	away.Reachable = false
	pending := peerWith("desktop", &rootA, false)
	pending.Trust = home.Pending
	old := peerWith("pi", &rootA, false)
	old.Incompatible = true
	snap := house.Snapshot{Peers: []house.Machine{away, pending, old}}
	if p := planHouseKey(snap, &rootB, 0); p.fetch || p.make {
		t.Fatalf("planned %+v from peers that don't count", p)
	}
}

// A machine that has approved peers but reaches none could be the one cut
// off from a house that has a root: it waits.
func TestIsolatedHolderDoesNotMakeARoot(t *testing.T) {
	away := peerWith("nas", nil, false)
	away.Reachable = false
	snap := house.Snapshot{Peers: []house.Machine{away}}
	if p := planHouseKey(snap, nil, time.Hour); p.make {
		t.Fatal("an isolated machine made a house root")
	}
}

func TestMayHoldHouseKey(t *testing.T) {
	unknown := peerWith("new", nil, false)
	unknown.Inventory.OS = "" // no inventory heard yet
	away := peerWith("nas", nil, false)
	away.Reachable = false
	snap := house.Snapshot{Peers: []house.Machine{
		peerWith("desktop", nil, false), peerWith("laptop", nil, true), unknown, away,
	}}
	for id, want := range map[string]bool{
		"desktop-id": true, "laptop-id": false, "new-id": false, "nas-id": false, "stranger-id": false, "": false,
	} {
		if got := mayHoldHouseKey(snap, id); got != want {
			t.Errorf("%q: %v, want %v", id, got, want)
		}
	}
}

func TestHTTPSStatusText(t *testing.T) {
	full := "AA BB CC DD EE FF 00 11 22 33 44 55 66 77 88 99 AA BB CC DD EE FF 00 11 22 33 44 55 66 77 88 99"
	other := strings.Replace(full, "AA", "01", 1)
	root := housekey.Info{Fingerprint: full, Generation: 1, Made: t0, MadeBy: "nas", HasKey: true}
	st := httpsStatus{Root: &root, Machines: []httpsMachine{
		{Name: "nas", Self: true, Reachable: true, Root: &root},
		{Name: "laptop", Reachable: true, Root: rootOnly(root)},
		{Name: "desktop", Reachable: false, Root: &housekey.Info{Fingerprint: other}},
		{Name: "pi", Reachable: true},
	}}
	var b bytes.Buffer
	printHTTPSStatus(&b, st)
	for _, want := range []string{
		"house root   " + full,
		"generation 1, made 2026-12-10 by nas",
		"nas      the house key",
		"laptop   the root only",
		"desktop  another root: 01 BB CC DD EE FF 00 11… (last heard; not reachable now)",
		"pi       no house root",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
	b.Reset()
	printHTTPSStatus(&b, httpsStatus{})
	if !strings.Contains(b.String(), "no house root yet") || !strings.Contains(b.String(), "jag doctor") {
		t.Errorf("no root: %s", b.String())
	}
}
