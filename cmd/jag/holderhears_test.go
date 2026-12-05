package main

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
)

type fakeAsker struct {
	holder  []bool // whether each ask is answered by the holder
	asked   int
	others  []netip.Addr
	failErr error
}

var (
	holderAddr = netip.MustParseAddr("192.0.2.73")
	selfAddr   = netip.MustParseAddr("192.0.2.65")
	printer    = netip.MustParseAddr("192.0.2.50")
)

func (f *fakeAsker) WhoAnswers(context.Context, string, time.Duration) ([]netip.Addr, error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	f.asked++
	if f.asked <= len(f.holder) && f.holder[f.asked-1] {
		return []netip.Addr{holderAddr}, nil
	}
	return nil, nil
}

func (f *fakeAsker) AnyoneAnswers(context.Context, time.Duration) ([]netip.Addr, error) {
	return f.others, nil
}

// piHouse is a laptop and a Pi; the Pi holds the names (lowest id).
func piHouse() house.Snapshot {
	return house.Snapshot{
		Self: house.Machine{MachineID: "a1", Name: "laptop", Self: true, Addrs: []netip.Addr{selfAddr}},
		Peers: []house.Machine{
			{MachineID: "0b", Name: "living-room-pi", Trust: home.Approved, Reachable: true, Addrs: []netip.Addr{holderAddr}},
		},
	}
}

func TestHolderHears(t *testing.T) {
	cases := []struct {
		name   string
		snap   house.Snapshot
		ask    *fakeAsker
		state  checkState
		detail string
	}{
		{"it answers every time", piHouse(), &fakeAsker{holder: []bool{true, true, true}}, pass, "living-room-pi answers"},
		{"it misses one", piHouse(), &fakeAsker{holder: []bool{true, false, true}}, pass, "living-room-pi answers"},
		// One answer can be its routine announcement landing by chance.
		{"one answer only", piHouse(), &fakeAsker{holder: []bool{false, true, false}, others: []netip.Addr{printer}}, fail, "doesn't hear lookups"},
		{"deaf, while others answer", piHouse(), &fakeAsker{others: []netip.Addr{printer, selfAddr}}, fail, "1 other device(s) answered"},
		{"nobody answers this machine", piHouse(), &fakeAsker{others: []netip.Addr{selfAddr}}, warn, "no device on the network answered"},
		{"can't ask", piHouse(), &fakeAsker{failErr: errors.New("send failed")}, warn, "can't check: send failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := holderHears(context.Background(), "a1", tc.snap, tc.ask, []netip.Addr{selfAddr})
			if r.state != tc.state || !strings.Contains(r.detail, tc.detail) {
				t.Fatalf("got %v %q, want %v containing %q", r.state, r.detail, tc.state, tc.detail)
			}
			if r.state == fail && !strings.Contains(r.fix, "cable") {
				t.Errorf("fix %q doesn't say what to do", r.fix)
			}
		})
	}
}

func TestHolderHearsOnlyChecksAnotherMachine(t *testing.T) {
	// This machine holds the names: lower id, not a laptop.
	snap := piHouse()
	snap.Self.MachineID = "00"
	ask := &fakeAsker{}
	r := holderHears(context.Background(), "00", snap, ask, []netip.Addr{selfAddr})
	if r.state != pass || ask.asked != 0 {
		t.Fatalf("got %v %q after %d asks; want a pass without asking", r.state, r.detail, ask.asked)
	}
}
