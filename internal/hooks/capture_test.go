package hooks

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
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
	c := NewCapture(svc, 1<<20, 512, "")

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
	c := NewCapture(svc, 1<<20, 512, "")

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
	c := NewCapture(testService(t), 1<<20, 512, "")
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
	c := NewCapture(svc, 1<<20, 512, "")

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
	c := NewCapture(svc, 1<<20, 512, "")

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

	l.Default.Headers = []Header{
		{Name: "Access-Control-Allow-Origin", Value: "*"},
		{Name: "Vary", Value: "Accept-Encoding, Origin"},
	}
	l = captureLease(t, svc, l)
	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, l))
	if got := w.Header().Values("Vary"); len(got) != 1 || got[0] != "Accept-Encoding, Origin" {
		t.Fatalf("Vary = %v, want exactly one line", got)
	}

	small := NewCapture(svc, 4, 512, "")
	w = httptest.NewRecorder()
	small.ServeHTTP(w, captureRequest(http.MethodPost, "/", strings.NewReader("abcdef"), l))
	if w.Code != http.StatusRequestEntityTooLarge || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("413 under cors = %d %v", w.Code, w.Header())
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Body.String() != "request body too large\n" {
		t.Fatalf("413 response = %v %q", w.Header(), w.Body.String())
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
	c := NewCapture(svc, 16, 512, "")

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
	c := NewCapture(svc, 1<<20, 1, "")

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
	c := NewCapture(svc, 1<<20, 512, "")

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

func TestCaptureFireAndForgetClientKeepsEvent(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	c := NewCapture(svc, 1<<20, 512, "")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.ServeHTTP(w, r.WithContext(contextWithLease(r.Context(), l)))
	})}
	go srv.Serve(ln)
	defer srv.Close()

	send := func(halfClose bool) {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprint(conn, "GET /ping HTTP/1.1\r\nHost: demo.hooks.example.com\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		if !halfClose {
			return
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
		buf := make([]byte, 512)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _ := conn.Read(buf)
		if !strings.Contains(string(buf[:n]), "200 OK") {
			t.Errorf("half-close answer = %q, want 200", string(buf[:n]))
		}
	}
	for i := 0; i < 50; i++ {
		send(false)
	}
	for i := 0; i < 50; i++ {
		send(true)
	}

	waitUntil(t, func() bool {
		n, _, _ := svc.Store().Usage()
		return n == 100
	})
	if n, _, _ := svc.Store().Usage(); n != 100 {
		t.Fatalf("events stored = %d, want 100", n)
	}
}

func TestCaptureQueryPairsInArrivalOrder(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	c := NewCapture(svc, 1<<20, 512, "")

	w := httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/p?b=1&a=%zz&c=3&x=1;y=2&d=4&d=5&e=%61&f=&g", nil, l))
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	e := mustList(t, svc.Store(), EventQuery{Lease: "demo"})[0]
	want := []Pair{{Name: "b", Value: "1"}, {Name: "c", Value: "3"}, {Name: "x", Value: "1;y=2"}, {Name: "d", Value: "4"}, {Name: "d", Value: "5"}, {Name: "e", Value: "a"}, {Name: "f", Value: ""}, {Name: "g", Value: ""}}
	if !reflect.DeepEqual(e.HTTP.Query, want) {
		t.Fatalf("query = %+v, want %+v", e.HTTP.Query, want)
	}
	if e.HTTP.Target != "/p?b=1&a=%zz&c=3&x=1;y=2&d=4&d=5&e=%61&f=&g" {
		t.Fatalf("target = %q", e.HTTP.Target)
	}
}

func TestCaptureStoreFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	os.WriteFile(blocker, []byte("x"), 0o600)
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	defer svc.Shutdown(context.Background())
	c := NewCapture(svc, 1<<20, 512, "")

	w := httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest(http.MethodGet, "/", nil, Lease{Label: "demo"}))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestCaptureRecordsResponseSnapshot(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.CORS = true
	l.Routes = []Route{
		{Path: "/json", Response: Response{Status: 201, Headers: []Header{{Name: "Content-Type", Value: "application/json"}}, Body: `{"id":42}`}},
		{Path: "/big", Response: Response{Status: 200, Body: strings.Repeat("x", 5000)}},
		{Path: "/cap", Response: Response{Status: 200, Body: strings.Repeat("c", 4096)}},
		{Path: "/over", Response: Response{Status: 200, Body: strings.Repeat("d", 4097)}},
	}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512, "")

	w := httptest.NewRecorder()
	r := captureRequest("GET", "/anything", nil, l)
	r.Header.Set("Origin", "https://other.example")
	c.ServeHTTP(w, r)
	jsonW := httptest.NewRecorder()
	c.ServeHTTP(jsonW, captureRequest("POST", "/json", nil, l))
	c.ServeHTTP(httptest.NewRecorder(), captureRequest("GET", "/big", nil, l))
	w = httptest.NewRecorder()
	r = captureRequest("OPTIONS", "/json", nil, l)
	r.Header.Set("Origin", "https://other.example")
	r.Header.Set("Access-Control-Request-Method", "POST")
	c.ServeHTTP(w, r)
	if w.Code != 204 || w.Body.String() != "" {
		t.Fatalf("preflight = %d %q", w.Code, w.Body.String())
	}
	NewCapture(svc, 4, 512, "").ServeHTTP(httptest.NewRecorder(), captureRequest("POST", "/big", strings.NewReader("12345"), l))
	c.ServeHTTP(httptest.NewRecorder(), captureRequest("GET", "/cap", nil, l))
	c.ServeHTTP(httptest.NewRecorder(), captureRequest("GET", "/over", nil, l))

	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 7 {
		t.Fatalf("events = %d, want 7", len(events))
	}
	over, exact, truncated, preflight, big, json, plain := events[0].HTTP, events[1].HTTP, events[2].HTTP, events[3].HTTP, events[4].HTTP, events[5].HTTP, events[6].HTTP
	if plain.Response == nil || plain.Response.Status != 200 || plain.Response.Size != 0 || plain.Response.Body != "" {
		t.Fatalf("plain snapshot = %+v", plain.Response)
	}
	if !reflect.DeepEqual(plain.Response.Headers, []Pair{
		{Name: "Access-Control-Allow-Origin", Value: "*"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
		{Name: "Vary", Value: "Origin"},
	}) {
		t.Fatalf("plain headers = %+v", plain.Response.Headers)
	}
	if json.Response.Status != 201 || json.Response.Body != `{"id":42}` || json.Response.Size != 9 {
		t.Fatalf("json snapshot = %+v", json.Response)
	}
	if pairValue(json.Response.Headers, "Content-Type") != "application/json" || pairValue(json.Response.Headers, "Access-Control-Allow-Origin") != "*" {
		t.Fatalf("json headers = %+v", json.Response.Headers)
	}
	if got := sortedPairs(jsonW.Header()); !reflect.DeepEqual(got, json.Response.Headers) {
		t.Fatalf("json recorder headers = %+v, snapshot = %+v", got, json.Response.Headers)
	}
	if big.Response.Size != 5000 || !big.Response.Truncated || len(big.Response.Body) != 4096 {
		t.Fatalf("big snapshot = size %d truncated %v body %d", big.Response.Size, big.Response.Truncated, len(big.Response.Body))
	}
	if exact.Response.Size != 4096 || exact.Response.Truncated || len(exact.Response.Body) != 4096 {
		t.Fatalf("exact snapshot = size %d truncated %v body %d", exact.Response.Size, exact.Response.Truncated, len(exact.Response.Body))
	}
	if over.Response.Size != 4097 || !over.Response.Truncated || len(over.Response.Body) != 4096 {
		t.Fatalf("over snapshot = size %d truncated %v body %d", over.Response.Size, over.Response.Truncated, len(over.Response.Body))
	}
	if preflight.Response.Status != 204 || preflight.Response.Body != "" || pairValue(preflight.Response.Headers, "Access-Control-Allow-Methods") != "POST" || pairValue(preflight.Response.Headers, "Access-Control-Allow-Headers") != "*" || pairValue(preflight.Response.Headers, "Access-Control-Max-Age") != "600" {
		t.Fatalf("preflight snapshot = %+v", preflight.Response)
	}
	if truncated.Status != 413 || truncated.Response.Status != 413 || truncated.Response.Body != "request body too large\n" || pairValue(truncated.Response.Headers, "X-Content-Type-Options") != "nosniff" {
		t.Fatalf("truncated snapshot = %+v", truncated.Response)
	}
}

