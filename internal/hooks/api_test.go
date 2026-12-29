package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func newTestAPI(t *testing.T) (*Service, *http.ServeMux) {
	t.Helper()
	svc := testService(t)
	mux := http.NewServeMux()
	svc.Register(mux)
	return svc, mux
}

func call(t *testing.T, mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
}

func TestAPIStatusDisabled(t *testing.T) {
	mux := http.NewServeMux()
	RegisterDisabled(mux)

	w := call(t, mux, http.MethodGet, "/api/hooks/status", "")
	var got map[string]any
	decode(t, w, &got)
	if w.Code != 200 || got["enabled"] != false {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	if w := call(t, mux, http.MethodGet, "/api/hooks/leases", ""); w.Code != 404 {
		t.Fatalf("leases while disabled = %d, want 404", w.Code)
	}
}

func TestAPIStatus(t *testing.T) {
	svc, mux := newTestAPI(t)
	svc.SetProto("dns", ProtoState{Enabled: true, Addr: ":53", Status: "failed", Error: "boom"})

	w := call(t, mux, http.MethodGet, "/api/hooks/status", "")
	var st Status
	decode(t, w, &st)
	if w.Code != 200 || !st.Enabled || st.Domain != "hooks.example.com" || !st.TLS || st.Store.Status != "ok" || st.RetentionHours != 168 {
		t.Fatalf("status = %d %+v", w.Code, st)
	}
	if st.Protocols["dns"].Status != "failed" || st.Protocols["dns"].Error != "boom" || len(st.Protocols) != 4 {
		t.Fatalf("protocols = %+v", st.Protocols)
	}
	if st.Usage.Events != 0 || st.Usage.Dropped != 0 {
		t.Fatalf("usage = %+v", st.Usage)
	}
	if st.Limits.SMTPSessions != 64 {
		t.Fatalf("limits = %+v, want smtp_sessions 64", st.Limits)
	}
	var raw struct {
		Usage  map[string]any `json:"usage"`
		Limits map[string]any `json:"limits"`
	}
	decode(t, w, &raw)
	if v, ok := raw.Usage["dropped"]; !ok || v != float64(0) {
		t.Fatalf("usage dropped = %v, present = %v, want 0", v, ok)
	}
	if v, ok := raw.Limits["smtp_sessions"]; !ok || v != float64(64) {
		t.Fatalf("limits smtp_sessions = %v, present = %v, want 64", v, ok)
	}
}

func TestAPILeaseCreate(t *testing.T) {
	_, mux := newTestAPI(t)

	w := call(t, mux, http.MethodPost, "/api/hooks/leases", `{}`)
	var random LeaseView
	decode(t, w, &random)
	if w.Code != 201 || len(random.Label) != 8 || random.Revision != 1 {
		t.Fatalf("random = %d %+v", w.Code, random)
	}
	if random.Addresses.URL != "https://"+random.Label+".hooks.example.com" || random.Addresses.Mail != "inbox@"+random.Label+".hooks.example.com" {
		t.Fatalf("addresses = %+v", random.Addresses)
	}

	w = call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "Demo"}`)
	var demo LeaseView
	decode(t, w, &demo)
	if w.Code != 201 || demo.Label != "demo" {
		t.Fatalf("demo = %d %+v", w.Code, demo)
	}

	if w := call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`); w.Code != http.StatusConflict {
		t.Fatalf("duplicate = %d, want 409", w.Code)
	}

	w = call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "bad label"}`)
	var ve struct {
		Error  string       `json:"error"`
		Fields []FieldError `json:"fields"`
	}
	decode(t, w, &ve)
	if w.Code != http.StatusUnprocessableEntity || len(ve.Fields) != 1 || ve.Fields[0].Field != "label" {
		t.Fatalf("invalid = %d %s", w.Code, w.Body.String())
	}
}

func TestAPILeasePut(t *testing.T) {
	_, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)

	stale := call(t, mux, http.MethodPut, "/api/hooks/leases/demo", `{"revision": 7, "default": {"status": 200}}`)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale = %d, want 409", stale.Code)
	}

	bad := call(t, mux, http.MethodPut, "/api/hooks/leases/demo",
		`{"revision": 1, "cors": true, "default": {"status": 200, "headers": [{"name": "Content-Type", "value": "application/json"}], "body": "{"}}`)
	var ve struct {
		Fields []FieldError `json:"fields"`
	}
	decode(t, bad, &ve)
	if bad.Code != http.StatusUnprocessableEntity || len(ve.Fields) != 1 || ve.Fields[0].Field != "default.body" {
		t.Fatalf("invalid put = %d %s", bad.Code, bad.Body.String())
	}

	ok := call(t, mux, http.MethodPut, "/api/hooks/leases/demo",
		`{"revision": 1, "cors": true, "default": {"status": 200, "body": "hi"}, "routes": [{"path": "/a", "response": {"status": 201}}], "txt": ["k=v"]}`)
	var saved LeaseView
	decode(t, ok, &saved)
	if ok.Code != 200 || saved.Revision != 2 || !saved.CORS || saved.Default.Body != "hi" || len(saved.Routes) != 1 || saved.Routes[0].Response.Status != 201 || len(saved.TXT) != 1 {
		t.Fatalf("saved = %d %+v", ok.Code, saved)
	}

	got := call(t, mux, http.MethodGet, "/api/hooks/leases/demo", "")
	var view LeaseView
	decode(t, got, &view)
	if got.Code != 200 || view.Revision != 2 {
		t.Fatalf("get = %d %+v", got.Code, view)
	}
	if w := call(t, mux, http.MethodPut, "/api/hooks/leases/ghost", `{"revision": 1}`); w.Code != 404 {
		t.Fatalf("put on a missing lease = %d, want 404", w.Code)
	}
}

func TestAPILeaseDelete(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	svc.Record(context.Background(), httpEvent("demo"), nil)

	if w := call(t, mux, http.MethodDelete, "/api/hooks/leases/demo", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", w.Code)
	}
	if n, _, _ := svc.Store().Usage(); n != 0 {
		t.Fatalf("events left after lease delete = %d", n)
	}
	if w := call(t, mux, http.MethodGet, "/api/hooks/leases/demo", ""); w.Code != 404 {
		t.Fatalf("get after delete = %d, want 404", w.Code)
	}
	if w := call(t, mux, http.MethodDelete, "/api/hooks/leases/demo", ""); w.Code != 404 {
		t.Fatalf("second delete = %d, want 404", w.Code)
	}
}

func TestAPIZone(t *testing.T) {
	_, mux := newTestAPI(t)

	ok := call(t, mux, http.MethodPut, "/api/hooks/zone", `{"revision": 0, "txt": [{"name": "_acme-challenge", "values": ["abc"]}]}`)
	var z Zone
	decode(t, ok, &z)
	if ok.Code != 200 || z.Revision != 1 || len(z.TXT) != 1 {
		t.Fatalf("put zone = %d %+v", ok.Code, z)
	}
	if w := call(t, mux, http.MethodPut, "/api/hooks/zone", `{"revision": 0}`); w.Code != http.StatusConflict {
		t.Fatalf("stale zone = %d, want 409", w.Code)
	}
	if w := call(t, mux, http.MethodPut, "/api/hooks/zone", `{"revision": 1, "txt": [{"name": "acme"}]}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid zone = %d, want 422", w.Code)
	}
	w := call(t, mux, http.MethodGet, "/api/hooks/zone", "")
	decode(t, w, &z)
	if w.Code != 200 || z.Revision != 1 {
		t.Fatalf("get zone = %d %+v", w.Code, z)
	}
}

