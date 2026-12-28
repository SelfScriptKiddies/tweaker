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
	s := &Service{cfg: cfg, log: log, protos: seedProtocols(cfg)}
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
	s.writer = NewWriter(store.AddEvent, 1024)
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
			return l, nil
		}
		return Lease{}, ErrLeaseTaken
	}
	if err := ValidateLabel(label, s.reservedLabels()...); err != nil {
		return Lease{}, err
	}
	return s.store.CreateLease(label, time.Now().UTC())
}

func (s *Service) SaveLease(l Lease) (Lease, error) {
	if s.store == nil {
		return Lease{}, ErrStoreUnavailable
	}
	if err := l.Validate(); err != nil {
		return Lease{}, err
	}
	return s.store.SaveLease(l)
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

func (s *Service) LookupLease(label string) (Lease, bool) {
	if s.store == nil {
		return Lease{}, false
	}
	l, err := s.store.GetLease(NormalizeLabel(label))
	if err != nil {
		return Lease{}, false
	}
	return l, true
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
