package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/vyto4ka/vynel/internal/geostore"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/warp"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func buildMinimalGeoSite(entries map[string][]string) []byte {
	var list []byte
	for code, domains := range entries {
		var gs []byte
		gs = protowire.AppendTag(gs, 1, protowire.BytesType)
		gs = protowire.AppendString(gs, code)
		for _, dom := range domains {
			var d []byte
			d = protowire.AppendTag(d, 1, protowire.VarintType)
			d = protowire.AppendVarint(d, 2) // RootDomain
			d = protowire.AppendTag(d, 2, protowire.BytesType)
			d = protowire.AppendString(d, dom)
			gs = protowire.AppendTag(gs, 2, protowire.BytesType)
			gs = protowire.AppendBytes(gs, d)
		}
		list = protowire.AppendTag(list, 1, protowire.BytesType)
		list = protowire.AppendBytes(list, gs)
	}
	return list
}

func TestGeoReplacementRollsBackWhenMetadataWriteFails(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	open := func() *Service {
		st := must(store.Open(ctx, filepath.Join(root, "panel.db")))
		t.Cleanup(func() { _ = st.Close() })
		svc := New(st)
		must0(t, svc.InitGeoStore(filepath.Join(root, "geo"), ""))
		return svc
	}
	old := buildMinimalGeoSite(map[string][]string{"TEST": {"before.example.test"}})
	next := buildMinimalGeoSite(map[string][]string{"TEST": {"after.example.test"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := old
		if r.URL.Path == "/next" {
			data = next
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	svc := open()
	svc.Geo.Client = srv.Client()
	input := GeoFileAddInput{URL: srv.URL + "/old", Name: geostore.SystemGeoSite, ReplaceSystem: true}
	before := must(svc.AddGeoFile(ctx, ActorCLI, input))
	assertAsset := func(s *Service, view *GeoFileView, want []byte) {
		t.Helper()
		rd, _, err := s.OpenGeoAsset(ctx, view.Name, view.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		defer rd.Close()
		if data := must(io.ReadAll(rd)); !bytes.Equal(data, want) {
			t.Fatal("asset does not match the recorded version")
		}
	}
	assertAsset(svc, before, old)
	ip := srv.URL + "/next"
	must(svc.UpdateGeoFile(ctx, ActorCLI, before.ID, GeoFilePatchInput{SourceURL: &ip}))
	must(svc.st.DB.ExecContext(ctx, `CREATE TRIGGER reject_geo_update BEFORE UPDATE ON geo_files
		BEGIN SELECT RAISE(ABORT, 'synthetic write failure'); END`))
	if _, err := svc.RefreshGeoFile(ctx, ActorCLI, before.ID); err == nil {
		t.Fatal("expected refresh metadata failure")
	}
	input.URL = ip
	if _, err := svc.AddGeoFile(ctx, ActorCLI, input); err == nil {
		t.Fatal("expected replacement metadata failure")
	}
	assertAsset(svc, before, old)
	must0(t, svc.st.Close())
	svc = open()
	assertAsset(svc, before, old)
	must(svc.st.DB.ExecContext(ctx, "DROP TRIGGER reject_geo_update"))
	svc.Geo.Client = srv.Client()
	after := must(svc.RefreshGeoFile(ctx, ActorCLI, before.ID))
	if after.SHA256 == before.SHA256 {
		t.Fatal("successful retry did not publish the new version")
	}
	assertAsset(svc, after, next)
}

func TestGeoMetadataIsPreparedBeforePublication(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	must0(t, f.s.InitGeoStore(t.TempDir(), ""))
	const name = "custom.dat"
	old := buildMinimalGeoSite(map[string][]string{"TEST": {"before.example.test"}})
	next := buildMinimalGeoSite(map[string][]string{"TEST": {"after.example.test"}})
	dst := f.s.Geo.CustomPath(name)
	must0(t, os.WriteFile(dst, old, 0o600))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(next)
	}))
	defer srv.Close()
	f.s.Geo.Client = srv.Client()
	res := must(f.s.Geo.StageDownload(ctx, srv.URL, name, geostore.KindGeoSite))
	defer res.Discard()
	rejected := errors.New("metadata rejected")
	err := f.s.mutateGeo(ctx, res.Publish, change{}, func(store.DBTX) error {
		if got := must(os.ReadFile(dst)); !bytes.Equal(got, old) {
			t.Error("active file was swapped before metadata validation")
		}
		return rejected
	})
	if !errors.Is(err, rejected) {
		t.Fatalf("metadata failure: %v", err)
	}
}

func TestGeoSlowRefreshLeavesConcurrentReplacementActive(t *testing.T) {
	f := newFixture(t)
	started, finish := make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	release := func() { finishOnce.Do(func() { close(finish) }) }
	next := buildMinimalGeoSite(map[string][]string{"TEST": {"new.example.test"}})
	old := buildMinimalGeoSite(map[string][]string{"TEST": {"old.example.test"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			close(started)
			<-finish
			_, _ = w.Write(old)
		case "/new":
			_, _ = w.Write(next)
		default:
			_, _ = w.Write(old)
		}
	}))
	defer srv.Close()
	defer release()
	svc := f.s
	must0(t, svc.InitGeoStore(t.TempDir(), ""))
	svc.Geo.Client = srv.Client()
	input := GeoFileAddInput{URL: srv.URL + "/old", Name: geostore.SystemGeoSite, ReplaceSystem: true}
	before := must(svc.AddGeoFile(f.ctx, ActorCLI, input))
	delayed := srv.URL + "/slow"
	must(svc.UpdateGeoFile(f.ctx, ActorCLI, before.ID, GeoFilePatchInput{SourceURL: &delayed}))
	done := make(chan error, 1)
	go func() {
		_, err := svc.RefreshGeoFile(f.ctx, ActorCLI, before.ID)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delayed refresh did not start")
	}
	input.URL = srv.URL + "/new"
	active := must(svc.AddGeoFile(f.ctx, ActorCLI, input))
	release()
	if err := <-done; err == nil {
		t.Fatal("stale refresh should fail after concurrent replacement")
	}
	asset, _, err := svc.OpenGeoAsset(f.ctx, active.Name, active.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer asset.Close()
	if !bytes.Equal(must(io.ReadAll(asset)), next) {
		t.Fatal("stale refresh overwrote the newer replacement")
	}
}

func TestWarpAutohealPersistsOnlyCurrentProbe(t *testing.T) {
	for _, mode := range []string{"disable", "persist failure", "success"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Code: "cfg", Name: "Config audit"}))
			db := f.s.st.DB
			must0(t, store.SetNodeFacts(f.ctx, db, n.ID, store.NodeFacts{Capabilities: []string{CapWarp}}))
			must0(t, store.UpsertNodeWarp(f.ctx, db, &store.NodeWarp{
				NodeID: n.ID, Enabled: true, Transport: warp.TransportMasqueH3,
				SecretKey: "synthetic PRIVATE KEY marker", CredMode: "auto", AddrV4: "192.0.2.2/32",
			}))
			if mode == "persist failure" {
				must(db.ExecContext(f.ctx, `CREATE TRIGGER reject_warp_result BEFORE UPDATE OF last_check_ok ON node_warp
					BEGIN SELECT RAISE(ABORT, 'synthetic write failure'); END`))
			}
			f.s.WarpCheck = func(ctx context.Context, nodeID int64, req warp.CheckRequest) (*warp.CheckResult, error) {
				if req.Transport == warp.TransportMasqueH3 {
					return &warp.CheckResult{Error: "synthetic failure"}, nil
				}
				if mode == "disable" {
					must(f.s.SaveNodeWarp(ctx, ActorCLI, nodeID, NodeWarpInput{Transport: warp.TransportMasqueH3}))
				}
				return &warp.CheckResult{OK: true}, nil
			}
			res, err := f.s.CheckNodeWarp(f.ctx, n.ID)
			got := must(store.GetNodeWarp(f.ctx, db, n.ID))
			switch mode {
			case "disable":
				if err != nil || res.OK || got.Enabled || got.Transport != warp.TransportMasqueH3 || got.LastCheckOK {
					t.Fatal("stale heal overwrote manual disable")
				}
			case "persist failure":
				if err == nil || res != nil || !got.Enabled || got.Transport != warp.TransportMasqueH3 || got.LastCheckOK {
					t.Fatal("failed write changed the tunnel or returned a successful heal")
				}
			default:
				if err != nil || !res.OK || !got.Enabled || got.Transport != warp.TransportMasqueH2 || !got.LastCheckOK {
					t.Fatal("successful check was not persisted")
				}
			}
		})
	}
}

