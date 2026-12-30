package hooks

import (
	"errors"
	"net"
	"strings"

	"github.com/miekg/dns"
)

type ZoneConfig struct {
	Domain     string
	PublicIP   net.IP
	PublicIPv6 net.IP
	NS         []string
	MgmtHost   string
	Serial     uint32
}

type ZoneLookups struct {
	Lease   func(label string) (Lease, error)
	ZoneTXT func() (Zone, error)
}

type ZoneReply struct {
	RCode     int
	Answers   []dns.RR
	Authority []dns.RR
	Lease     string
	Log       bool
}

type ZoneModel struct {
	cfg    ZoneConfig
	lookup ZoneLookups
	origin string
	infra  map[string]bool
}

func NewZoneModel(cfg ZoneConfig, lookup ZoneLookups) *ZoneModel {
	origin := cfg.Domain + "."
	infra := map[string]bool{
		origin:         true,
		"mx." + origin: true,
	}
	for _, ns := range cfg.NS {
		if ns != "" {
			infra[ns+"."] = true
		}
	}
	if cfg.MgmtHost != "" {
		infra[cfg.MgmtHost+"."] = true
	}
	return &ZoneModel{cfg: cfg, lookup: lookup, origin: origin, infra: infra}
}

func (m *ZoneModel) SOA() dns.RR {
	mname := ""
	if len(m.cfg.NS) > 0 {
		mname = m.cfg.NS[0] + "."
	}
	return &dns.SOA{
		Hdr:     dns.RR_Header{Name: m.origin, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 30},
		Ns:      mname,
		Mbox:    "hostmaster." + m.origin,
		Serial:  m.cfg.Serial,
		Refresh: 3600,
		Retry:   600,
		Expire:  86400,
		Minttl:  30,
	}
}

func (m *ZoneModel) Answer(name string, qtype uint16) ZoneReply {
	if name != m.origin && !strings.HasSuffix(name, "."+m.origin) {
		return ZoneReply{RCode: dns.RcodeRefused}
	}
	if m.infra[name] {
		return m.answerInfra(name, qtype)
	}
	rel := strings.TrimSuffix(name, "."+m.origin)
	labels := strings.Split(rel, ".")
	if len(labels) > 10 || len(rel) > 253 {
		return ZoneReply{RCode: dns.RcodeNameError, Authority: []dns.RR{m.SOA()}}
	}
	if len(labels) == 1 && strings.HasPrefix(rel, "_") {
		return m.answerZoneTXT(name, rel, qtype)
	}
	return m.answerLease(name, labels, qtype)
}

func (m *ZoneModel) answerInfra(name string, qtype uint16) ZoneReply {
	switch qtype {
	case dns.TypeA:
		if len(m.cfg.PublicIP) > 0 {
			return ZoneReply{RCode: dns.RcodeSuccess, Answers: []dns.RR{m.aRecord(name, m.cfg.PublicIP, 30)}}
		}
		return ZoneReply{RCode: dns.RcodeSuccess, Authority: []dns.RR{m.SOA()}}
	case dns.TypeAAAA:
		if len(m.cfg.PublicIPv6) > 0 {
			return ZoneReply{RCode: dns.RcodeSuccess, Answers: []dns.RR{m.aaaaRecord(name, m.cfg.PublicIPv6, 30)}}
		}
		return ZoneReply{RCode: dns.RcodeSuccess, Authority: []dns.RR{m.SOA()}}
	case dns.TypeSOA:
		if name == m.origin {
			return ZoneReply{RCode: dns.RcodeSuccess, Answers: []dns.RR{m.SOA()}}
		}
	case dns.TypeNS:
		if name == m.origin && len(m.cfg.NS) > 0 {
			answers := make([]dns.RR, 0, len(m.cfg.NS))
			for _, ns := range m.cfg.NS {
				answers = append(answers, &dns.NS{
					Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 30},
					Ns:  ns + ".",
				})
			}
			return ZoneReply{RCode: dns.RcodeSuccess, Answers: answers}
		}
	}
	return ZoneReply{RCode: dns.RcodeSuccess, Authority: []dns.RR{m.SOA()}}
}