func TestCaptureServesFile(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello file\n"), 0o644)
	os.WriteFile(filepath.Join(root, "denied.txt"), []byte("secret\n"), 0o000)
	os.Mkdir(filepath.Join(root, "tools"), 0o755)
	os.WriteFile(filepath.Join(root, "tools", "run.sh"), []byte("#!/bin/sh\n"), 0o644)
	os.Symlink("tools", filepath.Join(root, "current"))
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o644)
	os.Symlink(outside, filepath.Join(root, "link.txt"))
	big := make([]byte, 4<<20)
	big[0], big[len(big)-1] = 'B', 'G'
	os.WriteFile(filepath.Join(root, "big.bin"), big, 0o644)

	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Routes = []Route{
		{Path: "/h", Response: Response{Status: 200, File: "hello.txt", Headers: []Header{{Name: "X-Extra", Value: "1"}}}},
		{Path: "/ct", Response: Response{Status: 200, File: "hello.txt", Headers: []Header{{Name: "Content-Type", Value: "application/json"}}}},
		{Path: "/sh", Response: Response{Status: 200, File: "tools/run.sh"}},
		{Path: "/gone", Response: Response{Status: 200, File: "missing.txt"}},
		{Path: "/dir", Response: Response{Status: 200, File: "tools"}},
		{Path: "/esc", Response: Response{Status: 200, File: "link.txt"}},
		{Path: "/big", Response: Response{Status: 200, File: "big.bin"}},
		{Path: "/cur", Response: Response{Status: 200, File: "current/run.sh"}},
		{Path: "/denied", Response: Response{Status: 200, File: "denied.txt"}},
	}
	l = captureLease(t, svc, l)
	c := NewCapture(svc, 1<<20, 512, root)

	cases := []struct {
		name, method, target, rangeHdr string
		status                         int
		body, ctype, extra             string
	}{
		{"file", "GET", "/h", "", 200, "hello file\n", "text/plain; charset=utf-8", "1"},
		{"head", "HEAD", "/h", "", 200, "", "text/plain; charset=utf-8", "1"},
		{"range", "GET", "/h", "bytes=0-4", 206, "hello", "text/plain; charset=utf-8", "1"},
		{"configured type wins", "GET", "/ct", "", 200, "hello file\n", "application/json", ""},
		{"nested path", "GET", "/sh", "", 200, "#!/bin/sh\n", "", ""},
		{"missing", "GET", "/gone", "", 404, "file not found\n", "text/plain; charset=utf-8", ""},
		{"directory", "GET", "/dir", "", 404, "file not found\n", "text/plain; charset=utf-8", ""},
		{"symlink out", "GET", "/esc", "", 404, "file not found\n", "text/plain; charset=utf-8", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := captureRequest(tc.method, tc.target, nil, l)
			if tc.rangeHdr != "" {
				r.Header.Set("Range", tc.rangeHdr)
			}
			c.ServeHTTP(w, r)
			if w.Code != tc.status || w.Body.String() != tc.body || w.Header().Get("X-Extra") != tc.extra {
				t.Fatalf("response = %d %q extra %q", w.Code, w.Body.String(), w.Header().Get("X-Extra"))
			}
			if tc.ctype != "" && w.Header().Get("Content-Type") != tc.ctype {
				t.Fatalf("content type = %q, want %q", w.Header().Get("Content-Type"), tc.ctype)
			}
		})
	}

	w := httptest.NewRecorder()
	r := captureRequest("GET", "/h", nil, l)
	c.ServeHTTP(w, r)
	if w.Header().Get("Content-Length") != "11" || w.Header().Get("Accept-Ranges") != "bytes" || w.Header().Get("Last-Modified") == "" {
		t.Fatalf("file headers = %v", w.Header())
	}

	w = httptest.NewRecorder()
	r = captureRequest("GET", "/big", nil, l)
	r.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(big)-10))
	c.ServeHTTP(w, r)
	if w.Code != 206 || len(w.Body.String()) != 10 || !strings.HasSuffix(w.Body.String(), "G") {
		t.Fatalf("big range = %d %d bytes", w.Code, len(w.Body.String()))
	}

	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest("GET", "/cur", nil, l))
	if w.Code != 200 || w.Body.String() != "#!/bin/sh\n" {
		t.Fatalf("cur = %d %q", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	c.ServeHTTP(w, captureRequest("GET", "/denied", nil, l))
	if os.Geteuid() != 0 && (w.Code != 404 || w.Body.String() != "file not found\n") {
		t.Fatalf("denied = %d %q", w.Code, w.Body.String())
	}

	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if os.Geteuid() != 0 {
		if events[0].HTTP.Response == nil || events[0].HTTP.Response.Status != 404 || events[0].HTTP.Response.File != "denied.txt" || events[0].HTTP.Status != 404 {
			t.Fatalf("denied snapshot = %+v", events[0].HTTP)
		}
	}
	if events[1].HTTP.Response == nil || events[1].HTTP.Response.Status != 200 || events[1].HTTP.Response.File != "current/run.sh" || events[1].HTTP.Status != 200 {
		t.Fatalf("current snapshot = %+v", events[1].HTTP)
	}
	if events[2].HTTP.Response == nil || events[2].HTTP.Response.File != "big.bin" || events[2].HTTP.Response.Size != len(big) || events[2].HTTP.Response.Body != "" {
		t.Fatalf("big snapshot = %+v", events[2].HTTP.Response)
	}
	if events[3].HTTP.Response == nil || events[3].HTTP.Response.File != "hello.txt" || events[3].HTTP.Response.Size != 11 || pairValue(events[3].HTTP.Response.Headers, "X-Extra") != "1" || pairValue(events[3].HTTP.Response.Headers, "Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("file snapshot = %+v", events[3].HTTP.Response)
	}
	// newest first: events[0] the denied request, events[1] the /cur request,
	// events[2] the big range request, events[3] the /h headers request,
	// then the cases in reverse order: esc, dir, gone, sh, ct, range, head, file
	for i, path := range map[int]string{4: "link.txt", 5: "tools", 6: "missing.txt"} {
		if events[i].HTTP.Response == nil || events[i].HTTP.Response.Status != 404 || events[i].HTTP.Response.File != path || events[i].HTTP.Status != 404 {
			t.Fatalf("events[%d] = %+v", i, events[i].HTTP)
		}
	}
	if events[7].HTTP.Response.File != "tools/run.sh" || events[8].HTTP.Response.File != "hello.txt" || pairValue(events[8].HTTP.Response.Headers, "Content-Type") != "application/json" {
		t.Fatalf("nested and configured-type snapshots = %+v, %+v", events[7].HTTP.Response, events[8].HTTP.Response)
	}
}

func TestCaptureFileWithoutRoot(t *testing.T) {
	svc := testService(t)
	l, _ := svc.CreateLease("demo")
	l.Default = Response{Status: 200, File: "hello.txt"}
	l = captureLease(t, svc, l)
	w := httptest.NewRecorder()
	NewCapture(svc, 1<<20, 512, "").ServeHTTP(w, captureRequest("GET", "/", nil, l))
	if w.Code != 404 || w.Body.String() != "file not found\n" {
		t.Fatalf("without root = %d %q", w.Code, w.Body.String())
	}
}

type deadlineRecorder struct {
	header    http.Header
	status    int
	body      bytes.Buffer
	deadlines []time.Time
}

func (w *deadlineRecorder) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *deadlineRecorder) WriteHeader(status int) {
	w.status = status
}

func (w *deadlineRecorder) Write(p []byte) (int, error) {
	return w.body.Write(p)
}

func (w *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

func TestIdleDeadlineWriter(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "big.bin")
	if err := os.WriteFile(path, make([]byte, 100<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	p := &plannedResponse{
		status:  http.StatusOK,
		header:  make(http.Header),
		file:    "big.bin",
		src:     f,
		modTime: info.ModTime(),
		size:    int(info.Size()),
	}
	clock := time.Unix(1700000000, 0)
	p.now = func() time.Time {
		clock = clock.Add(65 * time.Second)
		return clock
	}

	w := &deadlineRecorder{}
	r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	p.write(r.Context(), w, r)
	p.close()

	if len(w.deadlines) < 2 {
		t.Fatalf("deadline calls = %d, want at least 2", len(w.deadlines))
	}
	for i := 1; i < len(w.deadlines); i++ {
		if diff := w.deadlines[i].Sub(w.deadlines[i-1]); diff != 65*time.Second {
			t.Fatalf("deadline %d is %v after the previous, want 65s", i, diff)
		}
	}
}

func pairValue(pairs []Pair, name string) string {
	for _, p := range pairs {
		if strings.EqualFold(p.Name, name) {
			return p.Value
		}
	}
	return ""
}
