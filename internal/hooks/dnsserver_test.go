package hooks

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.uber.org/zap"
)

func startDNSServer(t *testing.T, svc *Service) (addr string, stop func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = pc.LocalAddr().String()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		pc.Close()
		t.Fatal(err)
	}
	srv := NewDNSServer(testHooksConfig(filepath.Join(t.TempDir(), "hooks.db")), svc, zap.NewNop())
	if err := srv.StartOn(pc, ln); err != nil {
		pc.Close()
		ln.Close()
		t.Fatal(err)
	}
	return addr, func() {
		if err := srv.Shutdown(context.Background()); err != nil {
			t.Errorf("dns shutdown = %v", err)
		}
	}
}

func exchange(t *testing.T, addr, network string, m *dns.Msg) *dns.Msg {
	t.Helper()
	c := &dns.Client{Net: network, Timeout: 2 * time.Second}
	in, _, err := c.Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestDNSServerAnswers(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.TXT = []string{"verification=value"}
	l.Routes = nil
	if _, err := svc.SaveLease(l); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveZone(Zone{TXT: []ZoneTXT{{Name: "_acme-challenge", Values: []string{"token"}}}}); err != nil {
		t.Fatal(err)
	}
	addr, stop := startDNSServer(t, svc)
	defer stop()

	cases := []struct {
		name, qname string
		qtype       uint16
		rcode       int
		answers     int
		logged      bool
	}{
		{"lease A", "demo.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, 1, true},
		{"lease AAAA unset", "demo.hooks.example.com.", dns.TypeAAAA, dns.RcodeSuccess, 0, true},
		{"lease TXT", "demo.hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, 1, true},
		{"lease MX", "demo.hooks.example.com.", dns.TypeMX, dns.RcodeSuccess, 1, false},
		{"under lease", "anything.demo.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, 1, true},
		{"unknown label", "nope.hooks.example.com.", dns.TypeA, dns.RcodeNameError, 0, false},
		{"outside zone", "www.example.org.", dns.TypeA, dns.RcodeRefused, 0, false},
		{"apex SOA", "hooks.example.com.", dns.TypeSOA, dns.RcodeSuccess, 1, false},
		{"apex NS", "hooks.example.com.", dns.TypeNS, dns.RcodeSuccess, 2, false},
		{"zone TXT", "_acme-challenge.hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
			m := new(dns.Msg)
			m.SetQuestion(dns.Fqdn(tc.qname), tc.qtype)
			m.RecursionDesired = true
			in := exchange(t, addr, "udp", m)
			if in.Rcode != tc.rcode || len(in.Answer) != tc.answers || in.RecursionAvailable {
				t.Fatalf("reply = rcode %d answers %d ra %v", in.Rcode, len(in.Answer), in.RecursionAvailable)
			}
			if tc.logged {
				waitUntil(t, func() bool {
					return len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})) == before+1
				})
			}
			after := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
			if tc.logged != (after == before+1) || (!tc.logged && after != before) {
				t.Fatalf("events %d -> %d, logged %v", before, after, tc.logged)
			}
		})
	}

	t.Run("mixed case", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
		m := new(dns.Msg)
		m.SetQuestion("Anything.Demo.Hooks.Example.com.", dns.TypeA)
		exchange(t, addr, "udp", m)
		waitUntil(t, func() bool {
			return len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})) == before+1
		})
		events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
		e := events[0]
		if e.Proto != ProtoDNS || e.DNS == nil || e.DNS.Name != "Anything.Demo.Hooks.Example.com." || e.DNS.CanonicalName != "anything.demo.hooks.example.com." || e.DNS.Type != "A" || e.DNS.Transport != "udp" || e.DNS.RCode != "NOERROR" || e.DNS.Class != "IN" || e.DNS.EDNSSize != 512 || len(e.DNS.Answers) != 1 || !strings.HasSuffix(e.DNS.Answers[0], "203.0.113.10") {
			t.Fatalf("event = %+v", e)
		}
		if host, _, err := net.SplitHostPort(e.Peer); err != nil || host != "127.0.0.1" {
			t.Fatalf("peer = %q", e.Peer)
		}
	})

	t.Run("tcp", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
		m := new(dns.Msg)
		m.SetQuestion("x.demo.hooks.example.com.", dns.TypeA)
		if in := exchange(t, addr, "tcp", m); in.Rcode != dns.RcodeSuccess || len(in.Answer) != 1 {
			t.Fatalf("tcp reply = %+v", in)
		}
		waitUntil(t, func() bool {
			return len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})) == before+1
		})
		events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
		if events[0].DNS.Transport != "tcp" {
			t.Fatalf("transport = %q", events[0].DNS.Transport)
		}
	})

	t.Run("axfr refused", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{}))
		m := new(dns.Msg)
		m.SetAxfr("hooks.example.com.")
		if in := exchange(t, addr, "tcp", m); in.Rcode != dns.RcodeRefused {
			t.Fatalf("axfr = %d", in.Rcode)
		}
		if after := len(mustList(t, svc.Store(), EventQuery{})); after != before {
			t.Fatalf("%d events logged for an AXFR", after-before)
		}
	})

	t.Run("two questions", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{}))
		m := new(dns.Msg)
		m.SetQuestion("a.demo.hooks.example.com.", dns.TypeA)
		m.Question = append(m.Question, dns.Question{Name: "b.demo.hooks.example.com.", Qtype: dns.TypeA, Qclass: dns.ClassINET})
		if in := exchange(t, addr, "udp", m); in.Rcode != dns.RcodeFormatError {
			t.Fatalf("two questions = %d", in.Rcode)
		}
		if after := len(mustList(t, svc.Store(), EventQuery{})); after != before {
			t.Fatalf("%d events logged for a malformed query", after-before)
		}
	})

	t.Run("other opcode", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{}))
		m := new(dns.Msg)
		m.SetQuestion("a.demo.hooks.example.com.", dns.TypeA)
		m.Opcode = dns.OpcodeNotify
		if in := exchange(t, addr, "udp", m); in.Rcode != dns.RcodeNotImplemented {
			t.Fatalf("notify = %d", in.Rcode)
		}
		if after := len(mustList(t, svc.Store(), EventQuery{})); after != before {
			t.Fatalf("%d events logged for a NOTIFY", after-before)
		}
	})

	t.Run("other class", func(t *testing.T) {
		before := len(mustList(t, svc.Store(), EventQuery{}))
		m := new(dns.Msg)
		m.SetQuestion("version.bind.", dns.TypeTXT)
		m.Question[0].Qclass = dns.ClassCHAOS
		if in := exchange(t, addr, "udp", m); in.Rcode != dns.RcodeFormatError {
			t.Fatalf("chaos = %d", in.Rcode)
		}
		if after := len(mustList(t, svc.Store(), EventQuery{})); after != before {
			t.Fatalf("%d events logged for a CHAOS query", after-before)
		}
	})
}

