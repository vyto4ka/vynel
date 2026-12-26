package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/geostore"
	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/node/state"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/warp"
	"github.com/vyto4ka/vynel/internal/xray"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
)

func TestFirstSnapshotFailureRemovesStagedGeo(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("requires Bash")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := []byte("temporary override")
	sum := sha256.Sum256(raw)
	a, err := New(Config{DataDir: dir, Manual: true, Xray: xray.Binary{Path: bash},
		FetchGeo: func(context.Context, string, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := userSnapshot(t)
	s.GeoAssets = []*nodev1.GeoAsset{{Name: "custom.dat", Size: int64(len(raw)), Sha256: hex.EncodeToString(sum[:])}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err = a.ApplySnapshot(ctx, s)
	if err == nil || !strings.Contains(err.Error(), "xray api not ready") {
		t.Fatalf("want failure after Xray launch awaiting its API, got %v", err)
	}
	generations, err := filepath.Glob(filepath.Join(dir, geoGenerationPrefix+"*"))
	if err != nil || len(generations) != 0 || a.proc.Running() || a.api != nil || a.cur != nil {
		t.Fatalf("first failed snapshot left staged assets %v, Xray %t or state %v (err %v)", generations, a.proc.Running(), a.cur, err)
	}
}

func TestRestoreSnapshotReleasesRejectedXrayPortFirst(t *testing.T) {
	bin := xraytest.Binary(t)
	caddyBin := os.Getenv("CADDY_BIN")
	if caddyBin == "" {
		t.Skip("requires CADDY_BIN")
	}
	a, err := New(Config{DataDir: t.TempDir(), Xray: bin, CaddyBin: caddyBin})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	public, https, admin, api := xraytest.FreePort(t), xraytest.FreePort(t), xraytest.FreePort(t), xraytest.FreePort(t)
	web, err := caddyconf.Build(caddyconf.Spec{
		AdminAddr: fmt.Sprintf("127.0.0.1:%d", admin), Issuer: "internal",
		HTTPPort: public, HTTPBinds: []string{"127.0.0.1"},
		Sites: []caddyconf.Site{{Domain: "node.example.test", Bind: "127.0.0.1", Port: https,
			Routes: []caddyconf.Route{{Kind: caddyconf.KindDecoy, Decoy: "cloud"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := func(inbounds string) []byte {
		return fmt.Appendf(nil, `{"inbounds":[%s],"outbounds":[%s],"stats":{},
			"api":{"tag":"api","listen":"127.0.0.1:%d","services":["StatsService"]}}`, inbounds, xraytest.DirectJSON, api)
	}
	prev := &state.State{Config: config(""), Caddy: web}
	st := &state.State{Config: config(fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"tag":"proxy","protocol":"socks"}`, public)),
		GeoDir: geoGenerationPrefix + "1"}
	if err := os.Mkdir(a.geoDir(st), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := a.restartLocked(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := a.restoreSnapshotLocked(ctx, prev, nil, true); err != nil {
		t.Fatal(err)
	}
	if !a.proc.Running() || a.routeState != prev || !bytes.Equal(a.caddyCfg, web) {
		t.Fatalf("previous Xray and web server were not restored: %+v, %q", a.routeState, a.caddyCfg)
	}
}

func TestRejectedGeoSnapshotPreservesSavedAssets(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Manual: true}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	old := []byte("base override")
	path := filepath.Join(a.geoDir(nil), geostore.SystemGeoSite)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	sum, size, err := geostore.HashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.commitLocked(&state.State{Hash: "old", GeoAssets: []state.GeoAsset{
		{Name: geostore.SystemGeoSite, SHA256: sum, Size: size},
	}}); err != nil {
		t.Fatal(err)
	}
	err = a.ApplySnapshot(t.Context(), &nodev1.Snapshot{Hash: "new", XrayConfig: []byte("{")})
	if err == nil {
		t.Fatal("snapshot with broken Xray config was accepted")
	}
	a.Close()
	a, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	raw, err := os.ReadFile(filepath.Join(a.geoDir(a.cur), geostore.SystemGeoSite))
	if err != nil || !bytes.Equal(raw, old) || a.cur.Hash != "old" {
		t.Fatalf("reopened snapshot: state=%+v geo=%q err=%v", a.cur, raw, err)
	}
}

func TestRejectedSnapshotKeepsNginxListening(t *testing.T) {
	bin := xraytest.Binary(t)
	nginxBin := os.Getenv("NGINX_BIN")
	if nginxBin == "" {
		nginxBin = "/usr/sbin/nginx"
	}
	if _, err := os.Stat(nginxBin); err != nil {
		t.Skip("requires nginx")
	}
	dir := t.TempDir()
	user := ""
	if os.Getuid() == 0 {
		user = "root"
	}
	asset := []byte("test geo asset")
	sum := sha256.Sum256(asset)
	ready := 0
	a, err := New(Config{DataDir: dir, NginxBin: nginxBin, NginxUser: user, Xray: bin,
		Ready: func() { ready++ },
		FetchGeo: func(context.Context, string, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(asset)), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	port := xraytest.FreePort(t)
	web, err := nginxconf.Build(nginxconf.Spec{
		Issuer: "internal", HTTPPort: port, HTTPBinds: []string{"127.0.0.1"},
		Sites: []nginxconf.Site{{Domain: "node.example.test", Bind: "127.0.0.1", Port: xraytest.FreePort(t),
			Routes: []nginxconf.Route{{Kind: nginxconf.KindDecoy, Decoy: "cloud"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	old := userSnapshot(t)
	old.NginxConfig, old.OpenPorts = web, []string{"12345/tcp"}
	if err := a.ApplySnapshot(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if ready != 1 {
		t.Fatalf("first applied snapshot announced readiness %d times", ready)
	}
	assertRunning := func(starts uint64) {
		t.Helper()
		if a.xrayStarts != starts || !a.proc.Running() || a.nginxCfg != web || a.AppliedHash() != old.Hash {
			t.Fatalf("old snapshot was not kept: starts=%d, nginx=%t, hash=%q", a.xrayStarts, a.nginxCfg == web, a.AppliedHash())
		}
		saved, err := a.st.Load()
		if err != nil || saved == nil || saved.Hash != old.Hash || saved.Nginx != web || len(saved.OpenPorts) != 1 {
			t.Fatalf("saved snapshot = %+v, %v", saved, err)
		}
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
	assertRunning(1)
	bad := &nodev1.Snapshot{Revision: 2, Hash: "invalid", XrayConfig: []byte("{")}
	for _, withGeo := range []bool{false, true} {
		if withGeo {
			bad.GeoAssets = []*nodev1.GeoAsset{{Name: "custom.dat", Size: int64(len(asset)), Sha256: hex.EncodeToString(sum[:])}}
		}
		if err := a.ApplySnapshot(t.Context(), bad); err == nil {
			t.Fatal("snapshot with broken Xray config was accepted")
		}
		assertRunning(1)
	}
	// A syntax error in nginx must leave the existing Xray process alone.
	badNginx := &nodev1.Snapshot{Revision: 2, Hash: "bad-nginx", XrayConfig: fmt.Appendf(nil, " %s", old.XrayConfig),
		NginxConfig: web + "\nunknown_directive;\n"}
	if err := a.ApplySnapshot(t.Context(), badNginx); err == nil || !strings.Contains(err.Error(), "unknown_directive") {
		t.Fatalf("snapshot did not report nginx validation failure: %v", err)
	}
	assertRunning(1)

	// An ordinary snapshot must keep the running process when the API is healthy
	// and durably queueing its counters fails.
	valid := &nodev1.Snapshot{Revision: 2, Hash: "retry", XrayConfig: fmt.Appendf(nil, " %s", old.XrayConfig)}
	if err := a.st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplySnapshot(t.Context(), valid); !errors.Is(err, bolterrors.ErrDatabaseNotOpen) {
		t.Fatalf("snapshot did not report the failed queue write: %v", err)
	}
	st, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	a.st = st
	assertRunning(1)

	// This candidate passes Xray's syntax test but cannot bind a live port.
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	next := &nodev1.Snapshot{Revision: 2, Hash: "busy", XrayConfig: fmt.Appendf(nil,
		`{"inbounds":[{"listen":"127.0.0.1","port":%d,"tag":"proxy","protocol":"socks"}],
		"outbounds":[%s],"stats":{},"api":{"tag":"api","listen":"127.0.0.1:%d","services":["StatsService"]}}`,
		busy.Addr().(*net.TCPAddr).Port, xraytest.DirectJSON, xraytest.FreePort(t))}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := a.ApplySnapshot(ctx, next); err == nil {
		t.Fatal("snapshot with an occupied Xray port was accepted")
	}
	assertRunning(3)
}

func TestHealthyDuringGeoDownload(t *testing.T) {
	bin := xraytest.Binary(t)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	a, err := New(Config{DataDir: t.TempDir(), Xray: bin, Manual: true,
		FetchGeo: func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer a.Close()
	defer cancel()
	old := userSnapshot(t)
	if err := a.ApplySnapshot(ctx, old); err != nil {
		t.Fatal(err)
	}
	next := userSnapshot(t)
	next.GeoAssets = []*nodev1.GeoAsset{{Name: "custom.dat", Size: 96 << 20}}
	done := make(chan error, 1)
	go func() { done <- a.ApplySnapshot(ctx, next) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Geo download did not start")
	}
	probe, stopProbe := context.WithTimeout(ctx, 750*time.Millisecond)
	defer stopProbe()
	if !a.Healthy(probe) {
		t.Fatal("working Xray reported unhealthy during the Geo download")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled download: %v", err)
	}
}

func TestMatchesActiveWireGuardWithAddressList(t *testing.T) {
	cfg := []byte(`{"outbounds":[{"tag":"VYNEL_WARP","protocol":"wireguard","settings":{"secretKey":"test","address":["192.0.2.2/32"],"peers":[{"endpoint":"192.0.2.1:1234"}]}}],"routing":{"rules":[{"inboundTag":["VYNEL_WARP_PROBE"],"outboundTag":"VYNEL_WARP"}]}}`)
	req := warp.CheckRequest{Transport: warp.TransportWireGuard, SecretKey: "test", Endpoint: "192.0.2.1:1234"}
	if !activeConfigHasMatchingWarp(cfg, req) {
		t.Fatal("matching WireGuard outbound was skipped")
	}
	req.Endpoint = "192.0.2.3:1234"
	if activeConfigHasMatchingWarp(cfg, req) {
		t.Fatal("WireGuard outbound with a different endpoint was used")
	}
}
