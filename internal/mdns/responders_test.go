package mdns

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
)

func TestRespondersAreTheDevicesThatAnsweredForTheName(t *testing.T) {
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no loopback interface named lo")
	}
	// Sends go out over loopback from a temporary port, where nothing on
	// the machine listens; the answers are fed in below.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &Conn{pc: ipv4.NewPacketConn(pc), ifaces: []net.Interface{*lo}, handlers: map[int]handler{}}
	defer c.Close()

	pi := netip.MustParseAddr("192.0.2.73")
	printer := netip.MustParseAddr("192.0.2.50")
	result := make(chan []netip.Addr, 1)
	go func() {
		got, err := c.Responders(context.Background(), "jaggery.local", dns.TypeA, 200*time.Millisecond)
		if err != nil {
			t.Error(err)
		}
		result <- got
	}()
	for len(c.handlerList()) == 0 {
		time.Sleep(time.Millisecond)
	}
	question := new(dns.Msg)
	question.SetQuestion("jaggery.local.", dns.TypeA)
	for _, in := range []struct {
		msg  *dns.Msg
		from netip.Addr
	}{
		{aliasResponse("jaggery.local.", []netip.Addr{pi}, nil, aliasTTL), pi},
		{aliasResponse("jaggery.local.", []netip.Addr{pi}, nil, aliasTTL), pi}, // twice: listed once
		{aliasResponse("printer.local.", []netip.Addr{printer}, nil, aliasTTL), printer},
		{question, printer}, // a question, not an answer
	} {
		for _, h := range c.handlerList() {
			h(in.msg, netip.AddrPortFrom(in.from, Port))
		}
	}
	got := <-result
	if len(got) != 1 || got[0] != pi {
		t.Fatalf("responders = %v, want only %v", got, pi)
	}
	if len(c.handlerList()) != 0 {
		t.Fatal("the handler stayed after the wait")
	}
}
