// Package mdns is a minimal multicast DNS participant: enough to announce one
// service and find others, with the socket setup both target platforms need.
//
// It exists because the libraries we tried give no control over the *sending*
// socket, and on macOS an unscoped socket cannot send to 224.0.0.0/4 at all.
// Since answering a query is itself a send, that made our responder invisible.
// See tech-specs/decisions.md, "Discovery and names".
package mdns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
)

const (
	// Port is the mDNS port, shared with the platform responder.
	Port = 5353

	// defaultTTL is what RFC 6762 recommends for shared records.
	defaultTTL = 120

	// addrCheck is how often an announcer looks for changed addresses, so a
	// machine that moves network or loses an interface says so within
	// seconds instead of at its next routine announcement.
	addrCheck = 5 * time.Second

	readBuffer = 9000
)

var groupV4 = net.IPv4(224, 0, 0, 251)

// Entry is a discovered service instance.
type Entry struct {
	Instance string
	Host     string
	Port     int
	Text     []string
	Addrs    []netip.Addr
}

// Service is what this machine advertises.
type Service struct {
	Instance string // e.g. "desktop"
	Type     string // e.g. "_jaggery._tcp"
	Host     string // e.g. "desktop.local."
	Port     int
	Text     []string
	Addrs    []netip.Addr // filled in from Serve's addrs at each announcement
}

func (s Service) instanceFQDN() string {
	return fmt.Sprintf("%s.%s.local.", s.Instance, s.Type)
}

func (s Service) typeFQDN() string {
	return s.Type + ".local."
}

// handler sees every message read, with the address and port it came from.
type handler func(*dns.Msg, netip.AddrPort)

// Conn is a bound mDNS socket. One per agent; queries and responses share it
// because only one socket can usefully hold the port.
type Conn struct {
	pc *ipv4.PacketConn

	// sendMu keeps one send's choice of interface from being changed by
	// another send between setting it and writing.
	sendMu sync.Mutex

	mu       sync.Mutex
	ifaces   []net.Interface
	handlers map[int]handler
	nextID   int
	closed   bool

	sent func(*dns.Msg) // tests see each message sent; nil otherwise
}

// Open binds port 5353 and joins the mDNS group on every supplied interface.
func Open(ifaces []net.Interface) (*Conn, error) {
	if len(ifaces) == 0 {
		return nil, errors.New("mdns: no interfaces to listen on")
	}

	lc := net.ListenConfig{Control: control}
	packetConn, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", Port))
	if err != nil {
		return nil, fmt.Errorf("mdns: binding port %d: %w", Port, err)
	}

	pc := ipv4.NewPacketConn(packetConn)
	joined := make([]net.Interface, 0, len(ifaces))
	var joinErrs []error
	for _, iface := range ifaces {
		if err := pc.JoinGroup(&iface, &net.UDPAddr{IP: groupV4}); err != nil {
			joinErrs = append(joinErrs, fmt.Errorf("%s: %w", iface.Name, err))
			continue
		}
		joined = append(joined, iface)
	}
	if len(joined) == 0 {
		pc.Close()
		return nil, fmt.Errorf("mdns: could not join the group on any interface: %w", errors.Join(joinErrs...))
	}

	_ = pc.SetMulticastTTL(255)
	_ = pc.SetMulticastLoopback(true)

	return &Conn{pc: pc, ifaces: joined, handlers: make(map[int]handler)}, nil
}

// Interfaces reports the interfaces the group was actually joined on.
func (c *Conn) Interfaces() []net.Interface {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]net.Interface(nil), c.ifaces...)
}

