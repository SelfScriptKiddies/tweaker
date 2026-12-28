package webserver

import (
	"net/http"
	"testing"
	"time"
)

func TestServeStopsWhenStopClosed(t *testing.T) {
	s, err := New("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- s.Serve(stop) }()

	resp, err := http.Get("http://" + s.Addr().String() + "/")
	if err != nil {
		t.Fatalf("request before stop: %v", err)
	}
	resp.Body.Close()

	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after stop")
	}
	if _, err := http.Get("http://" + s.Addr().String() + "/"); err == nil {
		t.Fatal("server still answering after stop")
	}
}

func TestNewReportsBindError(t *testing.T) {
	a, err := New("127.0.0.1:0", http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	if _, err := New(a.Addr().String(), http.NotFoundHandler()); err == nil {
		t.Fatal("second bind on the same address succeeded")
	}
}
