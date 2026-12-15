package agent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vyto4ka/vynel/internal/geostore"
	"github.com/vyto4ka/vynel/internal/node/state"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/warp"
)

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