func TestAPIEvents(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	svc.Record(context.Background(), httpEvent("demo"), []byte("plain text"))
	svc.Record(context.Background(), httpEvent("other"), []byte{0, 1, 2})
	svc.Record(context.Background(), httpEvent("demo"), []byte(strings.Repeat("x", 64<<10+1)))

	w := call(t, mux, http.MethodGet, "/api/hooks/events?limit=2", "")
	var page struct {
		Events  []EventSummary `json:"events"`
		HasMore bool           `json:"has_more"`
	}
	decode(t, w, &page)
	if w.Code != 200 || len(page.Events) != 2 || !page.HasMore || page.Events[0].ID != 3 || page.Events[1].ID != 2 {
		t.Fatalf("page = %d %+v", w.Code, page)
	}
	if s := page.Events[0].Summary.(map[string]any); s["method"] != "GET" {
		t.Fatalf("summary = %+v", s)
	}

	w = call(t, mux, http.MethodGet, "/api/hooks/events?after=1&limit=500", "")
	decode(t, w, &page)
	if len(page.Events) != 2 || page.Events[0].ID != 2 || page.Events[1].ID != 3 || page.HasMore {
		t.Fatalf("after page = %+v", page)
	}

	w = call(t, mux, http.MethodGet, "/api/hooks/events?lease=demo", "")
	decode(t, w, &page)
	if len(page.Events) != 2 || page.Events[0].ID != 3 {
		t.Fatalf("lease page = %+v", page.Events)
	}

	for _, q := range []string{"limit=0", "limit=501", "limit=abc", "after=-1", "proto=ftp"} {
		if w := call(t, mux, http.MethodGet, "/api/hooks/events?"+q, ""); w.Code != 400 {
			t.Errorf("%s: %d, want 400", q, w.Code)
		}
	}

	var d EventDetail
	w = call(t, mux, http.MethodGet, "/api/hooks/events/1", "")
	decode(t, w, &d)
	if w.Code != 200 || d.Body == nil || d.Body.Encoding != "utf8" || d.Body.Data != "plain text" || d.HTTP.Method != "GET" {
		t.Fatalf("detail 1 = %d %+v", w.Code, d)
	}
	w = call(t, mux, http.MethodGet, "/api/hooks/events/2", "")
	decode(t, w, &d)
	if d.Body.Encoding != "base64" || d.Body.Data != "AAEC" {
		t.Fatalf("detail 2 = %+v", d.Body)
	}
	w = call(t, mux, http.MethodGet, "/api/hooks/events/3", "")
	decode(t, w, &d)
	if !d.Body.Omitted || d.Body.Data != "" {
		t.Fatalf("detail 3 = %+v", d.Body)
	}
	if w := call(t, mux, http.MethodGet, "/api/hooks/events/99", ""); w.Code != 404 {
		t.Fatalf("missing event = %d, want 404", w.Code)
	}

	raw := call(t, mux, http.MethodGet, "/api/hooks/events/1/raw", "")
	if raw.Code != 200 || raw.Body.String() != "plain text" || raw.Header().Get("Content-Type") != "application/octet-stream" ||
		raw.Header().Get("Content-Disposition") != `attachment; filename="event-1.body"` || raw.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("raw = %d %v %q", raw.Code, raw.Header(), raw.Body.String())
	}

	if w := call(t, mux, http.MethodDelete, "/api/hooks/events/2", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete event = %d, want 204", w.Code)
	}
	if w := call(t, mux, http.MethodDelete, "/api/hooks/events/2", ""); w.Code != 404 {
		t.Fatalf("second delete event = %d, want 404", w.Code)
	}
	if w := call(t, mux, http.MethodDelete, "/api/hooks/events", ""); w.Code != 400 {
		t.Fatalf("clear without lease = %d, want 400", w.Code)
	}
	w = call(t, mux, http.MethodDelete, "/api/hooks/events?lease=demo", "")
	var cleared struct {
		Deleted int `json:"deleted"`
	}
	decode(t, w, &cleared)
	if w.Code != 200 || cleared.Deleted != 2 {
		t.Fatalf("clear = %d %+v", w.Code, cleared)
	}
}

func TestAPIStoreFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	os.WriteFile(blocker, []byte("x"), 0o600)
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	defer svc.Shutdown(context.Background())
	mux := http.NewServeMux()
	svc.Register(mux)

	w := call(t, mux, http.MethodGet, "/api/hooks/status", "")
	var st Status
	decode(t, w, &st)
	if w.Code != 200 || st.Store.Status != "failed" || st.Store.Error == "" {
		t.Fatalf("status = %d %+v", w.Code, st.Store)
	}
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/hooks/leases", ""},
		{http.MethodGet, "/api/hooks/zone", ""},
		{http.MethodGet, "/api/hooks/events", ""},
		{http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`},
		{http.MethodPut, "/api/hooks/zone", `{"revision": 0}`},
		{http.MethodGet, "/api/hooks/events/1", ""},
		{http.MethodDelete, "/api/hooks/events/1", ""},
		{http.MethodDelete, "/api/hooks/events?lease=demo", ""},
	} {
		if w := call(t, mux, rt.method, rt.path, rt.body); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", rt.method, rt.path, w.Code)
		}
	}
}

func callWith(t *testing.T, mux http.Handler, method, path, ctype, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", ctype)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestAPILeaseList(t *testing.T) {
	svc, mux := newTestAPI(t)
	leases, _ := svc.Store().ListLeases()
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "alpha"}`)

	w := call(t, mux, http.MethodGet, "/api/hooks/leases", "")
	var got struct {
		Leases []Lease `json:"leases"`
	}
	decode(t, w, &got)
	labels := make([]string, len(got.Leases))
	for i, l := range got.Leases {
		labels[i] = l.Label
	}
	want := []string{leases[0].Label, "alpha", "demo"}
	sort.Strings(want)
	if w.Code != 200 || !reflect.DeepEqual(labels, want) {
		t.Fatalf("leases = %d %v, want %v", w.Code, labels, want)
	}
}

