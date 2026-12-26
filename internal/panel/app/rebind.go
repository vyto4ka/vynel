package app

import (
	"context"
	"errors"
	"fmt"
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

	syncMu       sync.Mutex
	mu           sync.Mutex
	reserved     net.Listener
	reservedAddr string
	addr         string
	ln           net.Listener
	srv          *http.Server
	closed       bool
	errC         chan error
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

// Reserve keeps the new upstream bound until the setting commits and Sync takes it over.
func (r *rebindableHTTP) Reserve(want string) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, net.ErrClosed
	}
	if r.listensAt(want) {
		return func() {}, nil
	}
	if r.reserved != nil {
		if r.reservedAddr == want {
			return func() {}, nil
		}
		return nil, fmt.Errorf("%s is already reserving %s", r.name, r.reservedAddr)
	}
	ln, err := net.Listen("tcp", want)
	if err != nil {
		return nil, err
	}
	r.reserved, r.reservedAddr = ln, want
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.reserved == ln {
			r.reserved = nil
			_ = ln.Close()
		}
	}, nil
}

// Sync serializes the settings read with binding and retiring the previous listener.
func (r *rebindableHTTP) Sync(ctx context.Context) error {
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	return r.syncTo(r.addrFn(ctx))
}

// syncHTTPPair tests both addresses before retiring either working upstream.
func syncHTTPPair(ctx context.Context, sub, web *rebindableHTTP) error {
	sub.syncMu.Lock()
	defer sub.syncMu.Unlock()
	web.syncMu.Lock()
	defer web.syncMu.Unlock()

	subAddr, webAddr := sub.addrFn(ctx), web.addrFn(ctx)
	releaseSub, err := sub.Reserve(subAddr)
	if err != nil {
		return fmt.Errorf("%s: %w", subAddr, err)
	}
	defer releaseSub()
	releaseWeb, err := web.Reserve(webAddr)
	if err != nil {
		return fmt.Errorf("%s: %w", webAddr, err)
	}
	defer releaseWeb()
	if err := sub.syncTo(subAddr); err != nil {
		return err
	}
	return web.syncTo(webAddr)
}

func (r *rebindableHTTP) syncTo(want string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.listensAt(want) {
		return nil
	}
	var ln net.Listener
	if r.reserved != nil && r.reservedAddr == want {
		ln, r.reserved = r.reserved, nil
	} else {
		var err error
		ln, err = net.Listen("tcp", want)
		if err != nil {
			return err
		}
	}
	srv := &http.Server{
		Handler:           r.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	oldLn, oldSrv := r.ln, r.srv
	r.addr, r.ln, r.srv = want, ln, srv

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

// listensAt recognizes the configured spelling and the address reported by the socket.
// The caller holds r.mu.
func (r *rebindableHTTP) listensAt(want string) bool {
	return r.ln != nil && (r.addr == want || r.ln.Addr().String() == want)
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

	r.syncMu.Lock()
	r.mu.Lock()
	r.closed = true
	if r.reserved != nil {
		_ = r.reserved.Close()
		r.reserved = nil
	}
	ln, srv := r.ln, r.srv
	r.ln, r.srv = nil, nil
	r.mu.Unlock()
	r.syncMu.Unlock()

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
