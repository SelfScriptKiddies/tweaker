package hooks

import (
	"errors"
	"time"
)

const (
	ProtoHTTP = "http"
	ProtoDNS  = "dns"
	ProtoSMTP = "smtp"
)

type Pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type HTTPSummary struct {
	Method    string `json:"method"`
	Target    string `json:"target"`
	Status    int    `json:"status"`
	Route     string `json:"route"`
	Size      int    `json:"size"`
	Truncated bool   `json:"truncated"`
}

type HTTPResponse struct {
	Status    int    `json:"status"`
	Headers   []Pair `json:"headers"`
	Size      int    `json:"size"`
	Body      string `json:"body,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	File      string `json:"file,omitempty"`
}

type HTTPEvent struct {
	HTTPSummary
	Path        string        `json:"path"`
	Query       []Pair        `json:"query"`
	Headers     []Pair        `json:"headers"`
	HTTPVersion string        `json:"http_version"`
	TLS         string        `json:"tls"`
	ContentType string        `json:"content_type"`
	Response    *HTTPResponse `json:"response,omitempty"`
}

type DNSSummary struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Transport string   `json:"transport"`
	RCode     string   `json:"rcode"`
	Answers   []string `json:"answers"`
	Truncated bool     `json:"truncated"`
}

type DNSEvent struct {
	DNSSummary
	CanonicalName string `json:"canonical_name"`
	Class         string `json:"class"`
	EDNSSize      uint16 `json:"edns_size"`
}

type SMTPSummary struct {
	From    string   `json:"from"`
	Rcpt    []string `json:"rcpt"`
	Helo    string   `json:"helo"`
	Size    int      `json:"size"`
	Subject string   `json:"subject"`
	Code    int      `json:"code"`
}

type SMTPEvent struct {
	SMTPSummary
	TLS     bool   `json:"tls"`
	Headers []Pair `json:"headers,omitempty"`
}

type Event struct {
	ID    uint64     `json:"id"`
	Lease string     `json:"lease"`
	Time  time.Time  `json:"time"`
	Proto string     `json:"proto"`
	Peer  string     `json:"peer"`
	HTTP  *HTTPEvent `json:"http,omitempty"`
	DNS   *DNSEvent  `json:"dns,omitempty"`
	SMTP  *SMTPEvent `json:"smtp,omitempty"`
}

type EventSummary struct {
	ID      uint64      `json:"id"`
	Lease   string      `json:"lease"`
	Time    time.Time   `json:"time"`
	Proto   string      `json:"proto"`
	Peer    string      `json:"peer"`
	Summary interface{} `json:"summary"`
}

func (e Event) Summary() EventSummary {
	base := EventSummary{ID: e.ID, Lease: e.Lease, Time: e.Time, Proto: e.Proto, Peer: e.Peer}
	switch e.Proto {
	case ProtoHTTP:
		if e.HTTP != nil {
			base.Summary = e.HTTP.HTTPSummary
		}
	case ProtoDNS:
		if e.DNS != nil {
			base.Summary = e.DNS.DNSSummary
		}
	case ProtoSMTP:
		if e.SMTP != nil {
			base.Summary = e.SMTP.SMTPSummary
		}
	}
	return base
}

var (
	ErrLeaseTaken    = errors.New("lease is taken")
	ErrNotFound      = errors.New("not found")
	ErrStaleRevision = errors.New("stale revision")
)
