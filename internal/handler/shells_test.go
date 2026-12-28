package handler

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"
)

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name, host, origin string
		tls                bool
		want               bool
	}{
		{name: "same", host: "tweaker.hooks.example.com", origin: "https://tweaker.hooks.example.com", tls: true, want: true},
		{name: "same with port", host: "10.0.0.5:8080", origin: "http://10.0.0.5:8080", want: true},
		{name: "missing", host: "10.0.0.5:8080", want: false},
		{name: "foreign", host: "10.0.0.5:8080", origin: "http://evil.example", want: false},
		{name: "null", host: "10.0.0.5:8080", origin: "null", want: false},
		{name: "scheme mismatch", host: "tweaker.hooks.example.com", origin: "http://tweaker.hooks.example.com", tls: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/ws/shell/1", nil)
			r.Host = tc.host
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := sameOrigin(r); got != tc.want {
				t.Fatalf("sameOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestShellManagerUsesOriginCheck(t *testing.T) {
	sm := NewShellManager(zap.NewNop())
	r := httptest.NewRequest(http.MethodGet, "/ws/shell/1", nil)
	r.Header.Set("Origin", "http://evil.example")

	if sm.upgrader.CheckOrigin(r) {
		t.Fatal("upgrader accepted a foreign origin")
	}
}