func TestDNSServerTruncation(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("big")
	for i := 0; i < 5; i++ {
		l.TXT = append(l.TXT, strings.Repeat("v", 200))
	}
	if _, err := svc.SaveLease(l); err != nil {
		t.Fatal(err)
	}
	addr, stop := startDNSServer(t, svc)
	defer stop()
	m := new(dns.Msg)
	m.SetQuestion("big.hooks.example.com.", dns.TypeTXT)
	plain := exchange(t, addr, "udp", m)
	if !plain.Truncated || len(plain.Answer) == 0 || len(plain.Answer) == 5 {
		t.Fatalf("plain udp = truncated %v answers %d", plain.Truncated, len(plain.Answer))
	}
	waitUntil(t, func() bool {
		return len(mustList(t, svc.Store(), EventQuery{Lease: "big"})) == 1
	})
	e := mustList(t, svc.Store(), EventQuery{Lease: "big"})[0]
	if e.DNS.Truncated != true || len(e.DNS.Answers) != len(plain.Answer) {
		t.Fatalf("event = truncated %v answers %d", e.DNS.Truncated, len(e.DNS.Answers))
	}
	m.SetEdns0(1232, false)
	withEdns := exchange(t, addr, "udp", m)
	if withEdns.Truncated || len(withEdns.Answer) != 5 || len(withEdns.Extra) != 1 {
		t.Fatalf("edns udp = truncated %v answers %d extra %d", withEdns.Truncated, len(withEdns.Answer), len(withEdns.Extra))
	}
	whole := exchange(t, addr, "tcp", m)
	if whole.Truncated || len(whole.Answer) != 5 {
		t.Fatalf("tcp = truncated %v answers %d", whole.Truncated, len(whole.Answer))
	}
}

func TestDNSServerStoreFailed(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	if svc.Store() != nil {
		t.Fatal("the store opened")
	}
	addr, stop := startDNSServer(t, svc)
	defer stop()
	for _, tc := range []struct {
		qname string
		qtype uint16
		rcode int
	}{
		{"demo.hooks.example.com.", dns.TypeA, dns.RcodeServerFailure},
		{"x.demo.hooks.example.com.", dns.TypeA, dns.RcodeServerFailure},
		{"_acme-challenge.hooks.example.com.", dns.TypeTXT, dns.RcodeServerFailure},
		{"hooks.example.com.", dns.TypeA, dns.RcodeSuccess},
		{"ns1.hooks.example.com.", dns.TypeA, dns.RcodeSuccess},
	} {
		m := new(dns.Msg)
		m.SetQuestion(tc.qname, tc.qtype)
		if in := exchange(t, addr, "udp", m); in.Rcode != tc.rcode {
			t.Fatalf("%s = %d, want %d", tc.qname, in.Rcode, tc.rcode)
		}
	}
}

func TestDNSServerShutdownTwice(t *testing.T) {
	svc := testService(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		pc.Close()
		t.Fatal(err)
	}
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.DNSAddr = pc.LocalAddr().String()
	srv := NewDNSServer(cfg, svc, zap.NewNop())
	if err := srv.StartOn(pc, ln); err != nil {
		pc.Close()
		ln.Close()
		t.Fatal(err)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("first shutdown = %v", err)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("second shutdown = %v", err)
	}
	if st := svc.Proto("dns"); st.Status != "down" || !st.Enabled || st.Addr != cfg.DNSAddr {
		t.Fatalf("dns proto = %+v", st)
	}
}

type failingListener struct {
	addr   net.Addr
	fail   chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (l *failingListener) Accept() (net.Conn, error) {
	select {
	case <-l.fail:
		return nil, errors.New("listener died")
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *failingListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *failingListener) Addr() net.Addr { return l.addr }

func TestDNSServerTransportFailure(t *testing.T) {
	svc := testService(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.DNSAddr = pc.LocalAddr().String()
	ln := &failingListener{
		addr:   pc.LocalAddr(),
		fail:   make(chan struct{}),
		closed: make(chan struct{}),
	}
	srv := NewDNSServer(cfg, svc, zap.NewNop())
	if err := srv.StartOn(pc, ln); err != nil {
		pc.Close()
		ln.Close()
		t.Fatal(err)
	}
	close(ln.fail)
	waitUntil(t, func() bool {
		return svc.Proto("dns").Status == "failed"
	})
	st := svc.Proto("dns")
	if !st.Enabled || st.Addr != cfg.DNSAddr || st.Error != "listener died" {
		t.Fatalf("dns proto = %+v", st)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown = %v", err)
	}
}
