package mdns

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
)

func oneShotQuestion(name string, qtype uint16) *dns.Msg {
	q := new(dns.Msg)
	q.SetQuestion(name, qtype)
	q.Id = 0x4a61
	return q
}

func TestOneShotReplyIsWhatAPlainResolverExpects(t *testing.T) {
	v4 := []netip.Addr{netip.MustParseAddr("192.0.2.73")}
	v6 := []netip.Addr{netip.MustParseAddr("fe80::1")}
	full := aliasResponse("jaggery.local.", v4, v6, aliasTTL)
	query := oneShotQuestion("jaggery.local.", dns.TypeA)

	got := oneShotReply(query, full)

	if got.Id != query.Id {
		t.Errorf("id = %#x, want the question's %#x", got.Id, query.Id)
	}
	if len(got.Question) != 1 || got.Question[0] != query.Question[0] {
		t.Errorf("question = %v, want it repeated", got.Question)
	}
	if !got.Response || !got.Authoritative {
		t.Error("not marked as an authoritative response")
	}
	if len(got.Answer) != 1 {
		t.Fatalf("answers = %v, want only the A record", got.Answer)
	}
	if a, ok := got.Answer[0].(*dns.A); !ok || a.A.String() != "192.0.2.73" {
		t.Errorf("answer = %v", got.Answer[0])
	}
	if len(got.Extra) != 2 {
		t.Errorf("extra = %v, want the AAAA and NSEC records", got.Extra)
	}
	for _, rr := range append(got.Answer, got.Extra...) {
		h := rr.Header()
		if h.Class != dns.ClassINET {
			t.Errorf("%v: class = %d, want plain IN", rr, h.Class)
		}
		if h.Ttl > oneShotTTL {
			t.Errorf("%v: ttl = %d, want at most %d", rr, h.Ttl, oneShotTTL)
		}
	}

	// The multicast answer is sent too, unchanged.
	if full.Answer[0].Header().Class&cacheFlush == 0 || full.Answer[0].Header().Ttl != aliasTTL {
		t.Error("the multicast answer was changed")
	}
}

func TestOneShotReplyMovesTheAskedRecordToTheAnswer(t *testing.T) {
	cases := []struct {
		name  string
		qname string
		qtype uint16
		want  uint16
	}{
		{"a machine's own name", "desktop.local.", dns.TypeA, dns.TypeA},
		{"the service", "_jaggery._tcp.local.", dns.TypePTR, dns.TypePTR},
		{"everything about the instance", "desktop._jaggery._tcp.local.", dns.TypeANY, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := oneShotReply(oneShotQuestion(tc.qname, tc.qtype), response(testService()))
			if len(got.Answer) == 0 {
				t.Fatal("nothing in the answer section")
			}
			for _, rr := range got.Answer {
				h := rr.Header()
				if !equalName(h.Name, tc.qname) || tc.want != 0 && h.Rrtype != tc.want {
					t.Errorf("answer holds %v, which wasn't asked for", rr)
				}
			}
			if n := len(got.Answer) + len(got.Extra); n != 4 {
				t.Errorf("%d records, want all 4 kept", n)
			}
		})
	}
}

// A one-shot asker listens only on the port it asked from: the answer must
// arrive there, as a reply to its question.
func TestAnswerSendsOneShotLookupsBackToTheAsker(t *testing.T) {
	responder, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &Conn{pc: ipv4.NewPacketConn(responder), handlers: map[int]handler{}}
	defer c.Close()

	asker, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer asker.Close()
	from := asker.LocalAddr().(*net.UDPAddr).AddrPort()

	query := oneShotQuestion("ai.local.", dns.TypeA)
	full := aliasResponse("ai.local.", []netip.Addr{netip.MustParseAddr("192.0.2.73")}, nil, aliasTTL)
	if err := c.answer(query, from, full); err != nil {
		t.Fatal(err)
	}

	asker.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, readBuffer)
	n, _, err := asker.ReadFrom(buf)
	if err != nil {
		t.Fatalf("no answer came back to the asker's port: %v", err)
	}
	var got dns.Msg
	if err := got.Unpack(buf[:n]); err != nil {
		t.Fatal(err)
	}
	if got.Id != query.Id || len(got.Answer) != 1 {
		t.Fatalf("got %v", &got)
	}
	if a := got.Answer[0].(*dns.A); a.A.String() != "192.0.2.73" {
		t.Errorf("answer = %v", a)
	}
}

// A full responder asks from 5353 and listens on the group: it gets the
// multicast answer, never a unicast one. With no interface to send on, the
// multicast send fails, which shows that's the path taken.
func TestAnswerSendsFullResponderQueriesToTheGroup(t *testing.T) {
	responder, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &Conn{pc: ipv4.NewPacketConn(responder), handlers: map[int]handler{}}
	defer c.Close()

	from := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), Port)
	full := aliasResponse("ai.local.", []netip.Addr{netip.MustParseAddr("192.0.2.73")}, nil, aliasTTL)
	if err := c.answer(oneShotQuestion("ai.local.", dns.TypeA), from, full); err == nil {
		t.Fatal("answered by unicast; want the multicast send")
	}
}
