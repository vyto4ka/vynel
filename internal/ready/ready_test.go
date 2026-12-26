package ready

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestServe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.ready.sock")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	var healthy atomic.Bool
	go func() { done <- Serve(ctx, dir, "panel", func(context.Context) bool { return healthy.Load() }) }()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		for ctx.Err() == nil {
			if c, err := net.Dial("unix", path); err == nil {
				return c, nil
			}
			time.Sleep(time.Millisecond)
		}
		return nil, ctx.Err()
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://localhost/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy status %d", resp.StatusCode)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("readiness socket mode: %v, %v", fi, err)
	}
	if err := Serve(ctx, dir, "panel", nil); err == nil {
		t.Fatal("second server accepted an active socket")
	}
	healthy.Store(true)
	resp, err = tr.RoundTrip(req.Clone(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != fmt.Sprintln(os.Getpid()) {
		t.Fatalf("PID %q: %v", b, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket after shutdown: %v", err)
	}
}
