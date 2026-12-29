package hooks

import (
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func recordData(rrs []dns.RR) []string {
	var out []string
	for _, rr := range rrs {
		fields := strings.Split(rr.String(), "\t")
		if len(fields) > 4 {
			out = append(out, strings.Join(fields[4:], "\t"))
		}
	}
	return out
}

var demoLease = Lease{
	Label: "demo",
	TXT:   []string{"verification=value", "second=value"},
}

var demoZone = Zone{
	TXT: []ZoneTXT{{Name: "_acme-challenge", Values: []string{"token"}}},
}

func testZoneConfig() ZoneConfig {
	return ZoneConfig{
		Domain:   "hooks.example.com",
		PublicIP: net.ParseIP("203.0.113.10"),
		NS:       []string{"ns1.hooks.example.com", "ns2.hooks.example.com"},
		MgmtHost: "tweaker.hooks.example.com",
		Serial:   1700000000,
	}
}

func workingLookups() ZoneLookups {
	return ZoneLookups{
		Lease: func(label string) (Lease, error) {
			if label == "demo" {
				return demoLease, nil
			}
			return Lease{}, ErrNotFound
		},
		ZoneTXT: func() (Zone, error) {
			return demoZone, nil
		},
	}
}

var model = NewZoneModel(testZoneConfig(), workingLookups())

var failedModel = NewZoneModel(testZoneConfig(), ZoneLookups{
	Lease: func(string) (Lease, error) {
		return Lease{}, ErrStoreUnavailable
	},
	ZoneTXT: func() (Zone, error) {
		return Zone{}, ErrStoreUnavailable
	},
})

var v6Model = NewZoneModel(ZoneConfig{
	Domain:     "hooks.example.com",
	PublicIPv6: net.ParseIP("2001:db8::1"),
	NS:         []string{"ns1.hooks.example.com", "ns2.hooks.example.com"},
	MgmtHost:   "tweaker.hooks.example.com",
	Serial:     1700000000,
}, workingLookups())

func TestZoneModelAnswers(t *testing.T) {
	cases := []struct {
		name, qname string
		qtype       uint16
		rcode       int
		answers     []string // record data, in order; nil means an empty answer section
		soa         bool     // the SOA in the authority section
		lease       string   // the lease label when the query is logged, else ""
		ttl         uint32
	}{
		{"apex A", "hooks.example.com.", dns.TypeA, dns.RcodeSuccess, []string{"203.0.113.10"}, false, "", 30},
		{"apex AAAA unset", "hooks.example.com.", dns.TypeAAAA, dns.RcodeSuccess, nil, false, "", 0},
		{"apex SOA", "hooks.example.com.", dns.TypeSOA, dns.RcodeSuccess, []string{"ns1.hooks.example.com. hostmaster.hooks.example.com. 1700000000 3600 600 86400 30"}, false, "", 30},
		{"apex NS", "hooks.example.com.", dns.TypeNS, dns.RcodeSuccess, []string{"ns1.hooks.example.com.", "ns2.hooks.example.com."}, false, "", 30},
		{"apex TXT", "hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, nil, true, "", 0},
		{"mx host A", "mx.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, []string{"203.0.113.10"}, false, "", 30},
		{"management A", "tweaker.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, []string{"203.0.113.10"}, false, "", 30},
		{"lease A", "demo.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, []string{"203.0.113.10"}, false, "demo", 30},
		{"lease AAAA unset", "demo.hooks.example.com.", dns.TypeAAAA, dns.RcodeSuccess, nil, true, "demo", 0},
		{"lease TXT", "demo.hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, []string{"\"verification=value\"", "\"second=value\""}, false, "demo", 30},
		{"lease MX", "demo.hooks.example.com.", dns.TypeMX, dns.RcodeSuccess, []string{"0 mx.hooks.example.com."}, false, "", 30},
		{"lease SRV", "demo.hooks.example.com.", dns.TypeSRV, dns.RcodeSuccess, nil, true, "", 0},
		{"under lease A", "anything.demo.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, []string{"203.0.113.10"}, false, "demo", 0},
		{"under lease other type", "a.b.demo.hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, nil, true, "demo", 0},
		{"too many labels", "a.b.c.d.e.f.g.h.i.j.k.demo.hooks.example.com.", dns.TypeA, dns.RcodeNameError, nil, true, "", 0},
		{"unknown label", "nope.hooks.example.com.", dns.TypeA, dns.RcodeNameError, nil, true, "", 0},
		{"zone TXT", "_acme-challenge.hooks.example.com.", dns.TypeTXT, dns.RcodeSuccess, []string{"\"token\""}, false, "", 30},
		{"zone label other type", "_acme-challenge.hooks.example.com.", dns.TypeA, dns.RcodeSuccess, nil, true, "", 0},
		{"unknown zone label", "_other.hooks.example.com.", dns.TypeTXT, dns.RcodeNameError, nil, true, "", 0},
		{"outside zone", "www.example.org.", dns.TypeA, dns.RcodeRefused, nil, false, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := model.Answer(tc.qname, tc.qtype)
			if reply.RCode != tc.rcode || reply.Log != (tc.lease != "") || reply.Lease != tc.lease {
				t.Fatalf("reply = rcode %d log %v lease %q", reply.RCode, reply.Log, reply.Lease)
			}
			got := recordData(reply.Answers)
			if len(got) != len(tc.answers) || strings.Join(got, "|") != strings.Join(tc.answers, "|") {
				t.Fatalf("answers = %v, want %v", got, tc.answers)
			}
			if (len(reply.Authority) > 0) != tc.soa {
				t.Fatalf("authority = %v", reply.Authority)
			}
			if len(reply.Answers) > 0 && reply.Answers[0].Header().Ttl != tc.ttl {
				t.Fatalf("ttl = %d, want %d", reply.Answers[0].Header().Ttl, tc.ttl)
			}
		})
	}
}

func TestZoneModelStoreFailed(t *testing.T) {
	reply := failedModel.Answer("demo.hooks.example.com.", dns.TypeA)
	if reply.RCode != dns.RcodeServerFailure || reply.Log {
		t.Fatalf("lease without store = %+v", reply)
	}
	if reply := failedModel.Answer("hooks.example.com.", dns.TypeA); reply.RCode != dns.RcodeSuccess {
		t.Fatalf("apex without store = %+v", reply)
	}
	if reply := failedModel.Answer("_acme-challenge.hooks.example.com.", dns.TypeTXT); reply.RCode != dns.RcodeServerFailure {
		t.Fatalf("zone TXT without store = %+v", reply)
	}
}

func TestZoneModelIPv6(t *testing.T) {
	reply := v6Model.Answer("demo.hooks.example.com.", dns.TypeAAAA)
	if data := recordData(reply.Answers); len(data) != 1 || data[0] != "2001:db8::1" {
		t.Fatalf("AAAA = %v", data)
	}
}