func TestDeleteGeoOverrideChecksFallbackCategories(t *testing.T) {
	f := newFixture(t)
	base, custom := t.TempDir(), t.TempDir()
	name := geostore.SystemGeoSite
	f.s.Geo = geostore.New(custom, base, nil)
	override := buildMinimalGeoSite(map[string][]string{"PRIVATE-TEST": {"selected.example"}})
	must0(t, os.WriteFile(filepath.Join(custom, name), override, 0o600))
	gf := &store.GeoFile{Name: name, Kind: string(geostore.KindGeoSite), Enabled: true, IsSystemOverride: true}
	must0(t, store.CreateGeoFile(f.ctx, f.s.st.DB, gf))
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	must0(t, store.UpsertNodeWarp(f.ctx, f.s.st.DB, &store.NodeWarp{
		NodeID: n.ID, Enabled: true, RuleMode: warp.RuleModeSelected, Rules: []string{"geosite:private-test"},
	}))
	must0(t, os.WriteFile(filepath.Join(base, name), buildMinimalGeoSite(map[string][]string{"BASE-ONLY": {"fallback.example"}}), 0o600))
	if err := f.s.DeleteGeoFile(f.ctx, ActorCLI, gf.ID); err == nil || !strings.Contains(err.Error(), "private-test") {
		t.Fatalf("delete with missing category: %v", err)
	}
	must(store.GetGeoFile(f.ctx, f.s.st.DB, gf.ID))
	must0(t, os.WriteFile(filepath.Join(base, name), override, 0o600))
	must0(t, f.s.DeleteGeoFile(f.ctx, ActorCLI, gf.ID))
}

