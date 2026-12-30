package hooks

import (
	"bytes"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func testStore(t *testing.T) *Store {
	return openTestStore(t, filepath.Join(t.TempDir(), "hooks.db"))
}

func httpEvent(lease string) Event {
	return Event{Lease: lease, Proto: ProtoHTTP, Peer: "203.0.113.7:4444",
		HTTP: &HTTPEvent{HTTPSummary: HTTPSummary{Method: "GET", Target: "/", Status: 200, Route: "default"}}}
}

func mustList(t *testing.T, s *Store, q EventQuery) []Event {
	t.Helper()
	evs, err := s.ListEvents(q)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func ids(evs []Event) []uint64 {
	out := make([]uint64, len(evs))
	for i, e := range evs {
		out[i] = e.ID
	}
	return out
}

func TestStoreLeaseLifecycle(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()

	l, err := s.CreateLease("demo", now)
	if err != nil {
		t.Fatal(err)
	}
	if l.Label != "demo" || l.Revision != 1 || l.Default.Status != 200 || !l.Created.Equal(now) {
		t.Fatalf("created = %+v", l)
	}
	if _, err := s.CreateLease("demo", now); err != ErrLeaseTaken {
		t.Fatalf("duplicate lease: %v, want ErrLeaseTaken", err)
	}

	l.Default.Body = "hello"
	saved, err := s.SaveLease(l)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || saved.Default.Body != "hello" {
		t.Fatalf("saved = %+v", saved)
	}
	if _, err := s.SaveLease(l); err != ErrStaleRevision {
		t.Fatalf("stale save: %v, want ErrStaleRevision", err)
	}
	if _, err := s.SaveLease(Lease{Label: "ghost", Revision: 1}); err != ErrNotFound {
		t.Fatalf("save of a missing lease: %v, want ErrNotFound", err)
	}

	if err := s.DeleteLease("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveLease(saved); err != ErrNotFound {
		t.Fatalf("save after delete resurrected the lease: %v", err)
	}
	if _, err := s.GetLease("demo"); err != ErrNotFound {
		t.Fatalf("get after delete: %v, want ErrNotFound", err)
	}
	if err := s.DeleteLease("demo"); err != ErrNotFound {
		t.Fatalf("second delete: %v, want ErrNotFound", err)
	}
}

func TestStoreEnsureLeases(t *testing.T) {
	s := testStore(t)
	created, err := s.EnsureLeases(time.Now())
	if err != nil || !created {
		t.Fatalf("first EnsureLeases = %v, %v", created, err)
	}
	leases, _ := s.ListLeases()
	if len(leases) != 1 || len(leases[0].Label) != 8 {
		t.Fatalf("leases = %+v", leases)
	}
	if created, _ := s.EnsureLeases(time.Now()); created {
		t.Fatal("second EnsureLeases created another lease")
	}
}

func TestStoreZone(t *testing.T) {
	s := testStore(t)
	z, _ := s.GetZone()
	if z.Revision != 0 || len(z.TXT) != 0 {
		t.Fatalf("initial zone = %+v", z)
	}
	z.TXT = []ZoneTXT{{Name: "_acme-challenge", Values: []string{"abc"}}}
	saved, err := s.SaveZone(z)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("SaveZone = %+v, %v", saved, err)
	}
	if _, err := s.SaveZone(z); err != ErrStaleRevision {
		t.Fatalf("stale zone save: %v, want ErrStaleRevision", err)
	}
	if got, _ := s.GetZone(); !reflect.DeepEqual(got.TXT, z.TXT) || got.Revision != 1 {
		t.Fatalf("GetZone = %+v", got)
	}
}

func TestStoreEvents(t *testing.T) {
	s := testStore(t)
	s.CreateLease("a", time.Now())
	s.CreateLease("b", time.Now())

	e1, _ := s.AddEvent(httpEvent("a"), []byte("one"))
	e2, _ := s.AddEvent(Event{Lease: "a", Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)
	e3, _ := s.AddEvent(httpEvent("b"), []byte("three"))
	if e1.ID != 1 || e2.ID != 2 || e3.ID != 3 {
		t.Fatalf("ids = %d %d %d, want 1 2 3", e1.ID, e2.ID, e3.ID)
	}
	if e1.Time.IsZero() {
		t.Fatal("AddEvent left Time zero")
	}
	if got := e1.Summary().Summary.(HTTPSummary).Method; got != "GET" {
		t.Fatalf("summary method = %q", got)
	}

	equals := func(name string, got, want []uint64) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ids = %v, want %v", name, got, want)
		}
	}
	equals("newest first", ids(mustList(t, s, EventQuery{})), []uint64{3, 2, 1})
	equals("after ascending", ids(mustList(t, s, EventQuery{After: 1})), []uint64{2, 3})
	equals("before descending", ids(mustList(t, s, EventQuery{Before: 3})), []uint64{2, 1})
	equals("limit", ids(mustList(t, s, EventQuery{Limit: 2})), []uint64{3, 2})
	equals("lease filter", ids(mustList(t, s, EventQuery{Lease: "a"})), []uint64{2, 1})
	equals("proto filter", ids(mustList(t, s, EventQuery{Proto: ProtoDNS})), []uint64{2})
	equals("after wins over before", ids(mustList(t, s, EventQuery{After: 1, Before: 3})), []uint64{2})

	ev, body, err := s.GetEvent(3)
	if err != nil || ev.Lease != "b" || string(body) != "three" {
		t.Fatalf("GetEvent = %+v, %q, %v", ev, body, err)
	}
	if _, _, err := s.GetEvent(99); err != ErrNotFound {
		t.Fatalf("missing event: %v, want ErrNotFound", err)
	}

	if n, _, _ := s.Usage(); n != 3 {
		t.Fatalf("usage events = %d, want 3", n)
	}
	if err := s.DeleteEvent(2); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := s.Usage(); n != 2 {
		t.Fatalf("usage events after delete = %d, want 2", n)
	}
	cleared, err := s.ClearEvents("a")
	if err != nil || cleared != 1 {
		t.Fatalf("ClearEvents = %d, %v", cleared, err)
	}
	equals("after clear", ids(mustList(t, s, EventQuery{})), []uint64{3})
}

