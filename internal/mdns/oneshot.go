package mdns

import (
	"net"
	"net/netip"

	"github.com/miekg/dns"
)

// oneShotTTL is the most a one-shot answer may say to cache a record for
// (RFC 6762 §6.7): the asker won't hear the goodbye when the name moves.
const oneShotTTL = 10

// answer replies to query, which came from from. A full mDNS responder asks
// from port 5353 and listens on the group, so it gets the answer there, with
// every other cache on the network. Anything else is a one-shot lookup:
// Android's resolver, and simple resolvers elsewhere, send one question from
// a temporary port and listen only there, so the answer goes straight back.
func (c *Conn) answer(query *dns.Msg, from netip.AddrPort, reply *dns.Msg) error {
	if !from.IsValid() || from.Port() == Port {
		return c.send(reply)
	}
	raw, err := oneShotReply(query, reply).Pack()
	if err != nil {
		return err
	}
	_, err = c.pc.WriteTo(raw, nil, net.UDPAddrFromAddrPort(from))
	return err
}

// oneShotReply is reply as RFC 6762 §6.7 says a one-shot asker must get it:
// the question's ID and the question repeated, as a DNS server would answer;
// no cache-flush bit, which a plain resolver would read as an unknown class;
// TTLs of at most oneShotTTL; and the records asked for in the answer
// section, the rest kept as additional records.
func oneShotReply(query, reply *dns.Msg) *dns.Msg {
	out := new(dns.Msg)
	out.Id = query.Id
	out.Response = true
	out.Authoritative = true
	out.Question = append([]dns.Question(nil), query.Question...)
	for _, rr := range append(append([]dns.RR(nil), reply.Answer...), reply.Extra...) {
		rr = dns.Copy(rr)
		h := rr.Header()
		h.Class &^= cacheFlush
		if h.Ttl > oneShotTTL {
			h.Ttl = oneShotTTL
		}
		if askedFor(query.Question, h) {
			out.Answer = append(out.Answer, rr)
		} else {
			out.Extra = append(out.Extra, rr)
		}
	}
	return out
}

func askedFor(questions []dns.Question, h *dns.RR_Header) bool {
	for _, q := range questions {
		if equalName(q.Name, h.Name) && (q.Qtype == h.Rrtype || q.Qtype == dns.TypeANY) {
			return true
		}
	}
	return false
}
