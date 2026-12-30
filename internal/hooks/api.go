package hooks

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"unicode/utf8"

	"go.uber.org/zap"
)

const maxInlineBody = 64 << 10
const maxDetailText = 64 << 10

type StoreState struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type Limits struct {
	MaxBodyBytes    int64 `json:"max_body_bytes"`
	MaxMessageBytes int64 `json:"max_message_bytes"`
	MaxStoreBytes   int64 `json:"max_store_bytes"`
	SMTPSessions    int   `json:"smtp_sessions"`
}

type Usage struct {
	Events  int64 `json:"events"`
	Bytes   int64 `json:"bytes"`
	Dropped int64 `json:"dropped"`
}

type Status struct {
	Enabled        bool                  `json:"enabled"`
	Domain         string                `json:"domain"`
	ManagementHost string                `json:"management_host"`
	PublicIP       string                `json:"public_ip"`
	TLS            bool                  `json:"tls"`
	Protocols      map[string]ProtoState `json:"protocols"`
	Store          StoreState            `json:"store"`
	RetentionHours int                   `json:"retention_hours"`
	Limits         Limits                `json:"limits"`
	Usage          Usage                 `json:"usage"`
}

type Addresses struct {
	URL  string `json:"url"`
	DNS  string `json:"dns"`
	Mail string `json:"mail"`
}

type LeaseView struct {
	Lease
	Addresses Addresses `json:"addresses"`
}

type BodyInfo struct {
	Encoding string `json:"encoding"`
	Data     string `json:"data"`
	Omitted  bool   `json:"omitted"`
}

type EventDetail struct {
	Event
	Body       *BodyInfo      `json:"body,omitempty"`
	Parsed     *ParsedMessage `json:"parsed,omitempty"`
	ParseError string         `json:"parse_error,omitempty"`
}

func RegisterDisabled(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hooks/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Enabled bool `json:"enabled"`
		}{Enabled: false})
	})
}

func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hooks/status", s.handleStatus)
	mux.HandleFunc("GET /api/hooks/leases", s.handleListLeases)
	mux.HandleFunc("POST /api/hooks/leases", s.handleCreateLease)
	mux.HandleFunc("GET /api/hooks/leases/{label}", s.handleGetLease)
	mux.HandleFunc("PUT /api/hooks/leases/{label}", s.handlePutLease)
	mux.HandleFunc("DELETE /api/hooks/leases/{label}", s.handleDeleteLease)
	mux.HandleFunc("GET /api/hooks/zone", s.handleGetZone)
	mux.HandleFunc("PUT /api/hooks/zone", s.handlePutZone)
	mux.HandleFunc("GET /api/hooks/events", s.handleListEvents)
	mux.HandleFunc("DELETE /api/hooks/events", s.handleClearEvents)
	mux.HandleFunc("GET /api/hooks/events/{id}", s.handleGetEvent)
	mux.HandleFunc("DELETE /api/hooks/events/{id}", s.handleDeleteEvent)
	mux.HandleFunc("GET /api/hooks/events/{id}/raw", s.handleEventRaw)
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg
	st := Status{
		Enabled:        cfg.Enabled,
		Domain:         cfg.Domain,
		ManagementHost: cfg.ManagementHost,
		PublicIP:       cfg.PublicIP,
		TLS:            cfg.TLSCert != "",
		Protocols:      s.Protocols(),
		RetentionHours: cfg.RetentionHours,
		Limits: Limits{
			MaxBodyBytes:    cfg.MaxBodyBytes,
			MaxMessageBytes: cfg.MaxMessageBytes,
			MaxStoreBytes:   cfg.MaxStoreBytes,
			SMTPSessions:    cfg.SMTPSessions,
		},
		Usage: Usage{Dropped: s.Dropped()},
	}
	if s.store == nil {
		st.Store = StoreState{Status: "failed"}
		if s.storeErr != nil {
			st.Store.Error = s.storeErr.Error()
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	events, bytes, err := s.store.Usage()
	if err != nil {
		st.Store = StoreState{Status: "failed", Error: err.Error()}
		writeJSON(w, http.StatusOK, st)
		return
	}
	st.Store = StoreState{Status: "ok"}
	st.Usage.Events = events
	st.Usage.Bytes = bytes
	writeJSON(w, http.StatusOK, st)
}

func (s *Service) handleListLeases(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	leases, err := store.ListLeases()
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	sort.Slice(leases, func(i, j int) bool { return leases[i].Label < leases[j].Label })
	writeJSON(w, http.StatusOK, struct {
		Leases []Lease `json:"leases"`
	}{Leases: leases})
}

func (s *Service) handleCreateLease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.storeOr503(w); !ok {
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	l, err := s.CreateLease(req.Label)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.leaseView(l))
}

