package hooks

import (
	"context"
	"errors"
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
	}, 8)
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
	}, 1)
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
	}, 8)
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
