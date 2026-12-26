package app

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/reconciler"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestSwitchResumesAfterSourceRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	gateway := "old.example.test:9443"
	open := func() *service.Service {
		p, closeFn, err := Open(ctx, Config{DataDir: dir, GatewayAddr: gateway})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(closeFn)
		return p.Service
	}
	s := open()
	for _, code := range []string{"FI", "DE", "NL"} {
		n, _, err := s.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: code, Code: code})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetNodeCert(ctx, s.Store().DB, n.ID, code); err != nil {
			t.Fatal(err)
		}
	}
	secret, _, err := s.CreateMigrationToken(ctx, service.ActorCLI, service.MigrationTokenInput{KeepRemoteNodes: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.VerifyMigrationPull(ctx, secret); err != nil {
		t.Fatal(err)
	}
	snapshot, _, _, err := store.Handoff(ctx, s.Store().DB)
	if err != nil {
		t.Fatal(err)
	}
	target := service.MigrationTarget{GatewayAddr: "203.0.113.99:9443", Snapshot: snapshot, Recipient: "0123456789abcdef0123456789abcdef"}
	if _, err := s.CommitMigration(ctx, secret, target); err != nil {
		t.Fatal(err)
	}
	var calls [4]atomic.Int32
	send := func(_ context.Context, id int64, _ *nodev1.Command) (*nodev1.CommandResult, error) {
		if calls[id].Add(1) == 1 && id == 2 {
			return nil, reconciler.ErrNotConnected
		}
		return &nodev1.CommandResult{}, nil
	}
	if n, failed := switchRemoteNodes(s, send)(ctx, target.GatewayAddr); n != 2 || len(failed) != 1 || failed[0] != "DE" {
		t.Fatalf("first: %d %v", n, failed)
	}
	if err := s.Store().Close(); err != nil {
		t.Fatal(err)
	}
	gateway = "new.example.test:9443"
	s = open()
	if got, err := s.Setting(ctx, service.SettingGatewayAddr, ""); err != nil || got != "old.example.test:9443" {
		t.Fatalf("rewrote setting: %s %v", got, err)
	}
	if _, err := s.CommitMigration(ctx, secret, target); err != nil {
		t.Fatal(err)
	}
	switchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ack := func(c context.Context, id int64, cmd *nodev1.Command) (*nodev1.CommandResult, error) {
		result, err := send(c, id, cmd)
		cancel()
		return result, err
	}
	if n, failed := switchRemoteNodes(s, ack)(switchCtx, target.GatewayAddr); n != 3 || len(failed) != 0 {
		t.Fatalf("retry: %d %v", n, failed)
	}
	if got, err := s.SwitchedNodes(ctx); err != nil || !got[2] {
		t.Fatalf("lost ack after cancellation: %v %v", got, err)
	}
	if calls[1].Load() != 1 || calls[2].Load() != 2 || calls[3].Load() != 1 {
		t.Fatal("retried a completed switch")
	}
}

func TestStandbyWaitEndsOnManualActivation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Tx(ctx, func(q store.DBTX) error { return store.Standby(ctx, q, "snapshot") }); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- waitForHandoff(ctx, service.New(st), dir, nil) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "vynel-standby.ready.sock")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("exited standby early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := st.Tx(ctx, func(q store.DBTX) error { return store.ClearHandoff(ctx, q) }); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