func TestWarpAndGeoEndToEnd(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	node, _, err := svc.CreateNode(ctx, ActorCLI, NodeInput{Code: "nl", Name: "NL", Country: "NL"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeFacts(ctx, st.DB, node.ID, store.NodeFacts{Capabilities: []string{CapGeo, CapWarp}}); err != nil {
		t.Fatal(err)
	}

	// Serve a custom geosite.dat over local httptest.
	datV1 := buildMinimalGeoSite(map[string][]string{"OPENAI": {"openai.com", "chatgpt.com"}})
	datV2Missing := buildMinimalGeoSite(map[string][]string{"OTHER": {"example.org"}})
	serveV2 := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if serveV2 {
			_, _ = w.Write(datV2Missing)
			return
		}
		_, _ = w.Write(datV1)
	}))
	defer srv.Close()

	geoDir := filepath.Join(t.TempDir(), "geo")
	svc.Geo = geostore.New(geoDir, "", srv.Client())
	svc.WarpProvision = func(_ context.Context, _ int64, _, _ string, _ *warp.Credentials) (*warp.Credentials, error) {
		return &warp.Credentials{
			Transport:     warp.TransportWireGuard,
			CredMode:      "auto",
			DeviceID:      "dev-nl",
			AccessToken:   "tok-nl",
			AccountType:   "free",
			SecretKey:     "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			PublicKey:     "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=",
			PeerPublicKey: warp.DefaultPeerPublicKey,
			AddrV4:        "172.16.0.2/32",
			AddrV6:        "2606:4700:110::1/128",
			Reserved:      []int{1, 2, 3},
			Endpoint:      warp.DefaultEndpoint,
			MTU:           1280,
			Keepalive:     25,
		}, nil
	}

	// Add custom .dat file.
	gf, err := svc.AddGeoFile(ctx, ActorCLI, GeoFileAddInput{
		URL:        srv.URL + "/ai.dat",
		Name:       "ai.dat",
		Title:      "AI Rules",
		AutoUpdate: true,
	})
	if err != nil {
		t.Fatalf("AddGeoFile: %v", err)
	}
	if gf.Kind != "geosite" || gf.CategoriesCount != 1 {
		t.Fatalf("unexpected geofile: %+v", gf)
	}

	// Search by content and inspect category.
	hits, err := svc.SearchGeo(ctx, "chatgpt.com", "", "", "content", 10)
	if err != nil || len(hits) != 1 || hits[0].Rule != "ext-domain:ai.dat:openai" {
		t.Fatalf("unexpected SearchGeo content hits: %+v %v", hits, err)
	}
	det, err := svc.InspectGeoCategory(ctx, "ai.dat", "openai", "", "", 0, 50)
	if err != nil || det.Total != 2 {
		t.Fatalf("unexpected InspectGeoCategory: %+v %v", det, err)
	}

	// Enable WARP on node using the custom .dat rule (auto-provisions credentials).
	view, err := svc.SaveNodeWarp(ctx, ActorCLI, node.ID, NodeWarpInput{
		Enabled:   true,
		Transport: warp.TransportWireGuard,
		RuleMode:  warp.RuleModeSelected,
		Rules:     []string{"ext-domain:ai.dat:openai", "104.28.0.0/16"},
	})
	if err != nil {
		t.Fatalf("SaveNodeWarp: %v", err)
	}
	if !view.Enabled || !view.HasCredentials || view.AccountType != "free" {
		t.Fatalf("unexpected warp view: %+v", view)
	}

	// DesiredState must include VYNEL_WARP outbound, rules, and ai.dat asset.
	ds, err := svc.DesiredState(ctx, node.ID)
	if err != nil {
		t.Fatalf("DesiredState: %v", err)
	}
	if len(ds.GeoAssets) != 1 || ds.GeoAssets[0].Name != "ai.dat" {
		t.Fatalf("expected ai.dat in GeoAssets, got %+v", ds.GeoAssets)
	}
	if !strings.Contains(string(ds.Config), `"tag":"`+xrayconf.WarpTag+`"`) || !strings.Contains(string(ds.Config), `"noKernelTun":true`) {
		t.Fatalf("missing VYNEL_WARP in config: %s", ds.Config)
	}

	// Preview must mask secretKey and report outbound_warp / rule_warp origins.
	preview, _, origins, err := svc.NodeConfigPreview(ctx, node.ID, "")
	if err != nil {
		t.Fatalf("NodeConfigPreview: %v", err)
	}
	rawPreview, _ := json.Marshal(preview)
	if strings.Contains(string(rawPreview), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=") {
		t.Fatal("secretKey leaked in NodeConfigPreview")
	}
	hasOut, hasRule := false, false
	for _, o := range origins {
		if o.Kind == "outbound_warp" {
			hasOut = true
		}
		if o.Kind == "rule_warp" {
			hasRule = true
		}
	}
	if !hasOut || !hasRule {
		t.Fatalf("missing warp origins: %+v", origins)
	}

	// Deleting a geo file referenced by WARP must be rejected.
	if err := svc.DeleteGeoFile(ctx, ActorCLI, gf.ID); err == nil {
		t.Fatal("expected DeleteGeoFile to fail while referenced by node WARP")
	}

	// Refreshing with a file that dropped the used category must be rejected.
	serveV2 = true
	if _, err := svc.RefreshGeoFile(ctx, ActorCLI, gf.ID); err == nil {
		t.Fatal("expected RefreshGeoFile to fail when active category is missing")
	}

	// Fail-safe: if ai.dat disappears from disk (e.g. before restore finishes), DesiredState
	// reports a problem and skips WARP without failing the node config.
	_ = os.Remove(filepath.Join(geoDir, "ai.dat"))
	ds2, err := svc.DesiredState(ctx, node.ID)
	if err != nil {
		t.Fatalf("DesiredState missing asset: %v", err)
	}
	if len(ds2.Problems) == 0 {
		t.Fatal("expected problem when ai.dat is missing")
	}
	if strings.Contains(string(ds2.Config), xrayconf.WarpTag) {
		t.Fatal("expected WARP to be skipped when asset is missing")
	}

	// Client routing must reject server-only ext-domain: with friendly error.
	cr := DefaultClientRouting()
	cr.Proxy = []string{"ext-domain:ai.dat:openai"}
	if err := CheckClientRouting(&cr); err == nil || !strings.Contains(err.Error(), "WARP") {
		t.Fatalf("expected friendly error for ext-domain in client routing, got %v", err)
	}
}

