package main

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/netif"
)

// A service that starts before Wi-Fi joins waits for it, instead of exiting
// (launchd's first runs at boot died with "no usable network interface").
func TestWaitForNetwork(t *testing.T) {
	calls := 0
	usable := func() ([]netif.Interface, map[string]string, error) {
		calls++
		if calls < 3 {
			return nil, map[string]string{"en0": "no routable address"}, nil
		}
		return []netif.Interface{{Name: "en0"}}, nil, nil
	}
	var out bytes.Buffer
	ifaces, _, err := waitForNetwork(usable, time.Millisecond, &out)
	if err != nil || len(ifaces) != 1 || calls != 3 {
		t.Fatalf("got %v, %v after %d checks", ifaces, err, calls)
	}
	if got := out.String(); strings.Count(got, "waiting") != 1 || !strings.Contains(got, "network found") {
		t.Fatalf("said %q", got)
	}

	// With a network from the start, it says nothing.
	out.Reset()
	if _, _, err := waitForNetwork(usable, time.Millisecond, &out); err != nil || out.Len() != 0 {
		t.Fatalf("%v, said %q", err, out.String())
	}
}

func TestScanReportIgnoresOneFailure(t *testing.T) {
	var r scanReport
	boom := errors.New("sendmsg: no route to host")
	if msg := r.failed(boom); msg != "" {
		t.Fatalf("the first failure was reported: %q", msg)
	}
	if msg := r.worked(); msg != "" {
		t.Fatalf("recovery from an unreported failure was reported: %q", msg)
	}
	r.failed(boom)
	if msg := r.failed(boom); !strings.Contains(msg, "2 in a row") {
		t.Fatalf("two failures in a row: %q", msg)
	}
	if msg := r.failed(boom); msg != "" {
		t.Fatalf("a third failure was reported again: %q", msg)
	}
	if msg := r.worked(); msg != "peer scans work again" {
		t.Fatalf("recovery: %q", msg)
	}
}

type fakeSession struct {
	set  chan []netif.Interface
	fail error
}

func (f *fakeSession) SetInterfaces(ifaces []netif.Interface) error {
	if f.fail != nil {
		return f.fail
	}
	f.set <- ifaces
	return nil
}

func iface(name string, addrs ...string) netif.Interface {
	i := netif.Interface{Name: name}
	for _, a := range addrs {
		i.Addrs = append(i.Addrs, netip.MustParseAddr(a))
	}
	return i
}

// An agent that started with a USB network adapter plugged in kept
// announcing the adapter's address after it was unplugged, until restarted.
func TestWatchNetworkMovesTheSessionWhenTheNetworkChanges(t *testing.T) {
	wifi := iface("wlan0", "192.0.2.10")
	usb := iface("usb0", "198.51.100.1")
	steps := [][]netif.Interface{
		{wifi, usb}, // unchanged
		{wifi},      // the adapter unplugged
		{wifi},
		nil,    // the network gone: keep the last one
		{wifi}, // and back, unchanged
		{iface("wlan0", "192.0.2.77"), iface("eth0", "192.0.2.11")}, // a new address and a cable
	}
	var mu sync.Mutex
	step := 0
	usable := func() ([]netif.Interface, map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if step >= len(steps) {
			return steps[len(steps)-1], nil, nil
		}
		step++
		return steps[step-1], nil, nil
	}

	session := &fakeSession{set: make(chan []netif.Interface, 10)}
	var out syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		watchNetwork(ctx, session, []netif.Interface{wifi, usb}, usable, time.Millisecond, &out)
		close(done)
	}()

	for _, want := range [][]netif.Interface{steps[1], steps[5]} {
		select {
		case got := <-session.set:
			if !sameNetwork(got, want) {
				t.Fatalf("moved to %v, want %v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("never moved to %v", want)
		}
	}
	cancel()
	<-done
	if len(session.set) != 0 {
		t.Fatalf("moved %d more times", len(session.set))
	}
	want := []string{
		"network changed: announcing on wlan0 (192.0.2.10)",
		"network lost: waiting for one",
		"network back",
		"network changed: announcing on wlan0 (192.0.2.77), eth0 (192.0.2.11)",
	}
	if got := strings.Split(strings.TrimSpace(out.String()), "\n"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("said:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWatchNetworkKeepsTryingWhenTheMoveFails(t *testing.T) {
	session := &fakeSession{fail: errors.New("could not join the group")}
	usable := func() ([]netif.Interface, map[string]string, error) {
		return []netif.Interface{iface("eth0", "192.0.2.11")}, nil, nil
	}
	var out syncBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	watchNetwork(ctx, session, []netif.Interface{iface("wlan0", "192.0.2.10")}, usable, time.Millisecond, &out)
	if n := strings.Count(out.String(), "announcing on it failed"); n < 2 {
		t.Fatalf("tried %d times; said %q", n, out.String())
	}
}

func TestSameNetwork(t *testing.T) {
	a := iface("wlan0", "192.0.2.10", "192.0.2.20")
	cases := []struct {
		name string
		x, y []netif.Interface
		want bool
	}{
		{"identical", []netif.Interface{a}, []netif.Interface{a}, true},
		{"addresses in another order", []netif.Interface{a}, []netif.Interface{iface("wlan0", "192.0.2.20", "192.0.2.10")}, true},
		{"interfaces in another order", []netif.Interface{a, iface("eth0", "192.0.2.11")}, []netif.Interface{iface("eth0", "192.0.2.11"), a}, true},
		{"only the IPv6 link-local changed", []netif.Interface{a}, []netif.Interface{{Name: "wlan0", Addrs: a.Addrs, LinkLocal6: []netip.Addr{netip.MustParseAddr("fe80::1")}}}, true},
		{"an address gone", []netif.Interface{a}, []netif.Interface{iface("wlan0", "192.0.2.10")}, false},
		{"a new address", []netif.Interface{a}, []netif.Interface{iface("wlan0", "192.0.2.10", "192.0.2.30")}, false},
		{"an interface gone", []netif.Interface{a, iface("usb0", "198.51.100.1")}, []netif.Interface{a}, false},
		{"another interface", []netif.Interface{a}, []netif.Interface{iface("eth0", "192.0.2.10", "192.0.2.20")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameNetwork(tc.x, tc.y); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

// syncBuffer is a bytes.Buffer safe to write from the watcher's goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
