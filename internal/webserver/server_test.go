package webserver

import (
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/testutil"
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

func TestNewSetsServerLimits(t *testing.T) {
	s, err := New("127.0.0.1:0", http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if s.srv.ReadHeaderTimeout != 10*time.Second || s.srv.IdleTimeout != 120*time.Second || s.srv.MaxHeaderBytes != 64<<10 || s.TLSHandshakeTimeout != 10*time.Second {
		t.Fatalf("limits = %v %v %v %v", s.srv.ReadHeaderTimeout, s.srv.IdleTimeout, s.srv.MaxHeaderBytes, s.TLSHandshakeTimeout)
	}
	if s.srv.ReadTimeout != 0 || s.srv.WriteTimeout != 0 {
		t.Fatalf("a read or write deadline is set: %v %v", s.srv.ReadTimeout, s.srv.WriteTimeout)
	}
}

func TestServeLetsInflightFinishInsideGrace(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	s, err := New("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.Write([]byte("done"))
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.grace = 5 * time.Second
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- s.Serve(stop) }()

	type result struct {
		status int
		body   string
		err    error
	}
	res := make(chan result, 1)
	go func() {
		resp, err := http.Get("http://" + s.Addr().String() + "/")
		if err != nil {
			res <- result{err: err}
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		res <- result{status: resp.StatusCode, body: string(body)}
	}()

	<-started
	close(stop)
	close(release)

	var r result
	select {
	case r = <-res:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight request did not finish")
	}
	if r.err != nil || r.status != 200 || r.body != "done" {
		t.Fatalf("in-flight request = %+v", r)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestServeClosesConnectionsWhenGraceExpires(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	s, err := New("127.0.0.1:0", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		started <- struct{}{}
		<-block
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.grace = 100 * time.Millisecond
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- s.Serve(stop) }()

	clientEnded := make(chan struct{})
	go func() {
		defer close(clientEnded)
		resp, err := http.Get("http://" + s.Addr().String() + "/")
		if err == nil {
			resp.Body.Close()
		}
	}()
	<-started
	close(stop)

	select {
	case err := <-done:
		if !errors.Is(err, ErrStopTimedOut) {
			t.Fatalf("Serve returned %v, want ErrStopTimedOut", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the grace expired")
	}
	select {
	case <-clientEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight connection stayed open after Serve returned")
	}
	close(block)
}

func TestServeTLS(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := testutil.WriteSelfSignedCert(t, dir, "localhost")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("secure")) }),
		WithTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	done := make(chan error, 1)
	go func() { done <- s.Serve(make(chan struct{})) }()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Get("https://" + s.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "secure" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	s.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the listener closed")
	}
}