func TestStorePurge(t *testing.T) {
	s := testStore(t)
	s.CreateLease("a", time.Now())
	now := time.Now().UTC()
	s.AddEvent(Event{Lease: "a", Time: now.Add(-200 * time.Hour), Proto: ProtoHTTP, HTTP: &HTTPEvent{}}, []byte("old"))
	keep, _ := s.AddEvent(Event{Lease: "a", Time: now, Proto: ProtoHTTP, HTTP: &HTTPEvent{}}, []byte("keep"))
	bare, _ := s.AddEvent(Event{Lease: "a", Time: now, Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)

	if _, bytes, _ := s.Usage(); bytes == 0 {
		t.Fatal("a bodyless event was not charged")
	}

	removed, err := s.Purge(now, 168*time.Hour, 1<<30)
	if err != nil || removed != 1 {
		t.Fatalf("purge by age = %d, %v", removed, err)
	}
	if got := ids(mustList(t, s, EventQuery{})); !reflect.DeepEqual(got, []uint64{bare.ID, keep.ID}) {
		t.Fatalf("after age purge ids = %v", got)
	}

	_, total, _ := s.Usage()
	removed, err = s.Purge(now, 168*time.Hour, total-1)
	if err != nil || removed != 1 {
		t.Fatalf("purge by bytes = %d, %v", removed, err)
	}
	if got := ids(mustList(t, s, EventQuery{})); !reflect.DeepEqual(got, []uint64{bare.ID}) {
		t.Fatalf("after byte purge ids = %v, want only the newest", got)
	}
}

func TestStorePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.db")
	s := openTestStore(t, path)
	s.CreateLease("demo", time.Now())
	first, _ := s.AddEvent(httpEvent("demo"), []byte("body"))
	s.Close()

	s2 := openTestStore(t, path)
	if _, err := s2.GetLease("demo"); err != nil {
		t.Fatalf("lease lost: %v", err)
	}
	if _, body, err := s2.GetEvent(first.ID); err != nil || string(body) != "body" {
		t.Fatalf("event lost: %q, %v", body, err)
	}
	if got := ids(mustList(t, s2, EventQuery{Lease: "demo"})); !reflect.DeepEqual(got, []uint64{first.ID}) {
		t.Fatalf("lease events after reopen = %v, want only %d", got, first.ID)
	}
	if leaseIndexEntries(t, s2) != 1 {
		t.Fatalf("index entries after reopen = %d, want 1", leaseIndexEntries(t, s2))
	}
	next, _ := s2.AddEvent(httpEvent("demo"), nil)
	if next.ID != first.ID+1 {
		t.Fatalf("next id = %d, want %d", next.ID, first.ID+1)
	}
	if leaseIndexEntries(t, s2) != 2 {
		t.Fatalf("index entries after second event = %d, want 2", leaseIndexEntries(t, s2))
	}
}

