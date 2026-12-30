package hooks

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type seqRandReader struct {
	chunks [][]byte
	calls  int
}

func (r *seqRandReader) Read(p []byte) (int, error) {
	chunk := r.chunks[r.calls%len(r.chunks)]
	r.calls++
	return copy(p, chunk), nil
}

func testHooksConfig(dbPath string) config.HooksConfig {
	return config.HooksConfig{
		Enabled:         true,
		Domain:          "hooks.example.com",
		ManagementHost:  "tweaker.hooks.example.com",
		PublicIP:        "203.0.113.10",
		NS:              []string{"ns1.hooks.example.com", "ns2.hooks.example.com"},
		TLSCert:         "/etc/tweaker/cert.pem",
		TLSKey:          "/etc/tweaker/key.pem",
		HTTPAddr:        ":80",
		HTTPSAddr:       ":443",
		DNSAddr:         "",
		SMTPAddr:        "",
		SMTPSessions:    64,
		DBPath:          dbPath,
		RetentionHours:  168,
		MaxBodyBytes:    1 << 20,
		MaxMessageBytes: 10 << 20,
		MaxStoreBytes:   512 << 20,
	}
}

func testService(t *testing.T) *Service {
	t.Helper()
	svc := NewService(testHooksConfig(filepath.Join(t.TempDir(), "hooks.db")), zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	return svc
}

func TestServiceCreatesRandomLease(t *testing.T) {
	svc := testService(t)
	if svc.StoreErr() != nil {
		t.Fatal(svc.StoreErr())
	}
	leases, err := svc.Store().ListLeases()
	if err != nil || len(leases) != 1 || len(leases[0].Label) != 8 {
		t.Fatalf("leases = %+v, %v", leases, err)
	}
	if _, ok := svc.LookupLease(leases[0].Label); !ok {
		t.Fatal("the random lease does not resolve")
	}
	if _, ok := svc.LookupLease("ghost"); ok {
		t.Fatal("an unknown lease resolved")
	}

	if l, err := svc.CreateLease("Demo"); err != nil || l.Label != "demo" {
		t.Fatalf("CreateLease = %+v, %v", l, err)
	}
	if _, err := svc.CreateLease("demo"); !errors.Is(err, ErrLeaseTaken) {
		t.Fatalf("duplicate CreateLease = %v, want ErrLeaseTaken", err)
	}
	for _, bad := range []string{"mx", "www", "tweaker", "ns1", "_acme", "bad.label"} {
		if _, err := svc.CreateLease(bad); err == nil {
			t.Errorf("label %q was accepted", bad)
		}
	}
	random, err := svc.CreateLease("")
	if err != nil || len(random.Label) != 8 {
		t.Fatalf("random CreateLease = %+v, %v", random, err)
	}
}

func TestServiceSaveValidates(t *testing.T) {
	svc := testService(t)
	l, err := svc.CreateLease("demo")
	if err != nil {
		t.Fatal(err)
	}
	if l, err = svc.SaveLease(l); err != nil {
		t.Fatalf("saving an unchanged lease: %v", err)
	}

	l.Default.Status = 42
	if _, err := svc.SaveLease(l); err == nil {
		t.Fatal("an invalid lease was saved")
	}
	if _, err := svc.SaveZone(Zone{TXT: []ZoneTXT{{Name: "acme"}}}); err == nil {
		t.Fatal("an invalid zone was saved")
	}
}

func TestServiceStoreFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	defer svc.Shutdown(context.Background())

	if svc.Store() != nil || svc.StoreErr() == nil {
		t.Fatalf("Store = %v, StoreErr = %v", svc.Store(), svc.StoreErr())
	}
	if _, ok := svc.LookupLease("demo"); ok {
		t.Fatal("a lease resolved without a store")
	}
	if _, err := svc.Record(context.Background(), Event{Lease: "demo"}, nil); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("Record = %v, want ErrStoreUnavailable", err)
	}
	if svc.RecordAsync(Event{Lease: "demo"}, nil) {
		t.Fatal("RecordAsync accepted without a store")
	}
	if svc.Dropped() != 0 {
		t.Fatalf("Dropped() without a writer = %d, want 0", svc.Dropped())
	}
	if _, err := svc.CreateLease("demo"); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("CreateLease without a store = %v, want ErrStoreUnavailable", err)
	}
	if _, err := svc.SaveLease(Lease{Label: "demo"}); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("SaveLease without a store = %v, want ErrStoreUnavailable", err)
	}
	if _, err := svc.SaveZone(Zone{}); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("SaveZone without a store = %v, want ErrStoreUnavailable", err)
	}

	svc.Shutdown(context.Background())
}

func TestServiceRecord(t *testing.T) {
	svc := testService(t)
	e, err := svc.Record(context.Background(), httpEvent("demo"), []byte("body"))
	if err != nil || e.ID != 1 {
		t.Fatalf("Record = %+v, %v", e, err)
	}
	if !svc.RecordAsync(httpEvent("demo"), nil) {
		t.Fatal("RecordAsync dropped")
	}
	waitUntil(t, func() bool {
		n, _, _ := svc.Store().Usage()
		return n == 2
	})
	if err := svc.writer.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if svc.RecordAsync(httpEvent("demo"), nil) {
		t.Fatal("RecordAsync accepted after the writer stopped")
	}
	if got := svc.Dropped(); got != 1 {
		t.Fatalf("Dropped() = %d, want 1", got)
	}
}

