package hooks

import (
	"regexp"
	"strings"
	"testing"
)

func validLease() Lease {
	return Lease{Label: "demo", Default: Response{Status: 200}, TXT: []string{"a=b"}}
}

func errorFields(err error) []string {
	var out []string
	for _, fe := range err.(ValidationErrors) {
		out = append(out, fe.Field)
	}
	return out
}

func TestValidateLabel(t *testing.T) {
	long := strings.Repeat("a", 63)
	cases := []struct {
		label string
		ok    bool
	}{
		{"demo", true}, {"a1-b", true}, {"DEMO", true}, {"0", true}, {long, true},
		{"", false}, {"-abc", false}, {"abc-", false}, {"under_score", false}, {"with.dot", false},
		{"_acme", false}, {"mx", false}, {"www", false}, {"ns 1", false}, {"a sp", false}, {long + "a", false},
	}
	for _, tc := range cases {
		err := ValidateLabel(tc.label)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateLabel(%q) = %v, ok = %v", tc.label, err, tc.ok)
		}
	}
	if err := ValidateLabel("tweaker", "tweaker"); err == nil {
		t.Error("reserved label accepted")
	}
	if err := ValidateLabel("ns1", "tweaker"); err != nil {
		t.Errorf("ValidateLabel(ns1) = %v, want nil: ns1 is reserved by the service, not here", err)
	}
}

func TestRandomLabel(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}$`)
	a, err := RandomLabel()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := RandomLabel()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Fatalf("RandomLabel = %q, %q", a, b)
	}
}

func TestLeaseValidate(t *testing.T) {
	if err := validLease().Validate(); err != nil {
		t.Fatalf("valid lease: %v", err)
	}

	huge := strings.Repeat("a", 256<<10+1)
	cases := []struct {
		name  string
		mut   func(*Lease)
		field string
	}{
		{"status low", func(l *Lease) { l.Default.Status = 199 }, "default.status"},
		{"status high", func(l *Lease) { l.Default.Status = 600 }, "default.status"},
		{"delay negative", func(l *Lease) { l.Default.DelayMS = -1 }, "default.delay_ms"},
		{"delay high", func(l *Lease) { l.Default.DelayMS = 10001 }, "default.delay_ms"},
		{"header name not token", func(l *Lease) { l.Default.Headers = []Header{{"X Y", "1"}} }, "default.headers[0].name"},
		{"header value newline", func(l *Lease) { l.Default.Headers = []Header{{"X-Ok", "a\nb"}} }, "default.headers[0].value"},
		{"hop by hop", func(l *Lease) { l.Default.Headers = []Header{{"transfer-encoding", "chunked"}} }, "default.headers[0].name"},
		{"content length", func(l *Lease) { l.Default.Headers = []Header{{"Content-Length", "3"}} }, "default.headers[0].name"},
		{"duplicate header", func(l *Lease) { l.Default.Headers = []Header{{"X-A", "1"}, {"x-a", "2"}} }, "default.headers[1].name"},
		{"body too large", func(l *Lease) { l.Default.Body = huge }, "default.body"},
		{"bad json", func(l *Lease) {
			l.Default.Headers = []Header{{"Content-Type", "application/json; charset=utf-8"}}
			l.Default.Body = "{"
		}, "default.body"},
		{"route status", func(l *Lease) { l.Routes = []Route{{Path: "/", Response: Response{Status: 42}}} }, "routes[0].response.status"},
		{"route path no slash", func(l *Lease) { l.Routes = []Route{{Path: "api"}} }, "routes[0].path"},
		{"route path query", func(l *Lease) { l.Routes = []Route{{Path: "/a?b"}} }, "routes[0].path"},
		{"route path space", func(l *Lease) { l.Routes = []Route{{Path: "/a b"}} }, "routes[0].path"},
		{"route path duplicate", func(l *Lease) { l.Routes = []Route{{Path: "/a"}, {Path: "/a"}} }, "routes[1].path"},
		{"too many txt", func(l *Lease) { l.TXT = make([]string, 11) }, "txt[10]"},
		{"txt quote", func(l *Lease) { l.TXT = []string{`a"b`} }, "txt[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := validLease()
			tc.mut(&l)
			err := l.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			for _, f := range errorFields(err) {
				if f == tc.field {
					return
				}
			}
			t.Fatalf("fields = %v, want %q among them", errorFields(err), tc.field)
		})
	}

	emptyJSON := validLease()
	emptyJSON.Default.Headers = []Header{{"Content-Type", "application/vnd.api+json"}}
	if err := emptyJSON.Validate(); err != nil {
		t.Errorf("empty JSON body rejected: %v", err)
	}
	tooMany := validLease()
	for i := 0; i < 101; i++ {
		tooMany.Routes = append(tooMany.Routes, Route{Path: "/" + strings.Repeat("a", i+1)})
	}
	if err := tooMany.Validate(); err == nil {
		t.Error("101 routes accepted")
	}
}

func TestZoneValidate(t *testing.T) {
	z := Zone{TXT: []ZoneTXT{{Name: "_acme-challenge", Values: []string{"one", "two"}}}}
	if err := z.Validate(); err != nil {
		t.Fatalf("valid zone: %v", err)
	}

	cases := []struct {
		name  string
		txt   []ZoneTXT
		field string
	}{
		{"no underscore", []ZoneTXT{{Name: "acme"}}, "txt[0].name"},
		{"too many values", []ZoneTXT{{Name: "_a", Values: make([]string, 6)}}, "txt[0].values[5]"},
		{"value too long", []ZoneTXT{{Name: "_a", Values: []string{strings.Repeat("a", 201)}}}, "txt[0].values[0]"},
		{"value backslash", []ZoneTXT{{Name: "_a", Values: []string{`a\b`}}}, "txt[0].values[0]"},
		{"duplicate name", []ZoneTXT{{Name: "_a"}, {Name: "_a"}}, "txt[1].name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Zone{TXT: tc.txt}).Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			for _, f := range errorFields(err) {
				if f == tc.field {
					return
				}
			}
			t.Fatalf("fields = %v, want %q among them", errorFields(err), tc.field)
		})
	}
}