func TestStoreByteAccountingAfterRemovals(t *testing.T) {
	s := testStore(t)
	s.CreateLease("a", time.Now())
	s.CreateLease("b", time.Now())
	s.AddEvent(httpEvent("a"), []byte("one"))
	s.AddEvent(httpEvent("b"), []byte("two"))
	s.AddEvent(httpEvent("b"), nil)
	_, before, _ := s.Usage()
	if before == 0 {
		t.Fatal("nothing was charged")
	}

	if err := s.DeleteEvent(999); err != ErrNotFound {
		t.Fatalf("delete of a missing event: %v, want ErrNotFound", err)
	}
	if _, after, _ := s.Usage(); after != before {
		t.Fatalf("bytes changed by a failed delete: %d to %d", before, after)
	}

	if _, err := s.ClearEvents("a"); err != nil {
		t.Fatal(err)
	}
	if _, afterA, _ := s.Usage(); afterA >= before || afterA == 0 {
		t.Fatalf("bytes after clearing a: %d, were %d", afterA, before)
	}

	if err := s.DeleteLease("b"); err != nil {
		t.Fatal(err)
	}
	if n, afterB, _ := s.Usage(); n != 0 || afterB != 0 {
		t.Fatalf("usage after deleting b: %d events, %d bytes, want 0 and 0", n, afterB)
	}
}

func TestStorePurgeSpansBatches(t *testing.T) {
	s := testStore(t)
	s.CreateLease("a", time.Now())
	now := time.Now().UTC()
	for i := 0; i < 1200; i++ {
		s.AddEvent(httpEvent("a"), []byte("x"))
	}

	removed, err := s.Purge(now.Add(2*time.Hour), time.Hour, 1<<30)
	if err != nil || removed != 1200 {
		t.Fatalf("age purge = %d, %v, want 1200", removed, err)
	}
	if n, bytes, _ := s.Usage(); n != 0 || bytes != 0 {
		t.Fatalf("usage after the age purge: %d events, %d bytes", n, bytes)
	}

	for i := 0; i < 1200; i++ {
		s.AddEvent(httpEvent("a"), []byte("x"))
	}
	_, total, _ := s.Usage()
	removed, err = s.Purge(now, 168*time.Hour, total/2)
	if err != nil || removed < 590 || removed > 610 {
		t.Fatalf("byte purge = %d, %v, want about 600", removed, err)
	}
	if _, after, _ := s.Usage(); after > total/2 {
		t.Fatalf("bytes after the byte purge = %d, cap %d", after, total/2)
	}
}

