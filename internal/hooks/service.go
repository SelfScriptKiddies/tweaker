package hooks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"go.uber.org/zap"
)

var ErrStoreUnavailable = errors.New("event store is unavailable")

type ProtoState struct {
	Enabled bool   `json:"enabled"`
	Addr    string `json:"addr"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

type Service struct {
	cfg      config.HooksConfig
	log      *zap.Logger
	store    *Store
	storeErr error
	writer   *Writer

	leaseMu sync.RWMutex
	leases  map[string]Lease

	now      func() time.Time
	dropWarn *warnLimiter

	protoMu sync.RWMutex
	protos  map[string]ProtoState

	stopCh       chan struct{}
	loopDone     chan struct{}
	shutdownOnce sync.Once
}

func NewService(cfg config.HooksConfig, log *zap.Logger) *Service {
	if log == nil {
		log = zap.NewNop()
	}
	s := &Service{
		cfg:      cfg,
		log:      log,
		leases:   make(map[string]Lease),
		now:      time.Now,
		dropWarn: newWarnLimiter(time.Minute),
		protos:   seedProtocols(cfg),
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0700); err != nil {
		s.setStoreErr(err)
		return s
	}
	store, err := OpenStore(cfg.DBPath)
	if err != nil {
		s.setStoreErr(err)
		return s
	}
	if _, err := store.EnsureLeases(time.Now().UTC()); err != nil {
		store.Close()
		s.setStoreErr(err)
		return s
	}
	s.store = store
	s.writer = NewWriter(store.AddEvent, 1024, s.warnDropped)
	s.writer.Start()
	s.purge()
	s.stopCh = make(chan struct{})
	s.loopDone = make(chan struct{})
	go s.purgeLoop()
	return s
}

func (s *Service) setStoreErr(err error) {
	s.storeErr = err
	s.log.Error("hooks event store unavailable", zap.Error(err))
}

func (s *Service) Config() config.HooksConfig {
	return s.cfg
}

func (s *Service) Store() *Store {
	return s.store
}

func (s *Service) StoreErr() error {
	return s.storeErr
}

func (s *Service) cacheLease(l Lease) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.leases == nil {
		return
	}
	s.leases[l.Label] = l
}

func (s *Service) CreateLease(label string) (Lease, error) {
	if s.store == nil {
		return Lease{}, ErrStoreUnavailable
	}
	label = NormalizeLabel(label)
	if label == "" {
		for i := 0; i < 8; i++ {
			candidate, err := RandomLabel()
			if err != nil {
				return Lease{}, err
			}
			if err := ValidateLabel(candidate, s.reservedLabels()...); err != nil {
				return Lease{}, err
			}
			l, err := s.store.CreateLease(candidate, time.Now().UTC())
			if errors.Is(err, ErrLeaseTaken) {
				continue
			}
			if err != nil {
				return Lease{}, err
			}
			s.cacheLease(l)
			return l, nil
		}
		return Lease{}, ErrLeaseTaken
	}
	if err := ValidateLabel(label, s.reservedLabels()...); err != nil {
		return Lease{}, err
	}
	l, err := s.store.CreateLease(label, time.Now().UTC())
	if err != nil {
		return Lease{}, err
	}
	s.cacheLease(l)
	return l, nil
}

func (s *Service) SaveLease(l Lease) (Lease, error) {
	if s.store == nil {
		return Lease{}, ErrStoreUnavailable
	}
	if err := l.Validate(); err != nil {
		return Lease{}, err
	}
	saved, err := s.store.SaveLease(l)
	if err != nil {
		return Lease{}, err
	}
	s.cacheLease(saved)
	return saved, nil
}

func (s *Service) DeleteLease(label string) error {
	if s.store == nil {
		return ErrStoreUnavailable
	}
	label = NormalizeLabel(label)
	err := s.store.DeleteLease(label)
	s.leaseMu.Lock()
	delete(s.leases, label)
	s.leaseMu.Unlock()
	return err
}

func (s *Service) SaveZone(z Zone) (Zone, error) {
	if s.store == nil {
		return Zone{}, ErrStoreUnavailable
	}
	if err := z.Validate(); err != nil {
		return Zone{}, err
	}
	return s.store.SaveZone(z)
}

func (s *Service) Lease(label string) (Lease, error) {
	if s.store == nil {
		return Lease{}, ErrStoreUnavailable
	}
	label = NormalizeLabel(label)
	s.leaseMu.RLock()
	l, ok := s.leases[label]
	s.leaseMu.RUnlock()
	if ok {
		return l, nil
	}
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if l, ok := s.leases[label]; ok {
		return l, nil
	}
	l, err := s.store.GetLease(label)
	if err != nil {
		return Lease{}, err
	}
	if s.leases != nil {
		s.leases[l.Label] = l
	}
	return l, nil
}

func (s *Service) LookupLease(label string) (Lease, bool) {
	l, err := s.Lease(label)
	if err != nil {
		return Lease{}, false
	}
	return l, true
}

func (s *Service) Zone() (Zone, error) {
	if s.store == nil {
		return Zone{}, ErrStoreUnavailable
	}
	return s.store.GetZone()
}

type warnLimiter struct {
	mu      sync.Mutex
	every   time.Duration
	last    time.Time
	started bool
}

func newWarnLimiter(every time.Duration) *warnLimiter {
	return &warnLimiter{every: every}
}

func (l *warnLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started && now.Sub(l.last) < l.every {
		return false
	}
	l.last = now
	l.started = true
	return true
}

func (s *Service) warnDropped(reason string, err error) {
	if s.dropWarn == nil || !s.dropWarn.allow(s.now()) {
		return
	}
	s.log.Warn("hooks event dropped", zap.String("reason", reason), zap.Error(err))
}

func (s *Service) Record(ctx context.Context, e Event, body []byte) (Event, error) {
	if s.store == nil {
		return Event{}, ErrStoreUnavailable
	}
	return s.writer.Submit(ctx, e, body)
}

func (s *Service) RecordAsync(e Event, body []byte) bool {
	if s.store == nil {
		return false
	}
	return s.writer.SubmitAsync(e, body)
}

func (s *Service) Dropped() int64 {
	if s.writer == nil {
		return 0
	}
	return s.writer.Dropped()
}

func (s *Service) SetProto(name string, st ProtoState) {
	s.protoMu.Lock()
	s.protos[name] = st
	s.protoMu.Unlock()
}

func (s *Service) Proto(name string) ProtoState {
	s.protoMu.RLock()
	defer s.protoMu.RUnlock()
	return s.protos[name]
}

func (s *Service) Protocols() map[string]ProtoState {
	s.protoMu.RLock()
	defer s.protoMu.RUnlock()
	out := make(map[string]ProtoState, len(s.protos))
	for name, st := range s.protos {
		out[name] = st
	}
	return out
}

func (s *Service) Shutdown(ctx context.Context) {
	s.shutdownOnce.Do(func() {
		if s.stopCh != nil {
			close(s.stopCh)
			select {
			case <-s.loopDone:
			case <-ctx.Done():
				s.log.Warn("hooks purge loop did not stop before the shutdown deadline")
			}
		}
		if s.writer != nil {
			if err := s.writer.Stop(ctx); err != nil {
				s.log.Error("hooks event writer stop failed", zap.Error(err))
			}
		}
		if s.store != nil {
			if err := s.store.Close(); err != nil {
				s.log.Error("hooks event store close failed", zap.Error(err))
			}
		}
	})
}

func (s *Service) purge() {
	if s.store == nil {
		return
	}
	retention := time.Duration(s.cfg.RetentionHours) * time.Hour
	removed, err := s.store.Purge(time.Now().UTC(), retention, s.cfg.MaxStoreBytes)
	if err != nil {
		s.log.Error("hooks event purge failed", zap.Error(err))
		return
	}
	if removed > 0 {
		s.log.Debug("hooks events purged", zap.Int("removed", removed))
	}
}

func (s *Service) purgeLoop() {
	defer close(s.loopDone)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.purge()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Service) reservedLabels() []string {
	var reserved []string
	if first := firstLabel(s.cfg.ManagementHost); first != "" {
		reserved = append(reserved, first)
	}
	for _, ns := range s.cfg.NS {
		if first := firstLabel(ns); first != "" {
			reserved = append(reserved, first)
		}
	}
	return reserved
}

func firstLabel(host string) string {
	if i := strings.IndexByte(host, '.'); i >= 0 {
		return host[:i]
	}
	return host
}

func seedProtocols(cfg config.HooksConfig) map[string]ProtoState {
	return map[string]ProtoState{
		"http":  {Enabled: true, Addr: cfg.HTTPAddr, Status: "down"},
		"https": {Enabled: cfg.TLSCert != "", Addr: cfg.HTTPSAddr, Status: "down"},
		"dns":   {Enabled: cfg.DNSAddr != "", Addr: cfg.DNSAddr, Status: "down"},
		"smtp":  {Enabled: cfg.SMTPAddr != "", Addr: cfg.SMTPAddr, Status: "down"},
	}
}
