package hooks

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
	files   *os.Root
}

func NewCapture(svc *Service, maxBody int64, concurrency int, fileRoot string) *Capture {
	if maxBody < 0 {
		maxBody = 0
	}
	var slots chan struct{}
	if concurrency > 0 {
		slots = make(chan struct{}, concurrency)
	}
	var files *os.Root
	if fileRoot != "" {
		root, err := os.OpenRoot(fileRoot)
		if err != nil {
			svc.log.Warn("hooks file root unavailable", zap.String("path", fileRoot), zap.Error(err))
		} else {
			files = root
		}
	}
	return &Capture{
		svc:     svc,
		maxBody: maxBody,
		slots:   slots,
		log:     svc.log,
		files:   files,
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
	plan := c.planResponse(r, resp, l.CORS, truncated)
	defer plan.close()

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
	file          string
	src           *os.File
	modTime       time.Time
	now           func() time.Time
}

func (p *plannedResponse) close() {
	if p.src != nil {
		p.src.Close()
	}
}

func (c *Capture) openResponseFile(name string) (*os.File, os.FileInfo, error) {
	if c.files == nil {
		return nil, nil, os.ErrNotExist
	}
	f, err := c.files.Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		f.Close()
		return nil, nil, os.ErrNotExist
	}
	return f, info, nil
}

func (c *Capture) planResponse(r *http.Request, resp Response, cors bool, truncated bool) *plannedResponse {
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
	if resp.File != "" {
		return c.planFileResponse(resp, h, cors)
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

func (c *Capture) planFileResponse(resp Response, h http.Header, cors bool) *plannedResponse {
	if h.Get("Content-Type") == "" {
		ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(resp.File)))
		if ct == "" {
			ct = "application/octet-stream"
		}
		h.Set("Content-Type", ct)
	}
	if cors {
		if h.Get("Access-Control-Allow-Origin") == "" {
			h.Set("Access-Control-Allow-Origin", "*")
		}
		addVaryOrigin(h)
	}
	p := &plannedResponse{
		status: http.StatusOK,
		header: h,
		file:   resp.File,
		delay:  time.Duration(resp.DelayMS) * time.Millisecond,
	}
	src, info, err := c.openResponseFile(resp.File)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			c.log.Warn("hooks file response unavailable", zap.String("path", resp.File), zap.Error(err))
		}
		const msg = "file not found\n"
		eh := make(http.Header)
		eh.Set("Content-Type", "text/plain; charset=utf-8")
		eh.Set("X-Content-Type-Options", "nosniff")
		if cors {
			eh.Set("Access-Control-Allow-Origin", "*")
			addVaryOrigin(eh)
		}
		return &plannedResponse{
			status:   http.StatusNotFound,
			header:   eh,
			body:     msg,
			fullBody: msg,
			size:     len(msg),
			file:     resp.File,
		}
	}
	p.src = src
	p.modTime = info.ModTime()
	p.size = int(info.Size())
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
	if p.src != nil {
		w = &idleDeadlineWriter{
			ResponseWriter: w,
			rc:             http.NewResponseController(w),
			idle:           65 * time.Second,
			now:            p.now,
		}
		http.ServeContent(w, r, filepath.Base(p.file), p.modTime, p.src)
		return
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
		File:      p.file,
	}
}

func bodyless(status int) bool {
	return (status >= 100 && status < 200) || status == http.StatusNoContent || status == http.StatusNotModified
}

type idleDeadlineWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
	now  func() time.Time
}

func (w *idleDeadlineWriter) Write(p []byte) (int, error) {
	now := w.now
	if now == nil {
		now = time.Now
	}
	_ = w.rc.SetWriteDeadline(now().Add(w.idle))
	return w.ResponseWriter.Write(p)
}

func (w *idleDeadlineWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
