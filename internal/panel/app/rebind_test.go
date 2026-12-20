package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
)

func pickFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestRebindableHTTPMovesAndFreesOldPort(t *testing.T) {
	addr1 := pickFreeAddr(t)
	addr2 := pickFreeAddr(t)

	var current atomic.Value
	current.Store(addr1)

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	srv := newRebindableHTTP("test", handler, func(context.Context) string {
		return current.Load().(string)
	}, nil)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	// Wait for initial Sync to bind addr1.
	if err := srv.Sync(ctx); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	resp, err := http.Get("http://" + addr1)
	if err != nil {
		t.Fatalf("GET addr1: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("addr1 response: %d %q", resp.StatusCode, string(body))
	}

	// Switch target address and rebind synchronously.
	current.Store(addr2)
	if err := srv.Sync(ctx); err != nil {
		t.Fatalf("rebind sync: %v", err)
	}

	// Old port must be immediately bindable by another listener (e.g. nginx taking :2096).
	probe, err := net.Listen("tcp4", addr1)
	if err != nil {
		t.Fatalf("old addr %s still busy after Sync: %v", addr1, err)
	}
	_ = probe.Close()

	// New address must immediately serve HTTP requests.
	resp2, err := http.Get(fmt.Sprintf("http://%s", addr2))
	if err != nil {
		t.Fatalf("GET addr2: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body2) != "ok" {
		t.Fatalf("addr2 response: %d %q", resp2.StatusCode, string(body2))
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error on cancel: %v", err)
	}
}
