package webserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

var ErrStopTimedOut = errors.New("grace period expired before all connections closed")

type Server struct {
	ln    net.Listener
	srv   *http.Server
	grace time.Duration
}

func New(addr string, h http.Handler) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return &Server{
		ln:    ln,
		grace: 10 * time.Second,
		srv: &http.Server{
			Handler:           h,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 * 1024,
		},
	}, nil
}

func (s *Server) Addr() net.Addr {
	return s.ln.Addr()
}

func (s *Server) Serve(stop <-chan struct{}) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.srv.Serve(s.ln)
	}()

	select {
	case err := <-errCh:
		return err
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), s.grace)
		defer cancel()
		if err := s.srv.Shutdown(ctx); err != nil {
			s.srv.Close()
			if errors.Is(err, context.DeadlineExceeded) {
				return ErrStopTimedOut
			}
			return err
		}
		<-errCh
		return nil
	}
}

func (s *Server) Close() error {
	err := s.srv.Close()
	if lerr := s.ln.Close(); lerr != nil && !errors.Is(lerr, net.ErrClosed) && err == nil {
		err = lerr
	}
	return err
}