func (s *Service) handleGetLease(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	l, err := store.GetLease(NormalizeLabel(r.PathValue("label")))
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.leaseView(l))
}

func (s *Service) handlePutLease(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	cur, err := store.GetLease(NormalizeLabel(r.PathValue("label")))
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	var req struct {
		Revision uint64   `json:"revision"`
		CORS     bool     `json:"cors"`
		Default  Response `json:"default"`
		Routes   []Route  `json:"routes"`
		TXT      []string `json:"txt"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Revision != cur.Revision {
		writeAPIError(w, http.StatusConflict, "stale revision")
		return
	}
	l := cur
	l.Revision = req.Revision
	l.CORS = req.CORS
	l.Default = req.Default
	l.Routes = req.Routes
	l.TXT = req.TXT
	saved, err := s.SaveLease(l)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.leaseView(saved))
}

func (s *Service) handleDeleteLease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.storeOr503(w); !ok {
		return
	}
	if err := s.DeleteLease(r.PathValue("label")); err != nil {
		s.apiError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleGetZone(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	z, err := store.GetZone()
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, z)
}

func (s *Service) handlePutZone(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.storeOr503(w); !ok {
		return
	}
	var z Zone
	if !decodeJSON(w, r, &z) {
		return
	}
	saved, err := s.SaveZone(z)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Service) handleListEvents(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	q, ok := parseEventQuery(w, r)
	if !ok {
		return
	}
	limit := q.Limit
	q.Limit = limit + 1
	events, err := store.ListEvents(q)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	hasMore := len(events) > limit
	if hasMore {
		events = events[:limit]
	}
	summaries := make([]EventSummary, 0, len(events))
	for _, e := range events {
		summaries = append(summaries, e.Summary())
	}
	writeJSON(w, http.StatusOK, struct {
		Events  []EventSummary `json:"events"`
		HasMore bool           `json:"has_more"`
	}{Events: summaries, HasMore: hasMore})
}

func parseEventQuery(w http.ResponseWriter, r *http.Request) (EventQuery, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid query")
		return EventQuery{}, false
	}
	q := EventQuery{Lease: NormalizeLabel(values.Get("lease")), Limit: 100}
	if proto := values.Get("proto"); proto != "" {
		switch proto {
		case ProtoHTTP, ProtoDNS, ProtoSMTP:
			q.Proto = proto
		default:
			writeAPIError(w, http.StatusBadRequest, "invalid proto")
			return q, false
		}
	}
	if raw := values.Get("after"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid after")
			return q, false
		}
		q.After = n
	}
	if raw := values.Get("before"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid before")
			return q, false
		}
		q.Before = n
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			writeAPIError(w, http.StatusBadRequest, "limit must be between 1 and 500")
			return q, false
		}
		q.Limit = n
	}
	return q, true
}

func (s *Service) handleGetEvent(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	id, ok := parseEventID(w, r)
	if !ok {
		return
	}
	e, body, err := store.GetEvent(id)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	detail := EventDetail{Event: e}
	if e.Proto != ProtoDNS {
		detail.Body = bodyInfo(body)
	}
	if e.Proto == ProtoSMTP && len(body) > 0 {
		parsed, err := parseMessage(body, maxDetailText)
		if parsed != nil {
			detail.Parsed = parsed
		}
		if err != nil {
			detail.ParseError = truncateRunes(err.Error(), 300)
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Service) handleDeleteEvent(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	id, ok := parseEventID(w, r)
	if !ok {
		return
	}
	if err := store.DeleteEvent(id); err != nil {
		s.apiError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleClearEvents(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid query")
		return
	}
	lease := NormalizeLabel(values.Get("lease"))
	if lease == "" {
		writeAPIError(w, http.StatusBadRequest, "lease is required")
		return
	}
	deleted, err := store.ClearEvents(lease)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Deleted int `json:"deleted"`
	}{Deleted: deleted})
}

func (s *Service) handleEventRaw(w http.ResponseWriter, r *http.Request) {
	store, ok := s.storeOr503(w)
	if !ok {
		return
	}
	id, ok := parseEventID(w, r)
	if !ok {
		return
	}
	e, body, err := store.GetEvent(id)
	if err != nil {
		s.apiError(w, r, err)
		return
	}
	if e.Proto == ProtoDNS {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	contentType := "application/octet-stream"
	filename := "event-" + strconv.FormatUint(e.ID, 10) + ".body"
	if e.Proto == ProtoSMTP {
		contentType = "message/rfc822"
		filename = "event-" + strconv.FormatUint(e.ID, 10) + ".eml"
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func parseEventID(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid event id")
		return 0, false
	}
	return id, true
}

func bodyInfo(body []byte) *BodyInfo {
	info := &BodyInfo{}
	if utf8.Valid(body) && bytes.IndexByte(body, 0) < 0 {
		info.Encoding = "utf8"
	} else {
		info.Encoding = "base64"
	}
	if len(body) > maxInlineBody {
		info.Omitted = true
		return info
	}
	if info.Encoding == "utf8" {
		info.Data = string(body)
	} else {
		info.Data = base64.StdEncoding.EncodeToString(body)
	}
	return info
}

func (s *Service) leaseView(l Lease) LeaseView {
	scheme := "http"
	if s.cfg.TLSCert != "" {
		scheme = "https"
	}
	host := l.Label + "." + s.cfg.Domain
	return LeaseView{
		Lease: l,
		Addresses: Addresses{
			URL:  scheme + "://" + host,
			DNS:  host,
			Mail: "inbox@" + l.Label + "." + s.cfg.Domain,
		},
	}
}

func (s *Service) storeOr503(w http.ResponseWriter) (*Store, bool) {
	if s.store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "event store is unavailable")
		return nil, false
	}
	return s.store, true
}

func (s *Service) apiError(w http.ResponseWriter, r *http.Request, err error) {
	var ve ValidationErrors
	switch {
	case errors.Is(err, ErrStoreUnavailable):
		writeAPIError(w, http.StatusServiceUnavailable, "event store is unavailable")
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			Error  string           `json:"error"`
			Fields ValidationErrors `json:"fields"`
		}{Error: "validation failed", Fields: ve})
	case errors.Is(err, ErrLeaseTaken):
		writeAPIError(w, http.StatusConflict, "lease is taken")
	case errors.Is(err, ErrStaleRevision):
		writeAPIError(w, http.StatusConflict, "stale revision")
	case errors.Is(err, ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "not found")
	default:
		s.log.Warn("hooks api request failed",
			zap.String("method", r.Method),
			zap.String("path", r.URL.Path),
			zap.Error(err))
		writeAPIError(w, http.StatusInternalServerError, "internal error")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength != 0 {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeAPIError(w, http.StatusBadRequest, "content type must be application/json")
			return false
		}
	}
	body := r.Body
	if body == nil {
		body = http.NoBody
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
