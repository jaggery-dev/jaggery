package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/housekey"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/inventory"
)

func TestNextGenerationBeatsEveryRootKnown(t *testing.T) {
	gen := func(g int) *housekey.Info { return &housekey.Info{Generation: g} }
	snap := house.Snapshot{Peers: []house.Machine{peerWith("nas", gen(3), false), peerWith("pi", nil, false)}}
	for _, c := range []struct {
		own  *housekey.Info
		snap house.Snapshot
		want int
	}{
		{nil, house.Snapshot{}, 1},
		{gen(1), house.Snapshot{}, 2},
		{gen(1), snap, 4},
		{gen(5), snap, 6},
	} {
		if got := nextGeneration(c.snap, c.own); got != c.want {
			t.Errorf("own %v: %d, want %d", c.own, got, c.want)
		}
	}
}

func TestLaptopsRotateOnlyInAHouseOfLaptops(t *testing.T) {
	laptop := house.Machine{Inventory: inventory.Report{Laptop: true}}
	cases := []struct {
		name  string
		snap  house.Snapshot
		want  bool
		other string
	}{
		{"not a laptop", house.Snapshot{Self: house.Machine{}, Peers: []house.Machine{peerWith("nas", nil, false)}}, true, ""},
		{"a laptop with an always-on machine", house.Snapshot{Self: laptop, Peers: []house.Machine{peerWith("nas", nil, false)}}, false, "nas"},
		{"a laptop among laptops", house.Snapshot{Self: laptop, Peers: []house.Machine{peerWith("laptop-2", nil, true)}}, true, ""},
	}
	for _, c := range cases {
		ok, other := mayRotateHere(c.snap)
		if ok != c.want || other != c.other {
			t.Errorf("%s: %v %q", c.name, ok, other)
		}
	}
}

// Forgetting a machine that held the key is remembered until the house
// moves to another root.
func TestForgettingAKeyHolderAdvisesRotation(t *testing.T) {
	dir := t.TempDir()
	snap := house.Snapshot{Peers: []house.Machine{peerWith("nas", &rootA, false), peerWith("laptop", rootOnly(rootA), true)}}

	if got := noteForgottenKeyHolder(dir, snap, "laptop-id", "laptop"); got != "" {
		t.Errorf("a machine with the root only: %q", got)
	}
	if _, ok := checkRotate(dir, &rootA); ok {
		t.Error("doctor warned before anything was forgotten")
	}
	advice := noteForgottenKeyHolder(dir, snap, "nas-id", "nas")
	if !strings.Contains(advice, "nas held the house key") || !strings.Contains(advice, "jag https rotate") {
		t.Errorf("advice: %q", advice)
	}
	r, ok := checkRotate(dir, &rootA)
	if !ok || r.state != warn || !strings.Contains(r.detail, "nas") || r.fix == "" {
		t.Errorf("doctor: %v %+v", ok, r)
	}
	if _, ok := checkRotate(dir, &rootGen); ok {
		t.Error("doctor still warns once the house moved to another root")
	}
}

func TestHTTPSRotate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	if _, _, err := identity.LoadOrCreate(); err != nil {
		t.Fatal(err)
	}
	old, _ := housekey.New(1, "nas", t0)
	_ = housekey.Save(dir, old)
	snap := house.Snapshot{Self: house.Machine{MachineID: "self"}, Peers: []house.Machine{peerWith("desktop", &rootGen, false)}}
	if err := house.Save(dir, snap); err != nil {
		t.Fatal(err)
	}
	_ = noteForgottenKeyHolder(dir, house.Snapshot{Peers: []house.Machine{peerWith("pi", ptr(old.Info()), false)}}, "pi-id", "pi")

	var out bytes.Buffer
	if err := httpsRotate(strings.NewReader("\n"), &out, t0); err != nil {
		t.Fatal(err)
	}
	if h, _ := housekey.Load(dir); h.Info() != old.Info() || !strings.Contains(out.String(), "left as it was") {
		t.Fatalf("without a yes the root changed:\n%s", out.String())
	}

	out.Reset()
	if err := httpsRotate(strings.NewReader("y\n"), &out, t0); err != nil {
		t.Fatal(err)
	}
	h, err := housekey.Load(dir)
	if err != nil || !h.HasKey() || h.Generation != 3 || h.Info().Fingerprint == old.Info().Fingerprint {
		t.Fatalf("after rotate: %+v %v", h.Info(), err)
	}
	if !strings.Contains(out.String(), h.Info().Fingerprint) || !strings.Contains(out.String(), "remove") {
		t.Errorf("output:\n%s", out.String())
	}
	if _, ok := checkRotate(dir, ptr(old.Info())); ok {
		t.Error("the reminder outlived the rotation")
	}
}

func ptr[T any](v T) *T { return &v }
