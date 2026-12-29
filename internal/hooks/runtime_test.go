package hooks

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/testutil"
	"github.com/SelfScriptKiddies/tweaker/internal/webserver"
	bolt "go.etcd.io/bbolt"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func listenUDPTCPPair(t *testing.T) (pc net.PacketConn, ln net.Listener, addr string) {
	t.Helper()
	var err error
	for attempt := 0; attempt < 25; attempt++ {
		pc, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = pc.LocalAddr().String()
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			return pc, ln, addr
		}
		pc.Close()
		if !errors.Is(err, syscall.EADDRINUSE) || attempt == 24 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("listen TCP on %s: %v", addr, err)
	return nil, nil, ""
}

func freeUDPPort(t *testing.T) string {
	t.Helper()
	pc, ln, addr := listenUDPTCPPair(t)
	ln.Close()
	pc.Close()
	return addr
}

func TestRuntimeRoutesByHost(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.TLSCert, cfg.TLSKey = "", ""
	cfg.HTTPAddr, cfg.HTTPSAddr = freePort(t), ""
	svc := NewService(cfg, zap.NewNop())
	rt, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("mgmt")) }))
	if err != nil {
		t.Fatal(err)
	}
	rt.Start()
	plainAddr := rt.plain.Addr().String()

	get := func(host string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, "http://"+plainAddr+"/api/files?path=/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	if resp := get("tweaker.hooks.example.com"); resp.StatusCode != 200 {
		t.Fatalf("management = %d, want 200", resp.StatusCode)
	}
	leases, _ := svc.Store().ListLeases()
	label := leases[0].Label
	if resp := get(label + ".hooks.example.com"); resp.StatusCode != 200 {
		t.Fatalf("capture = %d, want 200", resp.StatusCode)
	}
	if resp := get("ghost.hooks.example.com"); resp.StatusCode != 404 {
		t.Fatalf("unknown lease = %d, want 404", resp.StatusCode)
	}
	if resp := get("tweaker.hooks.example.com.evil.com"); resp.StatusCode != 404 {
		t.Fatalf("foreign host = %d, want 404", resp.StatusCode)
	}
	if resp := get(plainAddr); resp.StatusCode != 404 {
		t.Fatalf("access by address = %d, want 404", resp.StatusCode)
	}
	if n, _, _ := svc.Store().Usage(); n != 1 {
		t.Fatalf("events = %d, want only the captured request", n)
	}
	if st := svc.Proto("http"); st.Status != "up" || !st.Enabled || st.Addr != plainAddr {
		t.Fatalf("http protocol = %+v", st)
	}
	if st := svc.Proto("https"); st.Status != "down" || st.Enabled {
		t.Fatalf("https protocol = %+v", st)
	}

	if err := rt.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if c, err := net.Dial("tcp", plainAddr); err == nil {
		c.Close()
		t.Fatal("plain port still open after shutdown")
	}
	svc.Shutdown(context.Background())
}

func TestRuntimeTLS(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	certPath, keyPath := testutil.WriteSelfSignedCert(t, t.TempDir(), "*.hooks.example.com")
	cfg.TLSCert, cfg.TLSKey = certPath, keyPath
	cfg.HTTPAddr, cfg.HTTPSAddr = freePort(t), freePort(t)
	_, httpsPort, _ := net.SplitHostPort(cfg.HTTPSAddr)
	svc := NewService(cfg, zap.NewNop())
	rt, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("mgmt")) }))
	if err != nil {
		t.Fatal(err)
	}
	rt.Start()

	req, _ := http.NewRequest(http.MethodGet, "http://"+rt.plain.Addr().String()+"/x?q=1", nil)
	req.Host = "tweaker.hooks.example.com"
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	plain, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	plain.Body.Close()
	wantLocation := "https://tweaker.hooks.example.com:" + httpsPort + "/x?q=1"
	if plain.StatusCode != http.StatusMovedPermanently || plain.Header.Get("Location") != wantLocation {
		t.Fatalf("plain management = %d %q, want %s", plain.StatusCode, plain.Header.Get("Location"), wantLocation)
	}
	if st := svc.Proto("https"); st.Status != "up" || st.Addr != rt.secure.Addr().String() {
		t.Fatalf("https protocol = %+v", st)
	}
	if err := rt.ReloadCert(); err != nil {
		t.Fatalf("ReloadCert = %v", err)
	}

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ = http.NewRequest(http.MethodGet, "https://"+rt.secure.Addr().String()+"/", nil)
	req.Host = "tweaker.hooks.example.com"
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "mgmt" {
		t.Fatalf("tls management = %d %q", resp.StatusCode, body)
	}
	leases, _ := svc.Store().ListLeases()
	req, _ = http.NewRequest(http.MethodPost, "http://"+rt.plain.Addr().String()+"/login", strings.NewReader("a=b"))
	req.Host = leases[0].Label + ".hooks.example.com"
	captured, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	captured.Body.Close()
	if captured.StatusCode != 200 {
		t.Fatalf("plain capture = %d, want 200 with no redirect", captured.StatusCode)
	}

	if err := rt.Shutdown(); err != nil {
		t.Fatal(err)
	}
	svc.Shutdown(context.Background())
}

