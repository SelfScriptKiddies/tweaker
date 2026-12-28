package hooks

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

var (
	ErrWriterFull   = errors.New("event writer queue is full")
	ErrWriterClosed = errors.New("event writer is stopped")
)

type AddFunc func(Event, []byte) (Event, error)

type writeItem struct {
	event Event
	body  []byte
	res   chan writeResult
}

type writeResult struct {
	event Event
	err   error
}

type Writer struct {
	add     AddFunc
	queue   chan writeItem
	dropped atomic.Int64
	mu      sync.RWMutex
	closed  bool
	done    chan struct{}
}

func NewWriter(add AddFunc, queueSize int) *Writer {
	return &Writer{
		add:   add,
		queue: make(chan writeItem, queueSize),
		done:  make(chan struct{}),
	}
}

func (w *Writer) Start() {
	go func() {
		defer close(w.done)
		for item := range w.queue {
			e, err := w.add(item.event, item.body)
			if item.res != nil {
				// Buffer of 1 keeps the writer unblocked when a caller gave up.
				item.res <- writeResult{event: e, err: err}
			}
		}
	}()
}

func (w *Writer) Stop(ctx context.Context) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	close(w.queue)
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Writer) Submit(ctx context.Context, e Event, body []byte) (Event, error) {
	item := writeItem{event: e, body: body, res: make(chan writeResult, 1)}
	if err := w.enqueue(ctx, item); err != nil {
		return Event{}, err
	}
	select {
	case res := <-item.res:
		return res.event, res.err
	case <-ctx.Done():
		return Event{}, ctx.Err()
	}
}

func (w *Writer) enqueue(ctx context.Context, item writeItem) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return ErrWriterClosed
	}
	select {
	case w.queue <- item:
		return nil
	case <-ctx.Done():
		return ErrWriterFull
	}
}

func (w *Writer) SubmitAsync(e Event, body []byte) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		w.dropped.Add(1)
		return false
	}
	select {
	case w.queue <- writeItem{event: e, body: body}:
		return true
	default:
		w.dropped.Add(1)
		return false
	}
}

func (w *Writer) Dropped() int64 {
	return w.dropped.Load()
}