// SetInterfaces moves the socket to a new set of interfaces: it joins the
// group on the ones that are new and leaves the ones that are gone, so a
// network that appears after start-up (Wi-Fi joining, a cable plugged in) is
// used without a restart. If the group can't be joined on any of them, the
// old set is kept and the error returned.
func (c *Conn) SetInterfaces(ifaces []net.Interface) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	had := make(map[int]bool, len(c.ifaces))
	for _, iface := range c.ifaces {
		had[iface.Index] = true
	}
	want := make(map[int]bool, len(ifaces))
	joined := make([]net.Interface, 0, len(ifaces))
	var errs []error
	for _, iface := range ifaces {
		want[iface.Index] = true
		if !had[iface.Index] {
			if err := c.pc.JoinGroup(&iface, &net.UDPAddr{IP: groupV4}); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", iface.Name, err))
				continue
			}
		}
		joined = append(joined, iface)
	}
	if len(joined) == 0 {
		return fmt.Errorf("mdns: could not join the group on any interface: %w", errors.Join(errs...))
	}
	for _, iface := range c.ifaces {
		if !want[iface.Index] {
			_ = c.pc.LeaveGroup(&iface, &net.UDPAddr{IP: groupV4}) // fails if it's already gone
		}
	}
	c.ifaces = joined
	return nil
}

func (c *Conn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return c.pc.Close()
}

func (c *Conn) addHandler(h handler) (remove func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.nextID
	c.nextID++
	c.handlers[id] = h
	return func() {
		c.mu.Lock()
		delete(c.handlers, id)
		c.mu.Unlock()
	}
}

// Run reads packets until the context is cancelled or the conn is closed.
func (c *Conn) Run(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		c.pc.SetReadDeadline(time.Now())
	}()

	buf := make([]byte, readBuffer)
	for {
		n, _, src, err := c.pc.ReadFrom(buf)
		if err != nil {
			c.mu.Lock()
			closed := c.closed
			c.mu.Unlock()
			if ctx.Err() != nil || closed {
				return nil
			}
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				continue
			}
			return fmt.Errorf("mdns: read: %w", err)
		}

		msg := new(dns.Msg)
		if msg.Unpack(buf[:n]) != nil {
			continue
		}

		var from netip.AddrPort
		if udp, ok := src.(*net.UDPAddr); ok {
			if a, ok := netip.AddrFromSlice(udp.IP); ok {
				from = netip.AddrPortFrom(a.Unmap(), uint16(udp.Port))
			}
		}

		c.mu.Lock()
		snapshot := make([]handler, 0, len(c.handlers))
		for _, h := range c.handlers {
			snapshot = append(snapshot, h)
		}
		c.mu.Unlock()

		for _, h := range snapshot {
			h(msg, from)
		}
	}
}

// send writes a message to the group on every joined interface, setting the
// outbound interface each time. Without that, macOS has no route and fails.
func (c *Conn) send(msg *dns.Msg) error {
	if c.sent != nil {
		c.sent(msg)
	}
	raw, err := msg.Pack()
	if err != nil {
		return fmt.Errorf("mdns: packing message: %w", err)
	}

	dst := &net.UDPAddr{IP: groupV4, Port: Port}
	ifaces := c.Interfaces()
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	var errs []error
	for _, iface := range ifaces {
		if err := c.pc.SetMulticastInterface(&iface); err != nil {
			errs = append(errs, fmt.Errorf("%s: scoping: %w", iface.Name, err))
			continue
		}
		if _, err := c.pc.WriteTo(raw, nil, dst); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", iface.Name, err))
		}
	}
	if len(errs) == len(ifaces) {
		return fmt.Errorf("mdns: send failed on every interface: %w", errors.Join(errs...))
	}
	return nil
}

// Query asks for a service type and collects answers until the timeout.
func (c *Conn) Query(ctx context.Context, serviceType string, timeout time.Duration) ([]Entry, error) {
	var (
		mu       sync.Mutex
		gathered = make(map[string]*Entry)
	)

	remove := c.addHandler(func(msg *dns.Msg, _ netip.AddrPort) {
		if len(msg.Answer) == 0 && len(msg.Extra) == 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		collect(gathered, msg, serviceType+".local.")
	})
	defer remove()

	question := new(dns.Msg)
	question.SetQuestion(serviceType+".local.", dns.TypePTR)
	// RFC 6762: multicast queries carry a zero ID and no recursion flag.
	question.Id = 0
	question.RecursionDesired = false

	if err := c.send(question); err != nil {
		return nil, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}

	mu.Lock()
	defer mu.Unlock()
	entries := make([]Entry, 0, len(gathered))
	for _, e := range gathered {
		if e.Host != "" || len(e.Addrs) > 0 {
			entries = append(entries, *e)
		}
	}
	return entries, nil
}

