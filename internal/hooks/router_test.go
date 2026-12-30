package hooks

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLeaseContext(t *testing.T) {
	ctx := contextWithLease(context.Background(), Lease{Label: "demo"})
	if l, ok := LeaseFromContext(ctx); !ok || l.Label != "demo" {
		t.Fatalf("LeaseFromContext = %+v, %v", l, ok)
	}
	if _, ok := LeaseFromContext(context.Background()); ok {
		t.Fatal("a lease came out of an empty context")
	}
}

func TestHostRouter(t *testing.T) {
	leases := map[string]Lease{"demo": {Label: "demo"}}
	cases := []struct {
		name, host, path string
		httpsPort        string
		tls, tlsUp       bool
		noLookup         bool
		want             string
		wantLease        string
		wantLocation     string
	}{
		{name: "management over tls", host: "tweaker.hooks.example.com", path: "/", tls: true, tlsUp: true, want: "mgmt"},
		{name: "management redirects when tls is up", host: "tweaker.hooks.example.com", path: "/api/files?path=/", tlsUp: true, want: "301", wantLocation: "https://tweaker.hooks.example.com/api/files?path=/"},
		{name: "management plain when tls is down", host: "tweaker.hooks.example.com", path: "/", want: "mgmt"},
		{name: "management with port", host: "tweaker.hooks.example.com:8080", path: "/", want: "mgmt"},
		{name: "management redirect with https port", host: "tweaker.hooks.example.com", path: "/x?q=1", httpsPort: "8443", tlsUp: true, want: "301", wantLocation: "https://tweaker.hooks.example.com:8443/x?q=1"},
		{name: "management redirect omits 443", host: "tweaker.hooks.example.com", path: "/x?q=1", httpsPort: "443", tlsUp: true, want: "301", wantLocation: "https://tweaker.hooks.example.com/x?q=1"},
		{name: "management redirect omits empty port", host: "tweaker.hooks.example.com", path: "/x?q=1", httpsPort: "", tlsUp: true, want: "301", wantLocation: "https://tweaker.hooks.example.com/x?q=1"},
		{name: "management redirect drops client port", host: "tweaker.hooks.example.com:8080", path: "/x?q=1", tlsUp: true, want: "301", wantLocation: "https://tweaker.hooks.example.com/x?q=1"},
		{name: "lease host", host: "demo.hooks.example.com", path: "/login", tlsUp: true, want: "capture", wantLease: "demo"},
		{name: "lease host with port, case and dot", host: "DEMO.Hooks.Example.COM.:8443", path: "/api/files", want: "capture", wantLease: "demo"},
		{name: "lease host on tls", host: "demo.hooks.example.com", path: "/", tls: true, tlsUp: true, want: "capture", wantLease: "demo"},
		{name: "missing lease", host: "ghost.hooks.example.com", path: "/", want: "404"},
		{name: "deeper name", host: "a.demo.hooks.example.com", path: "/", want: "404"},
		{name: "zone apex", host: "hooks.example.com", path: "/", want: "404"},
		{name: "foreign host", host: "example.com", path: "/", want: "404"},
		{name: "suffix trick", host: "notdemo.hooks.example.com.evil.com", path: "/", want: "404"},
		{name: "empty host", host: "", path: "/", want: "404"},
		{name: "bracketed hostname", host: "[demo.hooks.example.com]:8443", path: "/", want: "404"},
		{name: "bracketed ipv6 with port", host: "[::1]:8080", path: "/", want: "404"},
		{name: "ipv6 without brackets", host: "::1", path: "/", want: "404"},
		{name: "leading dot", host: ".hooks.example.com", path: "/", want: "404"},
		{name: "label not a lease", host: "mydemo.hooks.example.com", path: "/", want: "404"},
		{name: "double trailing dot", host: "demo.hooks.example.com..", path: "/", want: "404"},
		{name: "lease host case and single trailing dot", host: "DEMO.hooks.example.com.", path: "/", want: "capture", wantLease: "demo"},
		{name: "nil lookup", host: "demo.hooks.example.com", path: "/", noLookup: true, want: "404"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotLease string
			r := &HostRouter{
				Domain:         "hooks.example.com",
				ManagementHost: "tweaker.hooks.example.com",
				Management:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("mgmt")) }),
				Capture: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if l, ok := LeaseFromContext(req.Context()); ok {
						gotLease = l.Label
					}
					w.Write([]byte("capture"))
				}),
				Lookup:    func(label string) (Lease, bool) { l, ok := leases[label]; return l, ok },
				HTTPSPort: tc.httpsPort,
			}
			if tc.noLookup {
				r.Lookup = nil
			}
			r.SetTLSUp(tc.tlsUp)

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Host = tc.host
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			switch tc.want {
			case "mgmt":
				if w.Code != 200 || w.Body.String() != "mgmt" {
					t.Fatalf("mgmt: %d %q", w.Code, w.Body.String())
				}
			case "capture":
				if w.Code != 200 || w.Body.String() != "capture" || gotLease != tc.wantLease {
					t.Fatalf("capture: %d %q lease %q", w.Code, w.Body.String(), gotLease)
				}
			case "404":
				if w.Code != 404 || w.Body.String() != "not found\n" {
					t.Fatalf("404: %d %q", w.Code, w.Body.String())
				}
				if w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
					t.Fatalf("404 headers = %v", w.Header())
				}
			case "301":
				if w.Code != 301 || w.Header().Get("Location") != tc.wantLocation {
					t.Fatalf("301: %d %q", w.Code, w.Header().Get("Location"))
				}
			}
		})
	}
}

func TestHostRouterUnavailableStore(t *testing.T) {
	looked := false
	r := &HostRouter{
		Domain:         "hooks.example.com",
		ManagementHost: "tweaker.hooks.example.com",
		Management:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("mgmt")) }),
		Capture:        http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("capture")) }),
		Lookup:         func(string) (Lease, bool) { looked = true; return Lease{}, false },
		Unavailable:    func() bool { return true },
	}

	w := httptest.NewRecorder()
	mgmtReq := httptest.NewRequest(http.MethodGet, "/", nil)
	mgmtReq.Host = "tweaker.hooks.example.com"
	r.ServeHTTP(w, mgmtReq)
	if w.Code != 200 || w.Body.String() != "mgmt" {
		t.Fatalf("management with a failed store = %d %q", w.Code, w.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "demo.hooks.example.com"
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != "service unavailable\n" || looked {
		t.Fatalf("lease host with a failed store = %d %q looked=%v", w.Code, w.Body.String(), looked)
	}
	if w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("503 headers = %v", w.Header())
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "a.demo.hooks.example.com"
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatalf("deeper name with a failed store = %d, want 404", w.Code)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("404 headers = %v", w.Header())
	}
}
