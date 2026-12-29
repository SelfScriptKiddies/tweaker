package hooks

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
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
	if maxBody < 0 {
		maxBody = 0
	}
	var slots chan struct{}
	if concurrency > 0 {
		slots = make(chan struct{}, concurrency)
	}
	return &Capture{
		svc:     svc,
		maxBody: maxBody,
		slots:   slots,
		log:     svc.log,
	}
}

func (c *Capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l, ok := LeaseFromContext(r.Context())
	if !ok {
		notFound(w)
		return
	}
	if c.slots != nil {
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		default:
			writeError(w, http.StatusServiceUnavailable, "service unavailable", l.CORS)
			return
		}
	}

	rc := http.NewResponseController(w)
	now := time.Now()
	if err := rc.SetReadDeadline(now.Add(60 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		c.log.Warn("hooks capture set read deadline failed", zap.Error(err))
	}
	if err := rc.SetWriteDeadline(now.Add(65 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		c.log.Warn("hooks capture set write deadline failed", zap.Error(err))
	}

	var body []byte
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, c.maxBody+1))
		if err != nil {
			var maxErr *http.MaxBytesError
			if !errors.As(err, &maxErr) {
				writeError(w, http.StatusBadRequest, "bad request", l.CORS)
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
	plan := planResponse(r, resp, l.CORS, truncated)

	e := Event{
		Lease: l.Label,
		Proto: ProtoHTTP,
		Peer:  r.RemoteAddr,
		HTTP: &HTTPEvent{
			HTTPSummary: HTTPSummary{
				Method:    r.Method,
				Target:    r.URL.RequestURI(),
				Status:    plan.status,
				Route:     route,
				Size:      len(body),
				Truncated: truncated,
			},
			Path:        r.URL.Path,
			Query:       queryPairs(r.URL.RawQuery),
			Headers:     sortedPairs(r.Header),
			HTTPVersion: r.Proto,
			TLS:         tlsVersionName(r.TLS),
			ContentType: r.Header.Get("Content-Type"),
			Response:    plan.snapshot(),
		},
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	if _, err := c.svc.Record(ctx, e, body); err != nil {
		c.log.Error("hooks capture record failed", zap.Error(err))
		writeError(w, http.StatusServiceUnavailable, "service unavailable", l.CORS)
		return
	}
	plan.write(r.Context(), w, r)
}

func selectResponse(l Lease, escapedPath string) (Response, string) {
	for _, rt := range l.Routes {
		if rt.Path == escapedPath {
			return rt.Response, rt.Path
		}
	}
	return l.Default, "default"
}

func isPreflight(r *http.Request, cors bool) bool {
	return cors && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
}

func sortedPairs(m map[string][]string) []Pair {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	var pairs []Pair
	for _, name := range names {
		for _, value := range m[name] {
			pairs = append(pairs, Pair{Name: name, Value: value})
		}
	}
	return pairs
}

func queryPairs(raw string) []Pair {
	var pairs []Pair
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		name, err := url.QueryUnescape(key)
		if err != nil {
			continue
		}
		val, err := url.QueryUnescape(value)
		if err != nil {
			continue
		}
		pairs = append(pairs, Pair{Name: name, Value: val})
	}
	return pairs
}

func addVaryOrigin(h http.Header) {
	for _, value := range h.Values("Vary") {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "origin") {
				return
			}
		}
	}
	h.Add("Vary", "Origin")
}

func tlsVersionName(state *tls.ConnectionState) string {
	if state == nil {
		return ""
	}
	return tls.VersionName(state.Version)
}

func writeError(w http.ResponseWriter, status int, message string, cors bool) {
	if cors {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Add("Vary", "Origin")
	}
	http.Error(w, message, status)
}

const respBodyCap = 4096

type plannedResponse struct {
	status        int
	header        http.Header
	body          string
	fullBody      string
	size          int
	bodyTruncated bool
	delay         time.Duration
}

func planResponse(r *http.Request, resp Response, cors bool, truncated bool) *plannedResponse {
	if isPreflight(r, cors) {
		h := make(http.Header)
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", r.Header.Get("Access-Control-Request-Method"))
		allowHeaders := r.Header.Get("Access-Control-Request-Headers")
		if allowHeaders == "" {
			allowHeaders = "*"
		}
		h.Set("Access-Control-Allow-Headers", allowHeaders)
		h.Set("Access-Control-Max-Age", "600")
		addVaryOrigin(h)
		return &plannedResponse{status: http.StatusNoContent, header: h}
	}
	if truncated {
		const msg = "request body too large\n"
		h := make(http.Header)
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		if cors {
			h.Set("Access-Control-Allow-Origin", "*")
			addVaryOrigin(h)
		}
		return &plannedResponse{
			status:   http.StatusRequestEntityTooLarge,
			header:   h,
			body:     msg,
			fullBody: msg,
			size:     len(msg),
		}
	}
	h := make(http.Header)
	for _, hd := range resp.Headers {
		h.Set(hd.Name, hd.Value)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	if cors {
		if h.Get("Access-Control-Allow-Origin") == "" {
			h.Set("Access-Control-Allow-Origin", "*")
		}
		addVaryOrigin(h)
	}
	p := &plannedResponse{
		status:   resp.Status,
		header:   h,
		fullBody: resp.Body,
		size:     len(resp.Body),
		delay:    time.Duration(resp.DelayMS) * time.Millisecond,
	}
	if len(resp.Body) > respBodyCap {
		p.body = resp.Body[:respBodyCap]
		p.bodyTruncated = true
	} else {
		p.body = resp.Body
	}
	return p
}

func (p *plannedResponse) write(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if p.delay > 0 {
		timer := time.NewTimer(p.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return
		}
	}
	h := w.Header()
	for name, values := range p.header {
		h[name] = append([]string(nil), values...)
	}
	w.WriteHeader(p.status)
	if r.Method == http.MethodHead || bodyless(p.status) {
		return
	}
	_, _ = io.WriteString(w, p.fullBody)
}

func (p *plannedResponse) snapshot() *HTTPResponse {
	return &HTTPResponse{
		Status:    p.status,
		Headers:   sortedPairs(p.header),
		Size:      p.size,
		Body:      p.body,
		Truncated: p.bodyTruncated,
	}
}

func bodyless(status int) bool {
	return (status >= 100 && status < 200) || status == http.StatusNoContent || status == http.StatusNotModified
}