func TestAPIEventsPaging(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	for i := 0; i < 5; i++ {
		if _, err := svc.Record(context.Background(), httpEvent("demo"), nil); err != nil {
			t.Fatal(err)
		}
	}

	var page struct {
		Events  []EventSummary `json:"events"`
		HasMore bool           `json:"has_more"`
	}
	idsOf := func() []uint64 {
		out := make([]uint64, len(page.Events))
		for i, e := range page.Events {
			out[i] = e.ID
		}
		return out
	}
	cases := []struct {
		query string
		want  []uint64
		more  bool
	}{
		{"limit=5", []uint64{5, 4, 3, 2, 1}, false},
		{"limit=4", []uint64{5, 4, 3, 2}, true},
		{"before=4", []uint64{3, 2, 1}, false},
		{"before=4&limit=2", []uint64{3, 2}, true},
		{"after=2&limit=2", []uint64{3, 4}, true},
		{"before=1", []uint64{}, false},
	}
	for _, tc := range cases {
		decode(t, call(t, mux, http.MethodGet, "/api/hooks/events?"+tc.query, ""), &page)
		if !reflect.DeepEqual(idsOf(), tc.want) || page.HasMore != tc.more {
			t.Errorf("%s: ids = %v more = %v, want %v more = %v", tc.query, idsOf(), page.HasMore, tc.want, tc.more)
		}
	}
}

func TestAPIRawKindsAndBadID(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	message := "Subject: hi\r\n\r\nbody\r\n"
	mail, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, []byte(message))
	if err != nil {
		t.Fatal(err)
	}
	query, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if w := call(t, mux, http.MethodGet, "/api/hooks/events/abc", ""); w.Code != 400 {
		t.Fatalf("non-numeric id = %d, want 400", w.Code)
	}

	raw := call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d/raw", mail.ID), "")
	if raw.Code != 200 || raw.Body.String() != message || raw.Header().Get("Content-Type") != "message/rfc822" ||
		raw.Header().Get("Content-Disposition") != fmt.Sprintf(`attachment; filename="event-%d.eml"`, mail.ID) ||
		raw.Header().Get("Cache-Control") != "no-store" || raw.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("smtp raw = %d %v %q", raw.Code, raw.Header(), raw.Body.String())
	}
	if w := call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d/raw", query.ID), ""); w.Code != 404 {
		t.Fatalf("dns raw = %d, want 404", w.Code)
	}

	var d EventDetail
	decode(t, call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", query.ID), ""), &d)
	if d.Body != nil {
		t.Fatalf("dns detail carries a body: %+v", d.Body)
	}
}

