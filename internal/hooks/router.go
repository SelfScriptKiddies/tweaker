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
	HTTPSPort      string
	Management     http.Handler
	Capture        http.Handler
	Lookup         func(label string) (Lease, bool)
	Unavailable    func() bool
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
			target := "https://" + mgmt
			if h.HTTPSPort != "" && h.HTTPSPort != "443" {
				target += ":" + h.HTTPSPort
			}
			w.Header().Set("Location", target+r.URL.RequestURI())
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
	label := ""
	if strings.HasSuffix(host, suffix) {
		label = strings.TrimSuffix(host, suffix)
		if strings.Contains(label, ".") {
			label = ""
		}
	}
	if label != "" {
		if h.Unavailable != nil && h.Unavailable() {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		if h.Lookup != nil {
			if lease, ok := h.Lookup(label); ok {
				h.Capture.ServeHTTP(w, r.WithContext(contextWithLease(r.Context(), lease)))
				return
			}
		}
	}
	notFound(w)
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "not found", http.StatusNotFound)
}

func normalizeHost(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, "[") {
		host, _, err := net.SplitHostPort(raw)
		if err != nil {
			if !strings.HasSuffix(raw, "]") {
				return "", false
			}
			host = raw[1 : len(raw)-1]
		}
		if net.ParseIP(host) == nil || !strings.Contains(host, ":") {
			return "", false
		}
		return strings.ToLower(host), true
	}
	if strings.ContainsAny(raw, "[]") {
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