func (m *ZoneModel) answerZoneTXT(name, label string, qtype uint16) ZoneReply {
	zone, err := m.lookup.ZoneTXT()
	if err != nil {
		return ZoneReply{RCode: dns.RcodeServerFailure}
	}
	for _, entry := range zone.TXT {
		if !strings.EqualFold(entry.Name, label) {
			continue
		}
		if qtype == dns.TypeTXT && len(entry.Values) > 0 {
			return ZoneReply{RCode: dns.RcodeSuccess, Answers: m.txtRecords(name, entry.Values, 30)}
		}
		return ZoneReply{RCode: dns.RcodeSuccess, Authority: []dns.RR{m.SOA()}}
	}
	return ZoneReply{RCode: dns.RcodeNameError, Authority: []dns.RR{m.SOA()}}
}

func (m *ZoneModel) answerLease(name string, labels []string, qtype uint16) ZoneReply {
	label := labels[len(labels)-1]
	lease, err := m.lookup.Lease(label)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ZoneReply{RCode: dns.RcodeNameError, Authority: []dns.RR{m.SOA()}}
		}
		return ZoneReply{RCode: dns.RcodeServerFailure}
	}
	if len(labels) > 1 {
		// Under-lease answers are not cached so a recreated lease shows up at once.
		reply := ZoneReply{RCode: dns.RcodeSuccess, Lease: label, Log: true, Authority: []dns.RR{m.SOA()}}
		switch qtype {
		case dns.TypeA:
			if len(m.cfg.PublicIP) > 0 {
				reply.Answers = []dns.RR{m.aRecord(name, m.cfg.PublicIP, 0)}
				reply.Authority = nil
			}
		case dns.TypeAAAA:
			if len(m.cfg.PublicIPv6) > 0 {
				reply.Answers = []dns.RR{m.aaaaRecord(name, m.cfg.PublicIPv6, 0)}
				reply.Authority = nil
			}
		}
		return reply
	}
	switch qtype {
	case dns.TypeA:
		reply := ZoneReply{RCode: dns.RcodeSuccess, Lease: label, Log: true}
		if len(m.cfg.PublicIP) > 0 {
			reply.Answers = []dns.RR{m.aRecord(name, m.cfg.PublicIP, 30)}
		} else {
			reply.Authority = []dns.RR{m.SOA()}
		}
		return reply
	case dns.TypeAAAA:
		reply := ZoneReply{RCode: dns.RcodeSuccess, Lease: label, Log: true}
		if len(m.cfg.PublicIPv6) > 0 {
			reply.Answers = []dns.RR{m.aaaaRecord(name, m.cfg.PublicIPv6, 30)}
		} else {
			reply.Authority = []dns.RR{m.SOA()}
		}
		return reply
	case dns.TypeTXT:
		reply := ZoneReply{RCode: dns.RcodeSuccess, Lease: label, Log: true}
		if len(lease.TXT) > 0 {
			reply.Answers = m.txtRecords(name, lease.TXT, 30)
		} else {
			reply.Authority = []dns.RR{m.SOA()}
		}
		return reply
	case dns.TypeMX:
		return ZoneReply{RCode: dns.RcodeSuccess, Answers: []dns.RR{&dns.MX{
			Hdr:        dns.RR_Header{Name: name, Rrtype: dns.TypeMX, Class: dns.ClassINET, Ttl: 30},
			Preference: 0,
			Mx:         "mx." + m.origin,
		}}}
	}
	return ZoneReply{RCode: dns.RcodeSuccess, Authority: []dns.RR{m.SOA()}}
}

func (m *ZoneModel) aRecord(name string, ip net.IP, ttl uint32) dns.RR {
	return &dns.A{
		Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl},
		A:   ip,
	}
}

func (m *ZoneModel) aaaaRecord(name string, ip net.IP, ttl uint32) dns.RR {
	return &dns.AAAA{
		Hdr:  dns.RR_Header{Name: name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: ttl},
		AAAA: ip,
	}
}

func (m *ZoneModel) txtRecords(name string, values []string, ttl uint32) []dns.RR {
	out := make([]dns.RR, 0, len(values))
	for _, v := range values {
		out = append(out, &dns.TXT{
			Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: ttl},
			Txt: []string{v},
		})
	}
	return out
}
