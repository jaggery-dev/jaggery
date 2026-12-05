package mdns

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
)

// testConn sends for real, over loopback from a temporary port, so nothing
// on the machine hears it; sent shows each message.
func testConn(t *testing.T) (*Conn, <-chan *dns.Msg) {
	t.Helper()
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no loopback interface named lo")
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	msgs := make(chan *dns.Msg, 100)
	c := &Conn{pc: ipv4.NewPacketConn(pc), ifaces: []net.Interface{*lo}, handlers: map[int]handler{}, sent: func(m *dns.Msg) { msgs <- m }}
	t.Cleanup(func() { c.Close() })
	return c, msgs
}

// addrSource is a machine's addresses, changed by the test.
type addrSource struct {
	mu    sync.Mutex
	addrs []netip.Addr
}

func (a *addrSource) get() []netip.Addr {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]netip.Addr(nil), a.addrs...)
}

func (a *addrSource) set(addrs ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addrs = nil
	for _, s := range addrs {
		a.addrs = append(a.addrs, netip.MustParseAddr(s))
	}
}

// aRecords are the IPv4 addresses a message gives for name, and whether
// each carries the cache-flush bit.
func aRecords(msg *dns.Msg, name string) (addrs []string, flush bool) {
	flush = true
	for _, rr := range append(msg.Answer, msg.Extra...) {
		if a, ok := rr.(*dns.A); ok && equalName(a.Hdr.Name, name) {
			addrs = append(addrs, a.A.String())
			flush = flush && a.Hdr.Class&cacheFlush != 0
		}
	}
	return addrs, flush
}

// waitFor returns the first message giving name exactly want, failing after
// a few address checks.
func waitFor(t *testing.T, msgs <-chan *dns.Msg, name string, want ...string) *dns.Msg {
	t.Helper()
	deadline := time.After(3 * addrCheck)
	for {
		select {
		case msg := <-msgs:
			got, _ := aRecords(msg, name)
			if len(got) == len(want) && (len(got) == 0 || got[0] == want[0]) && (len(got) < 2 || got[1] == want[1]) {
				return msg
			}
		case <-deadline:
			t.Fatalf("%s was never announced at %v", name, want)
			return nil
		}
	}
}

// A machine that loses an address (a USB network adapter unplugged) says so
// within seconds, and the cache-flush bit drops the old address from caches.
func TestServeAnnouncesChangedAddresses(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for an address check")
	}
	c, msgs := testConn(t)
	addrs := &addrSource{}
	addrs.set("192.0.2.10", "198.51.100.1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx, testService(), addrs.get)

	waitFor(t, msgs, "desktop.local.", "192.0.2.10", "198.51.100.1")
	addrs.set("192.0.2.10")
	msg := waitFor(t, msgs, "desktop.local.", "192.0.2.10")
	if _, flush := aRecords(msg, "desktop.local."); !flush {
		t.Error("no cache-flush bit: caches would keep the old address until it expires")
	}
}

func TestServeAliasAnnouncesChangedAddresses(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for an address check")
	}
	c, msgs := testConn(t)
	addrs := &addrSource{}
	addrs.set("192.0.2.10", "198.51.100.1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.ServeAlias(ctx, "names-test.local", addrs.get, nil, func(bool) bool { return true })

	waitFor(t, msgs, "names-test.local.", "192.0.2.10", "198.51.100.1")
	addrs.set("192.0.2.77")
	waitFor(t, msgs, "names-test.local.", "192.0.2.77")

	// Its answers to questions use the new address too.
	for _, h := range c.handlerList() {
		q := new(dns.Msg)
		q.SetQuestion("names-test.local.", dns.TypeA)
		h(q, netip.AddrPortFrom(netip.MustParseAddr("192.0.2.50"), Port))
	}
	waitFor(t, msgs, "names-test.local.", "192.0.2.77")
}

// A send that fails (no network for a moment) used to end the announcer for
// good: the machine's name was never announced again.
func TestServeKeepsAnnouncingAfterAFailedSend(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for an address check")
	}
	c, msgs := testConn(t)
	lo := c.ifaces
	c.ifaces = nil // every send fails
	addrs := &addrSource{}
	addrs.set("192.0.2.10")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, testService(), addrs.get) }()
	waitFor(t, msgs, "desktop.local.", "192.0.2.10")

	c.mu.Lock()
	c.ifaces = lo // the network is back
	c.mu.Unlock()
	addrs.set("192.0.2.11")
	waitFor(t, msgs, "desktop.local.", "192.0.2.11")
	select {
	case err := <-done:
		t.Fatalf("Serve ended: %v", err)
	default:
	}
}

func TestSetInterfacesJoinsTheNewSetAndKeepsTheOldOnFailure(t *testing.T) {
	c, _ := testConn(t)
	lo := c.ifaces
	c.ifaces = nil

	if err := c.SetInterfaces(lo); err != nil {
		t.Fatal(err)
	}
	if got := c.Interfaces(); len(got) != 1 || got[0].Index != lo[0].Index {
		t.Fatalf("interfaces = %v", got)
	}

	gone := net.Interface{Index: 1 << 20, Name: "usb0"}
	if err := c.SetInterfaces([]net.Interface{gone}); err == nil {
		t.Fatal("moved to an interface that doesn't exist")
	}
	if got := c.Interfaces(); len(got) != 1 || got[0].Index != lo[0].Index {
		t.Fatalf("a failed move changed the interfaces to %v", got)
	}

	if err := c.SetInterfaces(append([]net.Interface{gone}, lo...)); err != nil {
		t.Fatalf("one usable interface should be enough: %v", err)
	}
	if got := c.Interfaces(); len(got) != 1 || got[0].Index != lo[0].Index {
		t.Fatalf("interfaces = %v, want only the one joined", got)
	}
}