// collect folds the records of one message into entries keyed by instance.
func collect(into map[string]*Entry, msg *dns.Msg, typeFQDN string) {
	entryFor := func(instance string) *Entry {
		if e, ok := into[instance]; ok {
			return e
		}
		e := &Entry{Instance: instance}
		into[instance] = e
		return e
	}

	hostToInstance := make(map[string]string)
	records := append(append([]dns.RR{}, msg.Answer...), msg.Extra...)

	for _, rr := range records {
		if ptr, ok := rr.(*dns.PTR); ok && equalName(ptr.Hdr.Name, typeFQDN) {
			entryFor(trimInstance(ptr.Ptr, typeFQDN))
		}
	}

	for _, rr := range records {
		switch v := rr.(type) {
		case *dns.SRV:
			instance := trimInstance(v.Hdr.Name, typeFQDN)
			if _, known := into[instance]; !known {
				continue
			}
			e := entryFor(instance)
			e.Host, e.Port = v.Target, int(v.Port)
			hostToInstance[dns.CanonicalName(v.Target)] = instance
		case *dns.TXT:
			instance := trimInstance(v.Hdr.Name, typeFQDN)
			if _, known := into[instance]; known {
				entryFor(instance).Text = append(entryFor(instance).Text, v.Txt...)
			}
		}
	}

	for _, rr := range records {
		a, ok := rr.(*dns.A)
		if !ok {
			continue
		}
		instance, ok := hostToInstance[dns.CanonicalName(a.Hdr.Name)]
		if !ok {
			continue
		}
		if addr, ok := netip.AddrFromSlice(a.A); ok {
			e := entryFor(instance)
			addr = addr.Unmap()
			if !containsAddr(e.Addrs, addr) {
				e.Addrs = append(e.Addrs, addr)
			}
		}
	}
}

// Serve announces a service and answers queries for it until ctx is done.
// addrs gives the machine's current addresses; it is read for every answer,
// and a change is announced within addrCheck. A failed send (the network
// gone for a moment) doesn't stop it: the next one is tried as usual.
func (c *Conn) Serve(ctx context.Context, svc Service, addrs func() []netip.Addr) error {
	current := func() Service {
		s := svc
		s.Addrs = addrs()
		return s
	}
	remove := c.addHandler(func(msg *dns.Msg, from netip.AddrPort) {
		if msg.Response || len(msg.Question) == 0 {
			return
		}
		s := current()
		for _, q := range msg.Question {
			if c.shouldAnswer(q, s) {
				_ = c.answer(msg, from, response(s))
				return
			}
		}
	})
	defer remove()

	// Announce unsolicited so peers learn about us without having to ask.
	announced := current()
	_ = c.send(response(announced))
	last := time.Now()

	ticker := time.NewTicker(addrCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		now := current()
		if sameAddrs(now.Addrs, announced.Addrs) && time.Since(last) < defaultTTL/2*time.Second {
			continue
		}
		_ = c.send(response(now))
		announced, last = now, time.Now()
	}
}

// sameAddrs reports whether a and b hold the same addresses, in any order.
func sameAddrs(a, b []netip.Addr) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !containsAddr(b, x) {
			return false
		}
	}
	return true
}

func (c *Conn) shouldAnswer(q dns.Question, svc Service) bool {
	switch q.Qtype {
	case dns.TypePTR:
		return equalName(q.Name, svc.typeFQDN())
	case dns.TypeSRV, dns.TypeTXT, dns.TypeANY:
		return equalName(q.Name, svc.instanceFQDN())
	case dns.TypeA:
		return equalName(q.Name, svc.Host)
	default:
		return false
	}
}

