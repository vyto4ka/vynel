package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	handler "github.com/xtls/xray-core/app/proxyman/command"
	"github.com/xtls/xray-core/proxy/vless"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/node/state"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/xray"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
)

func TestFailedStartupRequestsSnapshot(t *testing.T) {
	dir := t.TempDir()
	saved, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.Save(&state.State{Hash: "last-good", Config: []byte(`{"api":{"listen":"127.0.0.1:10085"}}`)}); err != nil {
		t.Fatal(err)
	}
	if err := saved.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := false
	a, err := New(Config{
		DataDir: dir, Manual: true, Xray: xray.Binary{Path: filepath.Join(dir, "missing-xray")},
		Ready:      func() { ready = true },
		CheckFacts: func() []string { return nil },
		Inventory:  func(context.Context) inventory.Snapshot { return inventory.Snapshot{} },
		Addresses:  func() []*nodev1.Address { return nil },
		Dial: func(context.Context) (Conn, error) {
			cancel()
			return nil, io.EOF
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if hash := a.buildHello().AppliedHash; hash != "" {
		t.Fatalf("advertised %q after Xray failed to start, preventing a fresh snapshot", hash)
	}
	if ready {
		t.Fatal("announced readiness after Xray failed to start")
	}
}

func TestSavedSnapshotSignalsReady(t *testing.T) {
	dir := t.TempDir()
	snap := userSnapshot(t)
	st, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&state.State{Hash: snap.Hash, Config: snap.XrayConfig}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := 0
	a, err := New(Config{
		DataDir: dir, Manual: true, Xray: xraytest.Binary(t),
		Ready:      func() { ready++ },
		CheckFacts: func() []string { return nil },
		Dial: func(context.Context) (Conn, error) {
			cancel()
			return nil, io.EOF
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Run(ctx); !errors.Is(err, context.Canceled) || ready != 1 {
		t.Fatalf("saved snapshot startup: ready=%d err=%v", ready, err)
	}
	if err := a.ApplySnapshot(t.Context(), snap); err != nil || ready != 1 {
		t.Fatalf("subsequent snapshot: ready=%d err=%v", ready, err)
	}
}

func userSnapshot(t *testing.T) *nodev1.Snapshot {
	t.Helper()
	config := fmt.Appendf(nil, `{"inbounds":[{"tag":"in","listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"decryption":"none"}}],
		"outbounds":[%s],"stats":{},"api":{"tag":"api","listen":"127.0.0.1:%d","services":["HandlerService","StatsService"]}}`,
		xraytest.FreePort(t), xraytest.DirectJSON, xraytest.FreePort(t))
	return &nodev1.Snapshot{Revision: 1, Hash: "h1", XrayConfig: config,
		Inbounds: []*nodev1.InboundUsers{{Tag: "in", Protocol: "vless", Users: []*nodev1.User{
			{Email: "old", Id: "11111111-2222-4333-8444-555555555555"},
		}}}}
}

func TestSnapshotUpdatesExistingUserFlow(t *testing.T) {
	bin := xraytest.Binary(t)
	a, err := New(Config{DataDir: t.TempDir(), Xray: bin, Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	snap := userSnapshot(t)
	if err := a.ApplySnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	snap.Revision, snap.Hash = 2, "h2"
	snap.Inbounds[0].Flow = "xtls-rprx-vision"
	if err := a.ApplySnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient(a.apiAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	users, err := handler.NewHandlerServiceClient(conn).GetInboundUsers(ctx, &handler.GetInboundUserRequest{Tag: "in"})
	if err != nil || len(users.GetUsers()) != 1 {
		t.Fatalf("read live inbound users: %v, %v", users, err)
	}
	var account vless.Account
	if err := proto.Unmarshal(users.Users[0].GetAccount().GetValue(), &account); err != nil {
		t.Fatal(err)
	}
	if account.Flow != snap.Inbounds[0].Flow {
		t.Fatalf("flow on the running account = %q, want %q", account.Flow, snap.Inbounds[0].Flow)
	}
}

func TestXrayCrashRetainsHotUserChanges(t *testing.T) {
	bin := xraytest.Binary(t)
	if runtime.GOOS == "windows" {
		t.Skip("the Xray wrapper uses a POSIX shell")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "xray.pid")
	t.Setenv("TEST_XRAY_PIDFILE", pidFile)
	t.Setenv("TEST_XRAY_BINARY", bin.Path)
	bin.Path = filepath.Join(dir, "xray-wrapper")
	if err := os.WriteFile(bin.Path, []byte(`#!/bin/sh
if [ "$2" = -test ] && [ -f "$TEST_XRAY_PIDFILE.fail-once" ]; then
    mv "$TEST_XRAY_PIDFILE.fail-once" "$TEST_XRAY_PIDFILE.unready"
    exit 1
fi
if [ "$1" = run ] && [ "$2" = -c ]; then
    if [ -f "$TEST_XRAY_PIDFILE.unready" ]; then
        rm "$TEST_XRAY_PIDFILE.unready"
        exec sleep 120
    fi
    echo $$ > "$TEST_XRAY_PIDFILE"
fi
exec "$TEST_XRAY_BINARY" "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{DataDir: dir, Xray: bin, Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	snap := userSnapshot(t)
	old := snap.Inbounds[0].Users[0]
	added := &nodev1.User{Email: "new", Id: "22222222-2222-4333-8444-555555555555"}
	if err := a.ApplySnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyDelta(ctx, &nodev1.Delta{Revision: 2, BaseHash: "h1", Hash: "h2", Ops: []*nodev1.UserOp{
		{Tag: "in", Kind: nodev1.UserOp_KIND_REMOVE, User: old},
		{Tag: "in", Kind: nodev1.UserOp_KIND_UPSERT, User: added},
	}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Release() }()
	// Validation fails once, then the first replacement hangs before opening its API.
	if err := os.WriteFile(pidFile+".fail-once", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}

	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for wait.Err() == nil {
		if latest, err := os.ReadFile(pidFile); err == nil && len(latest) > 0 && string(latest) != string(raw) {
			a.mu.Lock()
			api := a.api
			a.mu.Unlock()
			if api == nil {
				t.Fatal("no API for restarted Xray")
			}
			users, err := api.InboundUsers(wait, "in")
			if err == nil {
				if !slices.Equal(users, []string{added.Email}) {
					t.Fatalf("users after Xray restarted: %v, want [%s]", users, added.Email)
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Xray did not recover")
}