func TestRuntimeServeResult(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	svc := NewService(testHooksConfig(filepath.Join(t.TempDir(), "hooks.db")), zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	rt := &Runtime{Svc: svc, Router: &HostRouter{}, log: zap.New(core)}
	rt.Router.SetTLSUp(true)
	addr := "127.0.0.1:8443"

	rt.handleServeResult("http", addr, errors.New("boom"))
	if !rt.Router.tlsUp.Load() {
		t.Fatal("an http error changed the tls state")
	}
	entries := logs.FilterMessage("Hooks server error").All()
	if len(entries) != 1 {
		t.Fatalf("serve errors = %d, want 1", len(entries))
	}
	fields := entries[0].ContextMap()
	if fields["listener"] != "http" || fields["addr"] != addr || fields["error"] == nil {
		t.Fatalf("serve error fields = %v", fields)
	}

	rt.handleServeResult("https", addr, errors.New("tls died"))
	if rt.Router.tlsUp.Load() {
		t.Fatal("a dead https listener left the redirect on")
	}
	if n := logs.FilterMessage("HTTPS listener stopped, plain port serves the management host again").Len(); n != 1 {
		t.Fatalf("fallback logs = %d, want 1", n)
	}

	rt.Router.SetTLSUp(true)
	rt.handleServeResult("https", addr, http.ErrServerClosed)
	if !rt.Router.tlsUp.Load() {
		t.Fatal("server closed released the redirect")
	}
	rt.handleServeResult("https", addr, webserver.ErrStopTimedOut)
	if !rt.Router.tlsUp.Load() {
		t.Fatal("stop timeout released the redirect")
	}
	rt.handleServeResult("https", addr, nil)
	if !rt.Router.tlsUp.Load() {
		t.Fatal("a clean stop released the redirect")
	}
}

func TestRuntimeMarksHTTPListenerFailed(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	svc := NewService(cfg, zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	rt := &Runtime{Svc: svc, Router: &HostRouter{}, log: zap.NewNop()}
	svc.SetProto("http", ProtoState{Enabled: true, Addr: "127.0.0.1:0", Status: "up"})

	rt.handleServeResult("http", "127.0.0.1:0", errors.New("boom"))
	st := svc.Proto("http")
	if st.Status != "failed" || !st.Enabled || st.Addr != "127.0.0.1:0" || st.Error != "boom" {
		t.Fatalf("http protocol after serve error = %+v", st)
	}

	svc.SetProto("http", ProtoState{Enabled: true, Addr: "127.0.0.1:0", Status: "up"})
	rt.handleServeResult("http", "127.0.0.1:0", http.ErrServerClosed)
	if st := svc.Proto("http"); st.Status != "up" || st.Error != "" {
		t.Fatalf("http protocol after server closed = %+v", st)
	}
}

func TestRuntimeStartsDNS(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.TLSCert, cfg.TLSKey = "", ""
	cfg.HTTPAddr, cfg.HTTPSAddr = freePort(t), ""
	cfg.DNSAddr = freeUDPPort(t)
	svc := NewService(cfg, zap.NewNop())
	rt, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	rt.Start()
	if st := svc.Proto("dns"); st.Status != "up" || st.Addr != cfg.DNSAddr {
		t.Fatalf("dns proto = %+v", st)
	}
	if err := rt.Shutdown(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStartsSMTP(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.TLSCert, cfg.TLSKey = "", ""
	cfg.HTTPAddr, cfg.HTTPSAddr = freePort(t), ""
	cfg.SMTPAddr = freePort(t)
	cfg.SMTPSessions = 64
	svc := NewService(cfg, zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	rt, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	rt.Start()
	if st := svc.Proto("smtp"); st.Status != "up" || !st.Enabled || st.Addr != cfg.SMTPAddr {
		t.Fatalf("smtp proto = %+v", st)
	}
	if err := rt.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if st := svc.Proto("smtp"); st.Status != "down" {
		t.Fatalf("smtp proto after shutdown = %+v", st)
	}
}

func TestRuntimeBindErrorClosesListeners(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	taken := freePort(t)
	l, _ := net.Listen("tcp", taken)
	defer l.Close()
	cfg.HTTPAddr = taken
	svc := NewService(cfg, zap.NewNop())
	defer svc.Shutdown(context.Background())
	if _, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc, http.NotFoundHandler()); err == nil {
		t.Fatal("a taken http address was accepted")
	}
}

func TestRuntimeShutdownDrainsQueuedEvents(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.TLSCert, cfg.TLSKey = "", ""
	cfg.HTTPAddr, cfg.HTTPSAddr = freePort(t), ""
	svc := NewService(cfg, zap.NewNop())
	rt, err := NewRuntime(cfg, t.TempDir(), zap.NewNop(), svc, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	rt.Start()

	hold := make(chan struct{})
	locked := make(chan struct{})
	go func() {
		svc.Store().db.Update(func(*bolt.Tx) error {
			close(locked)
			<-hold
			return nil
		})
	}()
	<-locked
	for i := 0; i < 3; i++ {
		if !svc.RecordAsync(httpEvent("demo"), nil) {
			t.Fatal("RecordAsync dropped while the store was held")
		}
	}

	done := make(chan error, 1)
	go func() { done <- rt.Shutdown() }()
	time.Sleep(50 * time.Millisecond)
	close(hold)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not return")
	}

	s2, err := OpenStore(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if n, _, _ := s2.Usage(); n != 3 {
		t.Fatalf("events after shutdown = %d, want the 3 queued events committed", n)
	}
}
