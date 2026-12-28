package hooks

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

func captureLease(t *testing.T, svc *Service, l Lease) Lease {
	t.Helper()
	saved, err := svc.SaveLease(l)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func captureRequest(method, target string, body io.Reader, l Lease) *http.Request {
	r := httptest.NewRequest(method, "http://demo.hooks.example.com"+target, body)
	return r.WithContext(contextWithLease(r.Context(), l))
}

func TestCaptureResponds(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Routes = []Route{
		{Path: "/api/orders", Response: Response{Status: 201, Headers: []Header{{Name: "Content-Type", Value: "application/json"}}, Body: `{"id":42}`}},
		{Path: "/a%20b", Response: Response{Status: 200, Body: "escaped"}},
	}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512)

	cases := []struct {
		name, method, target string
		status               int
		body, ctype, route   string
	}{
		{"default", "GET", "/anything?x=1", 200, "", "text/plain; charset=utf-8", "default"},
		{"route ignores query", "POST", "/api/orders?x=1", 201, `{"id":42}`, "application/json", "/api/orders"},
		{"trailing slash is exact", "GET", "/api/orders/", 200, "", "text/plain; charset=utf-8", "default"},
		{"escaped path matches", "GET", "/a%20b", 200, "escaped", "text/plain; charset=utf-8", "/a%20b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c.ServeHTTP(w, captureRequest(tc.method, tc.target, nil, l))
			if w.Code != tc.status || w.Body.String() != tc.body || w.Header().Get("Content-Type") != tc.ctype {
				t.Fatalf("response = %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
			}
		})
	}

	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 4 {
		t.Fatalf("events = %d, want 4", len(events))
	}
	first := events[3].HTTP
	if first.Method != "GET" || first.Target != "/anything?x=1" || first.Path != "/anything" || first.Route != "default" || first.Status != 200 {
		t.Fatalf("first event = %+v", first)
	}
	if !reflect.DeepEqual(first.Query, []Pair{{Name: "x", Value: "1"}}) {
		t.Fatalf("query = %+v", first.Query)
	}
	if events[2].HTTP.Route != "/api/orders" || events[2].HTTP.Status != 201 {
		t.Fatalf("route event = %+v", events[2].HTTP)
	}
}

func TestCaptureRecordsHeadersAndBody(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	c := NewCapture(svc, 1<<20, 512)

	r := captureRequest("PUT", "/put", strings.NewReader("payload"), l)
	r.Header.Set("X-B", "2")
	r.Header.Add("X-A", "1")
	r.Header.Add("X-A", "3")
	r.Header.Set("Content-Type", "text/plain")
	r.RemoteAddr = "203.0.113.7:4444"
	r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)

	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	e := events[0]
	wantHeaders := []Pair{{Name: "Content-Type", Value: "text/plain"}, {Name: "X-A", Value: "1"}, {Name: "X-A", Value: "3"}, {Name: "X-B", Value: "2"}}
	if !reflect.DeepEqual(e.HTTP.Headers, wantHeaders) || e.HTTP.Size != 7 || e.HTTP.HTTPVersion != "HTTP/1.1" || e.HTTP.TLS != "TLS 1.3" || e.Peer != "203.0.113.7:4444" {
		t.Fatalf("event = %+v", e)
	}
	_, body, _ := svc.Store().GetEvent(e.ID)
	if string(body) != "payload" {
		t.Fatalf("body = %q", body)
	}
}

func TestCaptureWithoutLease(t *testing.T) {
	c := NewCapture(testService(t), 1<<20, 512)
	w := httptest.NewRecorder()
	c.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != 404 {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

func TestCaptureHeadAndBodyless(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Default = Response{Status: 200, Body: "hello"}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512)

	w := httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodHead, "/", nil, l))
	if w.Code != 200 || w.Body.String() != "" || w.Header().Get("Content-Type") == "" {
		t.Fatalf("HEAD = %d %q", w.Code, w.Body.String())
	}

	l.Default = Response{Status: 204, Body: "hello"}
	l = captureLease(t, svc, l)
	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, l))
	if w.Code != 204 || w.Body.String() != "" {
		t.Fatalf("204 = %d %q", w.Code, w.Body.String())
	}
}

