package hooks

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	smtp "github.com/emersion/go-smtp"
	"go.uber.org/zap"
)

type SMTPServer struct {
	cfg      config.HooksConfig
	svc      *Service
	log      *zap.Logger
	srv      *smtp.Server
	sessions chan struct{}

	mu       sync.Mutex
	ln       net.Listener
	stopping bool
	stopped  bool
}

type smtpLogAdapter struct {
	log *zap.Logger
}

func (a smtpLogAdapter) Printf(format string, args ...any) {
	a.log.Warn("smtp server error", zap.String("detail", fmt.Sprintf(format, args...)))
}

func (a smtpLogAdapter) Println(args ...any) {
	a.log.Warn("smtp server error", zap.String("detail", fmt.Sprint(args...)))
}

func NewSMTPServer(cfg config.HooksConfig, svc *Service, log *zap.Logger, tlsConfig *tls.Config) *SMTPServer {
	if log == nil {
		log = zap.NewNop()
	}
	s := &SMTPServer{
		cfg:      cfg,
		svc:      svc,
		log:      log,
		sessions: make(chan struct{}, cfg.SMTPSessions),
	}
	srv := smtp.NewServer(s)
	srv.Domain = "mx." + cfg.Domain
	srv.MaxRecipients = 5
	srv.MaxMessageBytes = cfg.MaxMessageBytes
	srv.ReadTimeout = 60 * time.Second
	srv.WriteTimeout = 60 * time.Second
	srv.TLSConfig = tlsConfig
	srv.ErrorLog = smtpLogAdapter{log: log}
	s.srv = srv
	return s
}

func (s *SMTPServer) Start() error {
	ln, err := net.Listen("tcp", s.cfg.SMTPAddr)
	if err != nil {
		s.svc.SetProto("smtp", ProtoState{Enabled: true, Addr: s.cfg.SMTPAddr, Status: "failed", Error: err.Error()})
		return err
	}
	if err := s.StartOn(ln); err != nil {
		ln.Close()
		s.svc.SetProto("smtp", ProtoState{Enabled: true, Addr: s.cfg.SMTPAddr, Status: "failed", Error: err.Error()})
		return err
	}
	s.svc.SetProto("smtp", ProtoState{Enabled: true, Addr: s.cfg.SMTPAddr, Status: "up"})
	return nil
}

func (s *SMTPServer) StartOn(ln net.Listener) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		ln.Close()
		return errors.New("smtp server is stopped")
	}
	s.ln = ln
	s.mu.Unlock()
	go func() {
		err := s.srv.Serve(ln)
		if err == nil {
			return
		}
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if stopping {
			return
		}
		s.log.Warn("SMTP server stopped", zap.Error(err))
		s.svc.SetProto("smtp", ProtoState{Enabled: true, Addr: s.cfg.SMTPAddr, Status: "failed", Error: err.Error()})
	}()
	return nil
}

func (s *SMTPServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	s.stopping = true
	ln := s.ln
	s.mu.Unlock()

	if ln != nil {
		ln.Close()
	}
	err := s.srv.Shutdown(ctx)
	if errors.Is(err, smtp.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		err = nil
	}
	if s.svc.Proto("smtp").Status == "up" {
		s.svc.SetProto("smtp", ProtoState{Enabled: true, Addr: s.cfg.SMTPAddr, Status: "down"})
	}
	return err
}

func (s *SMTPServer) NewSession(c *smtp.Conn) (smtp.Session, error) {
	select {
	case s.sessions <- struct{}{}:
	default:
		c.Reject()
		return nil, errors.New("too many smtp sessions")
	}
	_, isTLS := c.TLSConnectionState()
	return &smtpSession{
		srv:  s,
		helo: c.Hostname(),
		tls:  isTLS,
		peer: c.Conn().RemoteAddr().String(),
	}, nil
}

type smtpSession struct {
	srv  *SMTPServer
	helo string
	tls  bool
	peer string

	from  string
	rcpts []string
	lease string

	releaseOnce sync.Once
}

func (s *smtpSession) Reset() {
	s.from = ""
	s.rcpts = nil
	s.lease = ""
}

func (s *smtpSession) Logout() error {
	s.releaseOnce.Do(func() { <-s.srv.sessions })
	return nil
}

func (s *smtpSession) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	s.rcpts = nil
	s.lease = ""
	return nil
}

func (s *smtpSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	addr, err := mail.ParseAddress(to)
	if err != nil {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "unknown lease"}
	}
	at := strings.LastIndex(addr.Address, "@")
	if at <= 0 || at == len(addr.Address)-1 {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "unknown lease"}
	}
	local := addr.Address[:at]
	host := strings.ToLower(addr.Address[at+1:])
	domain := strings.ToLower(s.srv.cfg.Domain)
	if !strings.HasSuffix(host, "."+domain) {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "unknown lease"}
	}
	label := strings.TrimSuffix(host, "."+domain)
	if label == "" || strings.Contains(label, ".") {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "unknown lease"}
	}
	if s.lease != "" && s.lease != label {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "recipient is on another lease"}
	}
	if _, err := s.srv.svc.Lease(label); err != nil {
		if errors.Is(err, ErrNotFound) {
			return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "unknown lease"}
		}
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 5, 1}, Message: "temporary failure"}
	}
	if s.lease == "" {
		s.lease = label
	}
	s.rcpts = append(s.rcpts, local+"@"+host)
	return nil
}

func (s *smtpSession) Data(r io.Reader) error {
	if s.lease == "" {
		return &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "no valid recipients"}
	}
	limit := s.srv.cfg.MaxMessageBytes
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if errors.Is(err, smtp.ErrDataTooLarge) || int64(len(data)) > limit {
		return &smtp.SMTPError{Code: 552, EnhancedCode: smtp.EnhancedCode{5, 3, 4}, Message: "max message size exceeded"}
	}
	if errors.Is(err, smtp.ErrTooLongLine) {
		return &smtp.SMTPError{Code: 500, EnhancedCode: smtp.EnhancedCode{5, 4, 0}, Message: "line too long"}
	}
	if err != nil {
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 5, 1}, Message: "temporary failure"}
	}

	var subject string
	var headers []Pair
	if msg, err := mail.ReadMessage(bytes.NewReader(data)); err == nil {
		header := textproto.MIMEHeader(msg.Header)
		for _, name := range []string{"Subject", "From", "To", "Cc", "Date", "Message-ID"} {
			for _, value := range header.Values(name) {
				headers = append(headers, Pair{Name: name, Value: value})
			}
		}
		dec := &mime.WordDecoder{CharsetReader: messageCharsetReader}
		subject = decodeHeader(dec, msg.Header.Get("Subject"))
	}

	event := Event{
		Lease: s.lease,
		Proto: ProtoSMTP,
		Peer:  s.peer,
		SMTP: &SMTPEvent{
			SMTPSummary: SMTPSummary{
				From:    s.from,
				Rcpt:    append([]string(nil), s.rcpts...),
				Helo:    s.helo,
				Size:    len(data),
				Subject: subject,
				Code:    250,
			},
			TLS:     s.tls,
			Headers: headers,
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.srv.svc.Record(ctx, event, data); err != nil {
		s.srv.log.Error("SMTP event record failed", zap.Error(err))
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 5, 1}, Message: "temporary failure"}
	}
	return nil
}
