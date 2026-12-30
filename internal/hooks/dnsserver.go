package hooks

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"github.com/miekg/dns"
	"go.uber.org/zap"
)

type DNSServer struct {
	cfg   config.HooksConfig
	svc   *Service
	log   *zap.Logger
	model *ZoneModel
	udp   *dns.Server
	tcp   *dns.Server

	mu      sync.Mutex
	stopped bool
}

type dnsAdapter struct {
	s       *DNSServer
	network string
}

func (a dnsAdapter) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	a.s.ServeDNS(w, r, a.network)
}

func NewDNSServer(cfg config.HooksConfig, svc *Service, log *zap.Logger) *DNSServer {
	if log == nil {
		log = zap.NewNop()
	}
	model := NewZoneModel(ZoneConfig{
		Domain:     cfg.Domain,
		PublicIP:   net.ParseIP(cfg.PublicIP),
		PublicIPv6: net.ParseIP(cfg.PublicIPv6),
		NS:         cfg.NS,
		MgmtHost:   cfg.ManagementHost,
		Serial:     uint32(time.Now().Unix()),
	}, ZoneLookups{
		Lease:   svc.Lease,
		ZoneTXT: svc.Zone,
	})
	return &DNSServer{cfg: cfg, svc: svc, log: log, model: model}
}

func (s *DNSServer) Start() error {
	pc, err := net.ListenPacket("udp", s.cfg.DNSAddr)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", s.cfg.DNSAddr)
	if err != nil {
		pc.Close()
		return err
	}
	if err := s.StartOn(pc, ln); err != nil {
		return err
	}
	s.svc.SetProto("dns", ProtoState{Enabled: true, Addr: s.cfg.DNSAddr, Status: "up"})
	return nil
}

func (s *DNSServer) StartOn(pc net.PacketConn, ln net.Listener) error {
	udp := &dns.Server{PacketConn: pc, Handler: dnsAdapter{s, "udp"}, UDPSize: 1232}
	tcp := &dns.Server{Listener: ln, Handler: dnsAdapter{s, "tcp"}}
	udpStarted := make(chan struct{})
	tcpStarted := make(chan struct{})
	udpErr := make(chan error, 1)
	tcpErr := make(chan error, 1)

	run := func(srv *dns.Server, transport string, started chan struct{}, errCh chan error) {
		began := false
		srv.NotifyStartedFunc = func() {
			began = true
			close(started)
		}
		err := srv.ActivateAndServe()
		errCh <- err
		if err != nil {
			s.log.Warn("DNS server stopped", zap.String("transport", transport), zap.Error(err))
			if began {
				s.svc.SetProto("dns", ProtoState{Enabled: true, Addr: s.cfg.DNSAddr, Status: "failed", Error: err.Error()})
			}
		}
	}
	go run(udp, "udp", udpStarted, udpErr)
	go run(tcp, "tcp", tcpStarted, tcpErr)

	wait := func(transport string, started <-chan struct{}, errCh <-chan error) error {
		select {
		case <-started:
			return nil
		case err := <-errCh:
			if err == nil {
				err = errors.New("server stopped before starting")
			}
			return fmt.Errorf("dns %s: %w", transport, err)
		}
	}
	if err := wait("udp", udpStarted, udpErr); err != nil {
		pc.Close()
		if tcpWaitErr := wait("tcp", tcpStarted, tcpErr); tcpWaitErr == nil {
			tcp.ShutdownContext(context.Background())
		} else {
			ln.Close()
		}
		return err
	}
	if err := wait("tcp", tcpStarted, tcpErr); err != nil {
		ln.Close()
		udp.ShutdownContext(context.Background())
		return err
	}
	s.udp = udp
	s.tcp = tcp
	return nil
}

func (s *DNSServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped = true
	var errs []error
	if s.udp != nil {
		errs = append(errs, s.udp.ShutdownContext(ctx))
	}
	if s.tcp != nil {
		errs = append(errs, s.tcp.ShutdownContext(ctx))
	}
	s.svc.SetProto("dns", ProtoState{Enabled: true, Addr: s.cfg.DNSAddr, Status: "down"})
	return errors.Join(errs...)
}

func (s *DNSServer) ServeDNS(w dns.ResponseWriter, r *dns.Msg, network string) {
	if len(r.Question) != 1 || r.Question[0].Qclass != dns.ClassINET {
		m := new(dns.Msg)
		m.SetRcodeFormatError(r)
		w.WriteMsg(m)
		return
	}
	if r.Opcode != dns.OpcodeQuery {
		m := new(dns.Msg)
		m.SetRcode(r, dns.RcodeNotImplemented)
		w.WriteMsg(m)
		return
	}
	q := r.Question[0]
	if q.Qtype == dns.TypeAXFR {
		m := new(dns.Msg)
		m.SetRcode(r, dns.RcodeRefused)
		w.WriteMsg(m)
		return
	}

	opt := r.IsEdns0()
	if opt != nil && opt.Version() != 0 {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Rcode = dns.RcodeBadVers
		m.SetEdns0(1232, false)
		w.WriteMsg(m)
		return
	}
	size := uint16(dns.MinMsgSize)
	if opt != nil {
		size = opt.UDPSize()
		if size < dns.MinMsgSize {
			size = dns.MinMsgSize
		}
		if size > 1232 {
			size = 1232
		}
	}
	name := strings.ToLower(dns.Fqdn(q.Name))
	reply := s.model.Answer(name, q.Qtype)
	msg := new(dns.Msg)
	msg.SetReply(r)
	msg.Authoritative = reply.RCode != dns.RcodeRefused && reply.RCode != dns.RcodeServerFailure
	msg.Rcode = reply.RCode
	msg.Answer = reply.Answers
	msg.Ns = reply.Authority
	if opt != nil {
		msg.SetEdns0(1232, false)
	}
	if network == "udp" {
		msg.Truncate(int(size))
	}
	if reply.Log {
		answers := make([]string, len(msg.Answer))
		for i, rr := range msg.Answer {
			answers[i] = rr.String()
		}
		s.svc.RecordAsync(Event{
			Lease: reply.Lease,
			Proto: ProtoDNS,
			Peer:  w.RemoteAddr().String(),
			DNS: &DNSEvent{
				DNSSummary: DNSSummary{
					Name:      q.Name,
					Type:      dns.TypeToString[q.Qtype],
					Transport: network,
					RCode:     dns.RcodeToString[reply.RCode],
					Answers:   answers,
					Truncated: msg.Truncated,
				},
				CanonicalName: name,
				Class:         dns.ClassToString[q.Qclass],
				EDNSSize:      size,
			},
		}, nil)
	}
	w.WriteMsg(msg)
}