func TestEventDetailParsesSMTP(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	message := "Subject: hello\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi there\r\n--b--\r\n"
	mail, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, []byte(message))
	if err != nil {
		t.Fatal(err)
	}
	broken, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, []byte("not a message"))
	if err != nil {
		t.Fatal(err)
	}
	httpEv, err := svc.Record(context.Background(), httpEvent("demo"), []byte("plain text"))
	if err != nil {
		t.Fatal(err)
	}

	w := call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", mail.ID), "")
	var got struct {
		Body       *BodyInfo      `json:"body"`
		Parsed     *ParsedMessage `json:"parsed"`
		ParseError string         `json:"parse_error"`
	}
	decode(t, w, &got)
	if w.Code != 200 || got.Parsed == nil || got.Parsed.Subject != "hello" || got.Parsed.Text != "hi there" ||
		len(got.Parsed.Parts) != 1 || got.ParseError != "" {
		t.Fatalf("parsed detail = %d %+v", w.Code, got)
	}
	if got.Body == nil || got.Body.Encoding != "utf8" || got.Body.Data != message {
		t.Fatalf("parsed detail body = %+v", got.Body)
	}

	var raw map[string]any
	decode(t, call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", broken.ID), ""), &raw)
	if raw["parse_error"] == nil || raw["parse_error"] == "" || raw["parsed"] != nil {
		t.Fatalf("broken detail = %+v", raw)
	}

	raw = nil
	decode(t, call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", httpEv.ID), ""), &raw)
	if _, ok := raw["parsed"]; ok {
		t.Fatalf("http detail carries parsed: %+v", raw)
	}
	if _, ok := raw["parse_error"]; ok {
		t.Fatalf("http detail carries parse_error: %+v", raw)
	}

	deepBody := append([]byte("Subject: deep\r\n"), nestedMultipartMessage(11)...)
	deep, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, deepBody)
	if err != nil {
		t.Fatal(err)
	}
	var deepGot struct {
		Parsed     *ParsedMessage `json:"parsed"`
		ParseError string         `json:"parse_error"`
	}
	decode(t, call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", deep.ID), ""), &deepGot)
	if deepGot.Parsed == nil || deepGot.Parsed.Subject != "deep" || !strings.Contains(deepGot.ParseError, "depth limit") {
		t.Fatalf("deep detail = %+v", deepGot)
	}
}

func TestSMTPEventDetailCapped(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	addr := startSMTPServer(t, svc, nil)
	var b strings.Builder
	b.WriteString(foldedHeader("Date", 'd', 1<<20))
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&b, "To: user%d@example.com\r\n", i)
	}
	b.WriteString(foldedHeader("Subject", 's', 1<<20))
	b.WriteString("\r\nbody\r\n")
	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "sender@example.org",
		[]string{"qa@demo.hooks.example.com"}, []byte(b.String()))
	if len(rcptErrors) != 0 || dataErr != nil {
		t.Fatalf("send = %v, %v", rcptErrors, dataErr)
	}
	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	stored, _, err := svc.Store().GetEvent(events[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) >= 64<<10 {
		t.Fatalf("stored event = %d bytes, want under 64 KiB", len(encoded))
	}

	w := call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", events[0].ID), "")
	if w.Code != 200 {
		t.Fatalf("detail = %d %s", w.Code, w.Body.String())
	}
	if len(w.Body.Bytes()) >= 64<<10 {
		t.Fatalf("detail answer = %d bytes, want under 64 KiB", len(w.Body.Bytes()))
	}
	var detail EventDetail
	decode(t, w, &detail)
	if detail.SMTP == nil || len(detail.SMTP.Subject) >= 320 {
		t.Fatalf("summary = %+v", detail.SMTP)
	}
	if detail.Parsed == nil || detail.ParseError != "" {
		t.Fatalf("parsed = %+v, parse_error = %q", detail.Parsed, detail.ParseError)
	}
	if len(detail.Parsed.Date) >= 1100 {
		t.Fatalf("date = %d bytes", len(detail.Parsed.Date))
	}
	if len(detail.Parsed.To) != 50 {
		t.Fatalf("to entries = %d, want 50", len(detail.Parsed.To))
	}
	if len(detail.Parsed.Subject) >= 320 {
		t.Fatalf("parsed subject = %d bytes", len(detail.Parsed.Subject))
	}

	malformed := []byte("Subject: broken\r\n" + strings.Repeat("x", 1<<20) + "\r\n\r\nbody\r\n")
	broken, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, malformed)
	if err != nil {
		t.Fatal(err)
	}
	w = call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", broken.ID), "")
	var got struct {
		Parsed     *ParsedMessage `json:"parsed"`
		ParseError string         `json:"parse_error"`
	}
	decode(t, w, &got)
	if got.ParseError == "" || len(got.ParseError) >= 320 || !strings.HasSuffix(got.ParseError, truncatedMarker) {
		t.Fatalf("parse_error len = %d, value = %q", len(got.ParseError), got.ParseError)
	}
}