func TestServiceCreateLeaseRedrawsCollisions(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("01020304"); err != nil {
		t.Fatal(err)
	}
	old := rand.Reader
	defer func() { rand.Reader = old }()

	seq := &seqRandReader{chunks: [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}}}
	rand.Reader = seq
	l, err := svc.CreateLease("")
	if err != nil {
		t.Fatal(err)
	}
	if l.Label != "05060708" || seq.calls != 2 {
		t.Fatalf("label = %q after %d draws, want 05060708 after 2", l.Label, seq.calls)
	}

	again := &seqRandReader{chunks: [][]byte{{5, 6, 7, 8}}}
	rand.Reader = again
	if _, err := svc.CreateLease(""); !errors.Is(err, ErrLeaseTaken) {
		t.Fatalf("CreateLease with every draw colliding = %v, want ErrLeaseTaken", err)
	}
	if again.calls != 8 {
		t.Fatalf("draws = %d, want 8", again.calls)
	}
}

func TestServiceShutdownPurgeLoopBudget(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	svc := &Service{log: zap.New(core), stopCh: make(chan struct{}), loopDone: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		svc.Shutdown(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not respect the context budget")
	}
	if logs.Len() != 1 {
		t.Fatalf("warnings = %d, want 1", logs.Len())
	}
}

func TestServicePurgesOldEvents(t *testing.T) {
	svc := testService(t)
	old := Event{Lease: "demo", Time: time.Now().Add(-200 * time.Hour), Proto: ProtoHTTP, HTTP: &HTTPEvent{}}
	if _, err := svc.Record(context.Background(), old, nil); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := svc.Store().Usage(); n != 1 {
		t.Fatalf("events before the purge = %d, want 1", n)
	}

	svc.purge()

	if n, _, _ := svc.Store().Usage(); n != 0 {
		t.Fatalf("events after the purge = %d, want 0", n)
	}
}

func TestServiceSeedsProtocols(t *testing.T) {
	svc := testService(t)
	p := svc.Protocols()
	if len(p) != 4 || !p["http"].Enabled || !p["https"].Enabled || p["dns"].Status != "down" || p["dns"].Addr != "" || p["smtp"].Addr != "" {
		t.Fatalf("protocols = %+v", p)
	}
	svc.SetProto("dns", ProtoState{Enabled: true, Addr: ":53", Status: "failed", Error: "boom"})
	if got := svc.Proto("dns"); got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("Proto(dns) = %+v", got)
	}
}

func TestServiceLeaseCache(t *testing.T) {
	svc := testService(t)
	l, err := svc.CreateLease("demo")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := svc.LookupLease("DEMO")
	if !ok || got.Label != "demo" {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, err := svc.CreateLease("demo"); !errors.Is(err, ErrLeaseTaken) {
		t.Fatalf("second create = %v", err)
	}
	direct := l
	direct.CORS = true
	directSaved, err := svc.Store().SaveLease(direct)
	if err != nil {
		t.Fatal(err)
	}
	if cached, _ := svc.LookupLease("demo"); cached.CORS || cached.Revision != l.Revision {
		t.Fatalf("a store write behind the service changed the cache: %+v", cached)
	}
	svc.leaseMu.Lock()
	delete(svc.leases, "demo")
	svc.leaseMu.Unlock()
	if refilled, ok := svc.LookupLease("demo"); !ok || refilled.Revision != directSaved.Revision || !refilled.CORS {
		t.Fatalf("cache refill = %+v %v", refilled, ok)
	}
	directSaved.Default.Body = "changed"
	saved, err := svc.SaveLease(directSaved)
	if err != nil {
		t.Fatal(err)
	}
	if cached, _ := svc.LookupLease("demo"); cached.Default.Body != "changed" || cached.Revision != saved.Revision {
		t.Fatalf("SaveLease did not refresh the cache: %+v", cached)
	}
	if err := svc.DeleteLease("demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.LookupLease("demo"); ok {
		t.Fatal("deleted lease still found")
	}
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatalf("recreate after delete = %v", err)
	}
}

func TestServiceWarnsOnceAMinute(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	svc := testService(t)
	svc.log = zap.New(core)
	now := time.Now()
	svc.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		svc.warnDropped("queue full", nil)
	}
	if logs.Len() != 1 {
		t.Fatalf("logged %d lines, want 1", logs.Len())
	}
	now = now.Add(61 * time.Second)
	svc.warnDropped("queue full", nil)
	if logs.Len() != 2 {
		t.Fatalf("logged %d lines after a minute, want 2", logs.Len())
	}
	if svc.Dropped() != 0 {
		t.Fatalf("a warn changed the drop count to %d", svc.Dropped())
	}
}

func TestServiceLogsStoreFailure(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.New(core))
	defer svc.Shutdown(context.Background())

	if n := logs.FilterMessage("hooks event store unavailable").Len(); n != 1 {
		t.Fatalf("store failure logged %d times, want once", n)
	}
}
