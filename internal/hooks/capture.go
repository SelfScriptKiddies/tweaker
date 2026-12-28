package hooks

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"time"

	"go.uber.org/zap"
)

type Capture struct {
	svc     *Service
	maxBody int64
	slots   chan struct{}
	log     *zap.Logger
}

func NewCapture(svc *Service, maxBody int64, concurrency int) *Capture {
	return &Capture{
		svc:     svc,
		maxBody: maxBody,
		slots:   make(chan struct{}, concurrency),
		log:     svc.log,
	}
}

func (c *Capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l, ok := LeaseFromContext(r.Context())
	if !ok {
		notFound(w)
		return
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	rc := http.NewResponseController(w)
	now := time.Now()
	_ = rc.SetReadDeadline(now.Add(60 * time.Second))
	_ = rc.SetWriteDeadline(now.Add(65 * time.Second))

	var body []byte
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, c.maxBody+1))
		if err != nil {
			var maxErr *http.MaxBytesError
			if !errors.As(err, &maxErr) {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
		}
		body = raw
	}
	truncated := int64(len(body)) > c.maxBody
	if truncated {
		body = body[:c.maxBody]
	}

	resp, route := selectResponse(l, r.URL.EscapedPath())
	status := resp.Status
	if truncated {
		status = http.StatusRequestEntityTooLarge
	}

	e := Event{
		Lease: l.Label,
		Proto: ProtoHTTP,
		Peer:  r.RemoteAddr,
		HTTP: &HTTPEvent{
			HTTPSummary: HTTPSummary{
				Method:    r.Method,
				Target:    r.URL.RequestURI(),
				Status:    status,
				Route:     route,
				Size:      len(body),
				Truncated: truncated,
			},
			Path:        r.URL.Path,
			Query:       queryPairs(r.URL.Query()),
			Headers:     headerPairs(r.Header),
			HTTPVersion: r.Proto,
			TLS:         tlsVersionName(r.TLS),
			ContentType: r.Header.Get("Content-Type"),
		},
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if _, err := c.svc.Record(ctx, e, body); err != nil {
		c.log.Error("hooks capture record failed", zap.Error(err))
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	if truncated {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = io.WriteString(w, "request body too large")
		return
	}
	writeResponse(r.Context(), w, r, resp, l.CORS)
}

func selectResponse(l Lease, escapedPath string) (Response, string) {
	for _, rt := range l.Routes {
		if rt.Path == escapedPath {
			return rt.Response, rt.Path
		}
	}
	return l.Default, "default"
}

func queryPairs(q url.Values) []Pair {
	names := make([]string, 0, len(q))
	for name := range q {
		names = append(names, name)
	}
	sort.Strings(names)
	var pairs []Pair
	for _, name := range names {
		for _, value := range q[name] {
			pairs = append(pairs, Pair{Name: name, Value: value})
		}
	}
	return pairs
}

func headerPairs(h http.Header) []Pair {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	var pairs []Pair
	for _, name := range names {
		for _, value := range h[name] {
			pairs = append(pairs, Pair{Name: name, Value: value})
		}
	}
	return pairs
}

func tlsVersionName(state *tls.ConnectionState) string {
	if state == nil {
		return ""
	}
	return tls.VersionName(state.Version)
}

func writeResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, resp Response, cors bool) {
	if cors && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", r.Header.Get("Access-Control-Request-Method"))
		allowHeaders := r.Header.Get("Access-Control-Request-Headers")
		if allowHeaders == "" {
			allowHeaders = "*"
		}
		h.Set("Access-Control-Allow-Headers", allowHeaders)
		h.Set("Access-Control-Max-Age", "600")
		h.Set("Vary", "Origin")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if resp.DelayMS > 0 {
		timer := time.NewTimer(time.Duration(resp.DelayMS) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return
		}
	}
	h := w.Header()
	for _, hd := range resp.Headers {
		h.Set(hd.Name, hd.Value)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	if cors && h.Get("Access-Control-Allow-Origin") == "" {
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Vary", "Origin")
	}
	w.WriteHeader(resp.Status)
	if r.Method == http.MethodHead || bodyless(resp.Status) {
		return
	}
	_, _ = io.WriteString(w, resp.Body)
}

func bodyless(status int) bool {
	return (status >= 100 && status < 200) || status == http.StatusNoContent || status == http.StatusNotModified
}