func TestCaptureCORS(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.CORS = true
	l.Default = Response{Status: 200, Body: "ok"}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512)

	r := captureRequest(http.MethodOptions, "/", nil, l)
	r.Header.Set("Origin", "https://frontend.example.com")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "Content-Type")
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	want := map[string]string{
		"Access-Control-Allow-Origin":  "*",
		"Access-Control-Allow-Methods": "POST",
		"Access-Control-Allow-Headers": "Content-Type",
		"Access-Control-Max-Age":       "600",
		"Vary":                         "Origin",
	}
	if w.Code != 204 || w.Body.String() != "" {
		t.Fatalf("preflight = %d %q", w.Code, w.Body.String())
	}
	for k, v := range want {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 1 || events[0].HTTP.Status != 204 {
		t.Fatalf("preflight events = %+v, want one event with status 204", events)
	}

	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, l))
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Vary") != "Origin" {
		t.Fatalf("actual = %d %v", w.Code, w.Header())
	}

	l.Default.Headers = []Header{
		{Name: "Access-Control-Allow-Origin", Value: "https://one.example.com"},
		{Name: "Vary", Value: "Accept-Encoding"},
	}
	l = captureLease(t, svc, l)
	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, l))
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://one.example.com" {
		t.Fatalf("configured origin overridden: %q", got)
	}
	if got := w.Header().Values("Vary"); len(got) != 2 || got[0] != "Accept-Encoding" || got[1] != "Origin" {
		t.Fatalf("Vary = %v, want the configured value kept and Origin added", got)
	}

	small := NewCapture(svc, 4, 512)
	w = httptest.NewRecorder()
	small.ServeHTTP(w, captureRequest(http.MethodPost, "/", strings.NewReader("abcdef"), l))
	if w.Code != http.StatusRequestEntityTooLarge || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("413 under cors = %d %v", w.Code, w.Header())
	}

	l.CORS = false
	l.Default.Headers = nil
	l = captureLease(t, svc, l)
	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodOptions, "/", nil, l))
	if w.Code != 200 || w.Body.String() != "ok" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("OPTIONS without cors = %d %q", w.Code, w.Body.String())
	}
}

func TestCaptureBodyLimit(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	c := NewCapture(svc, 16, 512)

	w := httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", 16)), l))
	if w.Code != 200 {
		t.Fatalf("a body of exactly the limit: %d, want 200", w.Code)
	}
	e := mustList(t, svc.Store(), EventQuery{Lease: "demo"})[0]
	if e.HTTP.Truncated || e.HTTP.Size != 16 {
		t.Fatalf("exact body event = %+v", e.HTTP)
	}

	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", 40)), l))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d, want 413", w.Code)
	}
	e = mustList(t, svc.Store(), EventQuery{Lease: "demo"})[0]
	if !e.HTTP.Truncated || e.HTTP.Size != 16 || e.HTTP.Status != 413 {
		t.Fatalf("truncated event = %+v", e.HTTP)
	}
}

func TestCaptureConcurrencyLimit(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Default = Response{Status: 200, DelayMS: 400}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 1)

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, l))
			codes[i] = w.Code
		}(i)
	}
	wg.Wait()
	if (codes[0] == 200 && codes[1] == 503) || (codes[0] == 503 && codes[1] == 200) {
		return
	}
	t.Fatalf("codes = %v, want one 200 and one 503", codes)
}

func TestCaptureDelayEndsOnDisconnect(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Default = Response{Status: 200, DelayMS: 5000}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512)

	ctx, cancel := context.WithCancel(context.Background())
	r := captureRequest(http.MethodGet, "/", nil, l).WithContext(contextWithLease(ctx, l))
	done := make(chan struct{})
	go func() {
		c.ServeHTTP(httptest.NewRecorder(), r)
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the delay did not end on disconnect")
	}
}

func TestCaptureStoreFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	os.WriteFile(blocker, []byte("x"), 0o600)
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	defer svc.Shutdown(context.Background())
	c := NewCapture(svc, 1<<20, 512)

	w := httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, Lease{Label: "demo"}))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}