func TestCheckNodeWarpAutoHealsWireGuardToMasque(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	node, _, err := svc.CreateNode(ctx, ActorCLI, NodeInput{Code: "ee", Name: "Estonia", Country: "EE"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeFacts(ctx, st.DB, node.ID, store.NodeFacts{Capabilities: []string{CapGeo, CapWarp}}); err != nil {
		t.Fatal(err)
	}
	svc.NodeConnected = func(int64) bool { return true }

	svc.WarpProvision = func(_ context.Context, _ int64, transport, _ string, _ *warp.Credentials) (*warp.Credentials, error) {
		if warp.IsMasqueTransport(transport) {
			return &warp.Credentials{
				Transport:     warp.TransportMasqueH3,
				CredMode:      "auto",
				DeviceID:      "masque-dev",
				AccessToken:   "masque-tok",
				AccountType:   "free",
				SecretKey:     "-----BEGIN PRIVATE KEY-----\nMIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQg\n-----END PRIVATE KEY-----\n",
				PeerPublicKey: "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----\n",
				AddrV4:        "172.16.0.2/32",
				AddrV6:        "2606:4700:110::2/128",
				Endpoint:      "162.159.198.2:443",
				MTU:           1280,
				Keepalive:     25,
			}, nil
		}
		return &warp.Credentials{
			Transport:     warp.TransportWireGuard,
			CredMode:      "auto",
			DeviceID:      "wg-dev",
			AccessToken:   "wg-tok",
			AccountType:   "free",
			SecretKey:     "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			PeerPublicKey: warp.DefaultPeerPublicKey,
			AddrV4:        "172.16.0.2/32",
			Endpoint:      warp.DefaultEndpoint,
			MTU:           1280,
			Keepalive:     25,
		}, nil
	}

	_, err = svc.SaveNodeWarp(ctx, ActorCLI, node.ID, NodeWarpInput{
		Enabled:   true,
		Transport: warp.TransportWireGuard,
		RuleMode:  warp.RuleModeSelected,
		Rules:     []string{"geosite:openai"},
	})
	if err != nil {
		t.Fatalf("SaveNodeWarp wireguard: %v", err)
	}

	// Simulate hoster blocking ALL UDP (WireGuard UDP 2408 + MASQUE H3 UDP 443), allowing only MASQUE H2 (TCP 443).
	svc.WarpCheck = func(_ context.Context, _ int64, req warp.CheckRequest) (*warp.CheckResult, error) {
		if req.Transport == warp.TransportMasqueH2 {
			return &warp.CheckResult{OK: true, Transport: warp.TransportMasqueH2, IP: "104.28.1.1", Colo: "TLL", WarpMode: "on", RTTMs: 18}, nil
		}
		return &warp.CheckResult{OK: false, Transport: req.Transport, Error: "TLS handshake timeout"}, nil
	}

	res, err := svc.CheckNodeWarp(ctx, node.ID)
	if err != nil {
		t.Fatalf("CheckNodeWarp: %v", err)
	}
	if !res.OK || res.Transport != warp.TransportMasqueH2 || res.Colo != "TLL" {
		t.Fatalf("expected auto-heal to masque-h2, got %+v", res)
	}

	view, err := svc.NodeWarp(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Transport != warp.TransportMasqueH2 || view.Endpoint != "162.159.198.2:443" || !view.LastCheckOK {
		t.Fatalf("expected persisted masque-h2 view, got %+v", view)
	}

	ds, err := svc.DesiredState(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ds.Config), `"protocol":"masque"`) || !strings.Contains(string(ds.Config), `"alpn":["h2"]`) {
		t.Fatalf("expected DesiredState to switch to masque h2, got: %s", ds.Config)
	}
}
