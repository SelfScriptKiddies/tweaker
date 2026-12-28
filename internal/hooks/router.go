package hooks

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
)

type leaseContextKey struct{}

func contextWithLease(ctx context.Context, l Lease) context.Context {
	return context.WithValue(ctx, leaseContextKey{}, l)
}

func LeaseFromContext(ctx context.Context) (Lease, bool) {
	l, ok := ctx.Value(leaseContextKey{}).(Lease)
	return l, ok
}

type HostRouter struct {
	Domain         string
	ManagementHost string
	Management     http.Handler
	Capture        http.Handler
	Lookup         func(label string) (Lease, bool)
	tlsUp          atomic.Bool
}

func (h *HostRouter) SetTLSUp(v bool) {
	h.tlsUp.Store(v)
}

func (h *HostRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, ok := normalizeHost(r.Host)
	if !ok {
		notFound(w)
		return
	}
	if mgmt, ok := normalizeHost(h.ManagementHost); ok && host == mgmt {
		if r.TLS == nil && h.tlsUp.Load() {
			w.Header().Set("Location", "https://"+r.Host+r.URL.RequestURI())
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		h.Management.ServeHTTP(w, r)
		return
	}
	domain, ok := normalizeHost(h.Domain)
	if !ok {
		notFound(w)
		return
	}
	suffix := "." + domain
	if strings.HasSuffix(host, suffix) && h.Lookup != nil {
		label := strings.TrimSuffix(host, suffix)
		if label != "" && !strings.Contains(label, ".") {
			if lease, ok := h.Lookup(label); ok {
				h.Capture.ServeHTTP(w, r.WithContext(contextWithLease(r.Context(), lease)))
				return
			}
		}
	}
	notFound(w)
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte("not found\n"))
}

func normalizeHost(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	} else if strings.Contains(raw, ":") {
		return "", false
	}
	host = strings.ToLower(host)
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return "", false
	}
	return host, true
}
