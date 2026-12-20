package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// rebindableHTTP runs an http.Handler whose listen address may change at runtime
// (for example when sub.port = 2096 or web.port = 2097 moves the internal loopback listener).
// On address change, the new listener opens and the old listener closes synchronously so the
// old port is freed before nginx/Caddy reloads, while in-flight requests finish draining.
type rebindableHTTP struct {
	name    string
	handler http.Handler
	addrFn  func(context.Context) string
	log     *slog.Logger

	mu     sync.Mutex
	addr   string
	ln     net.Listener
	srv    *http.Server
	closed bool
	errC   chan error
}

func newRebindableHTTP(name string, handler http.Handler, addrFn func(context.Context) string, log *slog.Logger) *rebindableHTTP {
	if log == nil {
		log = slog.Default()
	}
	return &rebindableHTTP{
		name:    name,
		handler: handler,
		addrFn:  addrFn,
		log:     log,
		errC:    make(chan error, 1),
	}
}

// Sync binds the listener to addrFn(ctx) if it has not started yet or if the target address changed.
func (r *rebindableHTTP) Sync(ctx context.Context) error {
	want := r.addrFn(ctx)
	r.mu.Lock()
	if r.closed || (r.ln != nil && r.addr == want) {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()

	ln, err := net.Listen("tcp", want)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           r.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	r.mu.Lock()
	if r.closed || (r.ln != nil && r.addr == want) {
		r.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	oldLn, oldSrv := r.ln, r.srv
	r.addr, r.ln, r.srv = want, ln, srv
	r.mu.Unlock()

	go func(s *http.Server, l net.Listener) {
		if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			r.mu.Lock()
			active := r.srv == s && !r.closed
			r.mu.Unlock()
			if active {
				select {
				case r.errC <- err:
				default:
				}
			}
		}
	}(srv, ln)

	if oldLn != nil {
		// Close the listening socket synchronously so the old port is free immediately.
		// Already-accepted connections continue until oldSrv.Shutdown drains them in the background.
		_ = oldLn.Close()
		go func(s *http.Server) {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.Shutdown(sctx)
		}(oldSrv)
	}
	r.log.Info(r.name+" listening", "addr", ln.Addr().String())
	return nil
}

// Addr returns the currently bound network address (used in tests).
func (r *rebindableHTTP) Addr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ln != nil {
		return r.ln.Addr().String()
	}
	return r.addr
}

// Run starts the server and keeps it running until ctx ends or the active listener fails.
func (r *rebindableHTTP) Run(ctx context.Context) error {
	if err := r.Sync(ctx); err != nil {
		return err
	}
	var retErr error
	select {
	case <-ctx.Done():
	case retErr = <-r.errC:
	}

	r.mu.Lock()
	r.closed = true
	ln, srv := r.ln, r.srv
	r.ln, r.srv = nil, nil
	r.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if srv != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}
	return retErr
}