func TestSMTPEventDetailCapsParsedFields(t *testing.T) {
	svc, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)
	raw := []byte("From: " + strings.Repeat("f", 1<<20) +
		"\r\nTo: " + strings.Repeat("t", 1<<20) +
		"\r\nSubject: caps\r\nContent-Type: text/plain; name=\"" + strings.Repeat("n", 1<<20) +
		"\"\r\n\r\nbody\r\n")
	event, err := svc.Record(context.Background(), Event{Lease: "demo", Proto: ProtoSMTP, SMTP: &SMTPEvent{}}, raw)
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, mux, http.MethodGet, fmt.Sprintf("/api/hooks/events/%d", event.ID), "")
	if w.Code != 200 {
		t.Fatalf("detail = %d %s", w.Code, w.Body.String())
	}
	if len(w.Body.Bytes()) >= 256<<10 {
		t.Fatalf("detail answer = %d bytes, want under 256 KiB", len(w.Body.Bytes()))
	}
	var detail EventDetail
	decode(t, w, &detail)
	if detail.Parsed == nil {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Parsed.From) >= 1040 || !strings.HasSuffix(detail.Parsed.From, truncatedMarker) {
		t.Fatalf("from len = %d", len(detail.Parsed.From))
	}
	if len(detail.Parsed.To) != 1 || len(detail.Parsed.To[0]) >= 530 || !strings.HasSuffix(detail.Parsed.To[0], truncatedMarker) {
		t.Fatalf("to = %+v", detail.Parsed.To)
	}
	if len(detail.Parsed.Parts) != 1 || len(detail.Parsed.Parts[0].Filename) >= 1040 ||
		!strings.HasSuffix(detail.Parsed.Parts[0].Filename, truncatedMarker) {
		t.Fatalf("parts = %+v", detail.Parsed.Parts)
	}
}

func TestAPIGuards(t *testing.T) {
	_, mux := newTestAPI(t)
	call(t, mux, http.MethodPost, "/api/hooks/leases", `{"label": "demo"}`)

	cases := []struct {
		name, method, path, ctype, body string
		status                          int
		want                            string
	}{
		{"text plain body", http.MethodPost, "/api/hooks/leases", "text/plain", `{"label":"csrf"}`, 400, "application/json"},
		{"no content type", http.MethodPost, "/api/hooks/leases", "", `{"label":"csrf"}`, 400, "application/json"},
		{"malformed json", http.MethodPost, "/api/hooks/leases", "application/json", `{`, 400, "invalid JSON"},
		{"trailing data", http.MethodPost, "/api/hooks/leases", "application/json", `{"label":"a"} {}`, 400, "invalid JSON"},
		{"unknown field", http.MethodPost, "/api/hooks/leases", "application/json", `{"label":"a","bogus":true}`, 400, "invalid JSON"},
		{"oversized body", http.MethodPost, "/api/hooks/leases", "application/json", `{"label":"` + strings.Repeat("a", 1<<20+10) + `"}`, 400, "invalid JSON"},
		{"taken label", http.MethodPost, "/api/hooks/leases", "application/json", `{"label":"demo"}`, 409, "lease is taken"},
		{"stale lease", http.MethodPut, "/api/hooks/leases/demo", "application/json", `{"revision": 9}`, 409, "stale revision"},
		{"malformed query", http.MethodGet, "/api/hooks/events?lease=%zz", "", "", 400, "invalid query"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := callWith(t, mux, tc.method, tc.path, tc.ctype, tc.body)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("%s %s = %d %q, want %d with %q", tc.method, tc.path, w.Code, w.Body.String(), tc.status, tc.want)
			}
		})
	}
	if w := callWith(t, mux, http.MethodGet, "/api/hooks/leases", "", ""); w.Code != 200 {
		t.Fatalf("a GET without a body = %d, want 200", w.Code)
	}
}
