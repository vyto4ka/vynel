package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/geostore"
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
	if err := a.restoreSnapshotLocked(ctx, prev, a.geoDir(st)); err != nil {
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

func TestSnapshotSavesWebConfigRestoredAfterFailedSwitch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{st: st, caddyCfg: []byte(`{"apps":{}}`)}
	next := &state.State{Hash: "new", Config: []byte(`{"inbounds":[]}`), Nginx: "rejected"}
	err = a.saveSnapshotLocked(next, errors.New("nginx start failed"))
	closeErr := st.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("save: %v, close: %v", err, closeErr)
	}
	st, err = state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	saved, err := st.Load()
	if err != nil || saved == nil || saved.Hash != "" || saved.Nginx != "" ||
		!bytes.Equal(saved.Caddy, a.caddyCfg) || !bytes.Equal(saved.Config, next.Config) {
		t.Fatalf("reopened snapshot: %+v, %v", saved, err)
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