func leaseIndexEntries(t *testing.T, s *Store) int {
	t.Helper()
	n := 0
	if err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte("lease_events")).Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStoreLeaseIndexPaging(t *testing.T) {
	s := testStore(t)
	s.CreateLease("loud", time.Now())
	s.CreateLease("quiet", time.Now())
	for i := 0; i < 30; i++ {
		s.AddEvent(httpEvent("loud"), nil)
	}
	var quiet []uint64
	for i := 0; i < 4; i++ {
		e, err := s.AddEvent(Event{Lease: "quiet", Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		quiet = append(quiet, e.ID)
	}
	var last uint64
	for i := 0; i < 5; i++ {
		e, _ := s.AddEvent(httpEvent("loud"), nil)
		last = e.ID
	}

	equals := func(name string, q EventQuery, want []uint64) {
		t.Helper()
		if got := ids(mustList(t, s, q)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ids = %v, want %v", name, got, want)
		}
	}
	equals("lease page", EventQuery{Lease: "quiet"}, []uint64{quiet[3], quiet[2], quiet[1], quiet[0]})
	equals("lease page limited", EventQuery{Lease: "quiet", Limit: 2}, []uint64{quiet[3], quiet[2]})
	equals("lease before", EventQuery{Lease: "quiet", Before: quiet[2]}, []uint64{quiet[1], quiet[0]})
	equals("lease after", EventQuery{Lease: "quiet", After: quiet[0]}, []uint64{quiet[1], quiet[2], quiet[3]})
	equals("lease after limited", EventQuery{Lease: "quiet", After: quiet[0], Limit: 2}, []uint64{quiet[1], quiet[2]})
	equals("lease with proto", EventQuery{Lease: "quiet", Proto: ProtoDNS, Limit: 1}, []uint64{quiet[3]})
	equals("unfiltered page", EventQuery{Limit: 3}, []uint64{last, last - 1, last - 2})
	if leaseIndexEntries(t, s) != 39 {
		t.Fatalf("index entries = %d, want 39", leaseIndexEntries(t, s))
	}
}

func TestStoreClearAndDeleteThroughTheIndex(t *testing.T) {
	s := testStore(t)
	s.CreateLease("a", time.Now())
	s.CreateLease("b", time.Now())
	for i := 0; i < 1201; i++ {
		s.AddEvent(httpEvent("a"), []byte("x"))
	}
	kept, _ := s.AddEvent(httpEvent("b"), []byte("y"))

	cleared, err := s.ClearEvents("a")
	if err != nil || cleared != 1201 {
		t.Fatalf("ClearEvents = %d, %v, want 1201", cleared, err)
	}
	if got := ids(mustList(t, s, EventQuery{})); !reflect.DeepEqual(got, []uint64{kept.ID}) {
		t.Fatalf("events after clear = %v, want only %d", got, kept.ID)
	}
	if leaseIndexEntries(t, s) != 1 {
		t.Fatalf("index entries after clear = %d, want 1", leaseIndexEntries(t, s))
	}

	s.AddEvent(httpEvent("b"), []byte("z"))
	if err := s.DeleteLease("b"); err != nil {
		t.Fatal(err)
	}
	if n, bytes, _ := s.Usage(); n != 0 || bytes != 0 {
		t.Fatalf("usage after delete = %d events, %d bytes, want 0 and 0", n, bytes)
	}
	if leaseIndexEntries(t, s) != 0 {
		t.Fatalf("index entries after delete = %d, want 0", leaseIndexEntries(t, s))
	}
	if _, _, err := s.GetEvent(kept.ID); err != ErrNotFound {
		t.Fatalf("event after lease delete: %v, want ErrNotFound", err)
	}
}

func TestClearLeaseEventsRemovesOrphanIndex(t *testing.T) {
	s := testStore(t)
	e1, _ := s.AddEvent(Event{Lease: "a", Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)
	s.AddEvent(Event{Lease: "a", Proto: ProtoDNS, DNS: &DNSEvent{}}, nil)
	err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketLeaseEvents).Put(leaseEventKey("a", e1.ID+1000), []byte{1})
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		n, _ := s.ClearEvents("a")
		done <- n
	}()
	select {
	case n := <-done:
		if n != 2 {
			t.Fatalf("removed %d, want 2", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ClearEvents did not finish")
	}
	left := 0
	s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketLeaseEvents).Cursor()
		for k, _ := c.Seek(leasePrefix("a")); k != nil && bytes.HasPrefix(k, leasePrefix("a")); k, _ = c.Next() {
			left++
		}
		return nil
	})
	if left != 0 {
		t.Fatalf("%d index entries left", left)
	}
}
