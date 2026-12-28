package hooks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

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
		DNSAddr:         ":53",
		SMTPAddr:        ":25",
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
	if len(p) != 4 || !p["http"].Enabled || !p["https"].Enabled || p["dns"].Status != "down" || p["smtp"].Addr != ":25" {
		t.Fatalf("protocols = %+v", p)
	}
	svc.SetProto("dns", ProtoState{Enabled: true, Addr: ":53", Status: "failed", Error: "boom"})
	if got := svc.Proto("dns"); got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("Proto(dns) = %+v", got)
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
