package hooks

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"github.com/SelfScriptKiddies/tweaker/internal/webserver"
	"go.uber.org/zap"
)

type Runtime struct {
	Svc     *Service
	Router  *HostRouter
	Capture *Capture

	plain      *webserver.Server
	secure     *webserver.Server
	dns        *DNSServer
	smtp       *SMTPServer
	reloader   *CertReloader
	plainStop  chan struct{}
	secureStop chan struct{}
	wg         sync.WaitGroup
	log        *zap.Logger
	cfg        config.HooksConfig

	shutdownOnce sync.Once
}

func NewRuntime(cfg config.HooksConfig, fileRoot string, log *zap.Logger, svc *Service, management http.Handler) (*Runtime, error) {
	if log == nil {
		log = zap.NewNop()
	}
	rt := &Runtime{
		Svc:       svc,
		Capture:   NewCapture(svc, cfg.MaxBodyBytes, 512, fileRoot),
		log:       log,
		cfg:       cfg,
		plainStop: make(chan struct{}),
	}
	rt.Router = &HostRouter{
		Domain:         cfg.Domain,
		ManagementHost: cfg.ManagementHost,
		Management:     management,
		Capture:        rt.Capture,
		Lookup:         svc.LookupLease,
		Unavailable:    func() bool { return svc.Store() == nil },
	}

	if cfg.DNSAddr != "" {
		rt.dns = NewDNSServer(cfg, svc, log)
	}

	plain, err := webserver.New(cfg.HTTPAddr, rt.Router)
	if err != nil {
		return nil, err
	}
	rt.plain = plain

	if cfg.TLSCert != "" {
		reloader, err := NewCertReloader(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			plain.Close()
			return nil, err
		}
		rt.reloader = reloader
		secure, err := webserver.New(cfg.HTTPSAddr, rt.Router, webserver.WithTLS(rt.reloader.TLSConfig()))
		if err != nil {
			plain.Close()
			return nil, err
		}
		rt.secure = secure
		rt.secureStop = make(chan struct{})
		if _, port, err := net.SplitHostPort(cfg.HTTPSAddr); err == nil {
			rt.Router.HTTPSPort = port
		}
		rt.Router.SetTLSUp(true)
	}
	if cfg.SMTPAddr != "" {
		var tlsConfig *tls.Config
		if rt.reloader != nil {
			tlsConfig = rt.reloader.TLSConfig()
		}
		rt.smtp = NewSMTPServer(cfg, svc, log, tlsConfig)
	}
	return rt, nil
}

func (rt *Runtime) Start() {
	dnsStarted := false
	if rt.dns != nil {
		if err := rt.dns.Start(); err != nil {
			rt.log.Error("DNS listener failed", zap.String("addr", rt.cfg.DNSAddr), zap.Error(err))
			rt.Svc.SetProto("dns", ProtoState{Enabled: true, Addr: rt.cfg.DNSAddr, Status: "failed", Error: err.Error()})
		} else {
			dnsStarted = true
		}
	}
	smtpStarted := false
	if rt.smtp != nil {
		if err := rt.smtp.Start(); err != nil {
			rt.log.Error("SMTP listener failed", zap.String("addr", rt.cfg.SMTPAddr), zap.Error(err))
			rt.Svc.SetProto("smtp", ProtoState{Enabled: true, Addr: rt.cfg.SMTPAddr, Status: "failed", Error: err.Error()})
		} else {
			smtpStarted = true
		}
	}
	rt.Svc.SetProto("http", ProtoState{Enabled: true, Addr: rt.plain.Addr().String(), Status: "up"})
	if rt.secure != nil {
		rt.Svc.SetProto("https", ProtoState{Enabled: true, Addr: rt.secure.Addr().String(), Status: "up"})
	}
	fields := []zap.Field{zap.String("http", rt.plain.Addr().String())}
	if rt.secure != nil {
		fields = append(fields, zap.String("https", rt.secure.Addr().String()))
	}
	if dnsStarted {
		fields = append(fields, zap.String("dns", rt.cfg.DNSAddr))
	}
	if smtpStarted {
		fields = append(fields, zap.String("smtp", rt.cfg.SMTPAddr))
	}
	rt.log.Info("Hooks runtime started", fields...)
	rt.serve("http", rt.plain, rt.plainStop)
	if rt.secure != nil {
		rt.serve("https", rt.secure, rt.secureStop)
	}
}

func (rt *Runtime) serve(name string, srv *webserver.Server, stop <-chan struct{}) {
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		rt.handleServeResult(name, srv.Addr().String(), srv.Serve(stop))
	}()
}

func (rt *Runtime) handleServeResult(name, addr string, err error) {
	if err == nil {
		return
	}
	if errors.Is(err, webserver.ErrStopTimedOut) {
		rt.log.Warn("Grace period expired, remaining connections closed",
			zap.String("listener", name), zap.String("addr", addr))
		return
	}
	rt.log.Error("Hooks server error",
		zap.String("listener", name), zap.String("addr", addr), zap.Error(err))
	if !errors.Is(err, http.ErrServerClosed) {
		rt.Svc.SetProto(name, ProtoState{Enabled: true, Addr: addr, Status: "failed", Error: err.Error()})
		if name == "https" {
			rt.Router.SetTLSUp(false)
			rt.log.Error("HTTPS listener stopped, plain port serves the management host again",
				zap.String("addr", addr), zap.Error(err))
		}
	}
}

func (rt *Runtime) ReloadCert() error {
	if rt.reloader == nil {
		return nil
	}
	return rt.reloader.Reload()
}

func (rt *Runtime) Shutdown() error {
	rt.shutdownOnce.Do(func() {
		if rt.smtp != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := rt.smtp.Shutdown(ctx); err != nil {
				rt.log.Error("SMTP server shutdown failed", zap.Error(err))
			}
			cancel()
		}
		if rt.dns != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := rt.dns.Shutdown(ctx); err != nil {
				rt.log.Error("DNS server shutdown failed", zap.Error(err))
			}
			cancel()
		}
		close(rt.plainStop)
		if rt.secureStop != nil {
			close(rt.secureStop)
		}
		rt.wg.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rt.Svc.Shutdown(ctx)
	})
	return nil
}