func response(svc Service) *dns.Msg {
	msg := new(dns.Msg)
	msg.Response = true
	msg.Authoritative = true

	instance := svc.instanceFQDN()
	msg.Answer = []dns.RR{
		&dns.PTR{
			Hdr: dns.RR_Header{Name: svc.typeFQDN(), Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: defaultTTL},
			Ptr: instance,
		},
		&dns.SRV{
			Hdr:    dns.RR_Header{Name: instance, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: defaultTTL},
			Target: svc.Host,
			Port:   uint16(svc.Port),
		},
		&dns.TXT{
			Hdr: dns.RR_Header{Name: instance, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: defaultTTL},
			Txt: svc.Text,
		},
	}

	for _, addr := range svc.Addrs {
		if !addr.Is4() {
			continue
		}
		// Cache-flush: the machine's name has only these addresses, so one
		// it no longer has is dropped from caches now, not when it expires.
		msg.Extra = append(msg.Extra, &dns.A{
			Hdr: dns.RR_Header{Name: svc.Host, Rrtype: dns.TypeA, Class: dns.ClassINET | cacheFlush, Ttl: defaultTTL},
			A:   net.IP(addr.AsSlice()),
		})
	}
	return msg
}

func equalName(a, b string) bool {
	return dns.CanonicalName(a) == dns.CanonicalName(b)
}

func containsAddr(addrs []netip.Addr, want netip.Addr) bool {
	for _, a := range addrs {
		if a == want {
			return true
		}
	}
	return false
}

// trimInstance turns "desktop._jaggery._tcp.local." into "desktop".
func trimInstance(name, typeFQDN string) string {
	canonical := dns.CanonicalName(name)
	suffix := "." + dns.CanonicalName(typeFQDN)
	if len(canonical) > len(suffix) && canonical[len(canonical)-len(suffix):] == suffix {
		return canonical[:len(canonical)-len(suffix)]
	}
	return canonical
}

// Responders asks the network about name and returns the addresses that
// answered within timeout: each device whose response carried a record for
// name. Some of them may have been announcing anyway rather than answering.
func (c *Conn) Responders(ctx context.Context, name string, qtype uint16, timeout time.Duration) ([]netip.Addr, error) {
	name = dns.Fqdn(name)
	var (
		mu   sync.Mutex
		seen []netip.Addr
	)
	remove := c.addHandler(func(msg *dns.Msg, src netip.AddrPort) {
		from := src.Addr()
		if !msg.Response || !from.IsValid() {
			return
		}
		for _, rr := range append(msg.Answer, msg.Extra...) {
			if equalName(rr.Header().Name, name) {
				mu.Lock()
				if !containsAddr(seen, from) {
					seen = append(seen, from)
				}
				mu.Unlock()
				return
			}
		}
	})
	defer remove()

	question := new(dns.Msg)
	question.SetQuestion(name, qtype)
	question.Id = 0
	question.RecursionDesired = false
	if err := c.send(question); err != nil {
		return nil, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]netip.Addr(nil), seen...), nil
}

// LookupAddr asks the network which .local name holds addr (a reverse PTR
// query), the way phones and laptops name themselves. Empty when nothing
// answers before the timeout.
func (c *Conn) LookupAddr(ctx context.Context, addr netip.Addr, timeout time.Duration) (string, error) {
	reverse, err := dns.ReverseAddr(addr.String())
	if err != nil {
		return "", err
	}
	found := make(chan string, 1)
	remove := c.addHandler(func(msg *dns.Msg, _ netip.AddrPort) {
		for _, rr := range append(msg.Answer, msg.Extra...) {
			if ptr, ok := rr.(*dns.PTR); ok && equalName(ptr.Hdr.Name, reverse) {
				select {
				case found <- strings.TrimSuffix(ptr.Ptr, "."):
				default:
				}
				return
			}
		}
	})
	defer remove()

	question := new(dns.Msg)
	question.SetQuestion(reverse, dns.TypePTR)
	question.Id = 0
	question.RecursionDesired = false
	if err := c.send(question); err != nil {
		return "", err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case name := <-found:
		return name, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "", nil
	}
}
