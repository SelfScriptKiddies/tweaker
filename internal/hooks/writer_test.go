package hooks

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in time")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestWriterSubmitCommits(t *testing.T) {
	var calls atomic.Int64
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		calls.Add(1)
		e.ID = uint64(calls.Load())
		return e, nil
	}, 8, nil)
	w.Start()
	defer w.Stop(context.Background())

	e, err := w.Submit(context.Background(), Event{Lease: "demo"}, nil)
	if err != nil || e.ID != 1 {
		t.Fatalf("Submit = %+v, %v", e, err)
	}
	if !w.SubmitAsync(Event{Lease: "demo"}, nil) {
		t.Fatal("SubmitAsync dropped on an empty queue")
	}
	waitUntil(t, func() bool { return calls.Load() == 2 })
}

func TestWriterAsyncDropsWhenFull(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 8)
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		started <- struct{}{}
		<-block
		return e, nil
	}, 1, nil)
	w.Start()

	w.SubmitAsync(Event{Lease: "a"}, nil)
	<-started
	if !w.SubmitAsync(Event{Lease: "b"}, nil) {
		t.Fatal("queue of size 1 refused its first queued item")
	}
	if w.SubmitAsync(Event{Lease: "c"}, nil) {
		t.Fatal("a full queue accepted an item")
	}
	if w.Dropped() != 1 {
		t.Fatalf("Dropped = %d, want 1", w.Dropped())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := w.Submit(ctx, Event{Lease: "d"}, nil); !errors.Is(err, ErrWriterFull) {
		t.Fatalf("Submit on a full queue = %v, want ErrWriterFull", err)
	}
	if w.Dropped() != 1 {
		t.Fatalf("a failed Submit counted as a drop: %d", w.Dropped())
	}

	close(block)
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWriterStopDrainsAndCloses(t *testing.T) {
	var calls atomic.Int64
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		calls.Add(1)
		return e, nil
	}, 8, nil)
	w.Start()
	for i := 0; i < 3; i++ {
		w.SubmitAsync(Event{Lease: "a"}, nil)
	}
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("committed %d of 3 queued events", calls.Load())
	}
	if _, err := w.Submit(context.Background(), Event{}, nil); !errors.Is(err, ErrWriterClosed) {
		t.Fatalf("Submit after Stop = %v, want ErrWriterClosed", err)
	}
	if w.SubmitAsync(Event{}, nil) {
		t.Fatal("SubmitAsync after Stop accepted an item")
	}
}

func TestWriterStopRetryWaitsForDrain(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 8)
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		started <- struct{}{}
		<-block
		return e, nil
	}, 8, nil)
	w.Start()
	w.SubmitAsync(Event{Lease: "a"}, nil)
	w.SubmitAsync(Event{Lease: "b"}, nil)
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := w.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first Stop = %v, want context deadline exceeded", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if err := w.Stop(ctx2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Stop while still blocked = %v, want context deadline exceeded", err)
	}

	close(block)
	if err := w.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after the drain = %v, want nil", err)
	}
}

func TestWriterStopReleasesSubmitWaitingForRoom(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 8)
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		started <- struct{}{}
		<-block
		return e, nil
	}, 1, nil)
	w.Start()
	w.SubmitAsync(Event{Lease: "a"}, nil)
	<-started
	w.SubmitAsync(Event{Lease: "b"}, nil)

	queued := make(chan error, 1)
	go func() {
		_, err := w.Submit(context.Background(), Event{Lease: "c"}, nil)
		queued <- err
	}()
	time.Sleep(20 * time.Millisecond)

	stopDone := make(chan error, 1)
	go func() { stopDone <- w.Stop(context.Background()) }()
	select {
	case err := <-queued:
		if !errors.Is(err, ErrWriterClosed) {
			t.Fatalf("Submit waiting for room = %v, want ErrWriterClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a Submit waiting for room was not released by Stop")
	}

	close(block)
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
}

func TestWriterStartTwiceRunsOneConsumer(t *testing.T) {
	var calls atomic.Int64
	w := NewWriter(func(e Event, _ []byte) (Event, error) {
		calls.Add(1)
		return e, nil
	}, 8, nil)
	w.Start()
	w.Start()
	w.SubmitAsync(Event{}, nil)
	waitUntil(t, func() bool { return calls.Load() == 1 })
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type reasonLog struct {
	mu      sync.Mutex
	reasons []string
}

func (r *reasonLog) add(reason string) {
	r.mu.Lock()
	r.reasons = append(r.reasons, reason)
	r.mu.Unlock()
}

func (r *reasonLog) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reasons...)
}

func TestWriterReportsDrops(t *testing.T) {
	var reasons reasonLog
	addErr := errors.New("disk full")
	w := NewWriter(func(Event, []byte) (Event, error) { return Event{}, addErr }, 1,
		func(reason string, err error) {
			reasons.add(reason)
			if err == nil && reason == "commit failed" {
				t.Error("commit failed without an error")
			}
		})
	w.Start()
	w.SubmitAsync(Event{Lease: "a"}, nil)
	for i := 0; i < 200 && len(reasons.snapshot()) == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if got := reasons.snapshot(); len(got) == 0 || got[0] != "commit failed" {
		t.Fatalf("reasons = %v", got)
	}
	if w.Dropped() < 1 {
		t.Fatalf("dropped = %d", w.Dropped())
	}

	cold := NewWriter(func(Event, []byte) (Event, error) { return Event{}, nil }, 1,
		func(reason string, err error) { reasons.add(reason) })
	cold.SubmitAsync(Event{Lease: "a"}, nil)
	cold.SubmitAsync(Event{Lease: "a"}, nil)
	got := reasons.snapshot()
	if got[len(got)-1] != "queue full" {
		t.Fatalf("reasons = %v", got)
	}
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWriterCountsFailedAsyncCommit(t *testing.T) {
	w := NewWriter(func(Event, []byte) (Event, error) { return Event{}, errors.New("disk") }, 8, nil)
	w.Start()
	w.SubmitAsync(Event{}, nil)
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.Dropped() != 1 {
		t.Fatalf("Dropped = %d, want 1 for a failed async commit", w.Dropped())
	}
}
