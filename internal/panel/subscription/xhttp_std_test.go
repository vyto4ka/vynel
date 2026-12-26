package subscription

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xray"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// xhttpStdEnv is one node with template E (standard XHTTP + REALITY) and one user.
type xhttpStdEnv struct {
	*env
	node *store.Node
	ni   *store.NodeInbound
}

func newXHTTPStdEnv(t *testing.T, values map[string]any, port int) *xhttpStdEnv {
	return newXHTTPEnv(t, "vless-xhttp-reality-std", values, port)
}

func newXHTTPEnv(t *testing.T, templateID string, values map[string]any, port int) *xhttpStdEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	node, _, err := svc.CreateNode(ctx, actor, service.NodeInput{Name: "Нидерланды", Country: "nl", Domain: "example.test"})
	if err != nil {
		t.Fatal(err)
	}
	prof, err := svc.CreateProfile(ctx, actor, service.ProfileInput{Name: "XHTTP " + templateID, TemplateID: templateID, Values: values})
	if err != nil {
		t.Fatal(err)
	}
	main, _ := svc.GroupByName(ctx, "Основная")
	if err := svc.GrantAccess(ctx, actor, main.ID, store.AccessProfile, prof.ID); err != nil {
		t.Fatal(err)
	}
	ni, err := svc.AttachProfile(ctx, actor, service.AttachInput{NodeID: node.ID, ProfileID: prof.ID, PortOverride: port})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetting(ctx, actor, service.SettingSubDomain, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	u, err := svc.CreateUser(ctx, actor, service.CreateUserInput{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return &xhttpStdEnv{env: &env{ctx: ctx, svc: svc, h: NewHandler(svc, nil), user: u}, node: node, ni: ni}
}

// The link of the standard template carries mode=auto, noGRPCHeader=true, xPaddingBytes=150-1040.
func TestXHTTPStdLink(t *testing.T) {
	e := newXHTTPStdEnv(t, nil, 0)
	var happCfgs []map[string]any
	if err := json.Unmarshal(e.get(e.path(), "Happ/3.1.0", "hw-1").Body.Bytes(), &happCfgs); err != nil || len(happCfgs) != 1 {
		t.Fatalf("happ json: %v", err)
	}
	validateXrayConfigInProcess(t, happCfgs[0])
	ls := links(t, e.get(e.path()+"/base64", "Happ/3.1.0", "hw-1"))
	if len(ls) != 1 {
		t.Fatalf("links %v", ls)
	}
	if keq := links(t, e.get(e.path(), "keqwrt/0.2.2 (Xray)", "hw-1")); len(keq) != 1 || keq[0] != ls[0] {
		t.Fatalf("keqwrt link mismatch: %v vs %v", keq, ls)
	}
	l := ls[0]
	for _, want := range []string{"@example.test:443", "encryption=none", "type=xhttp", "path=%2F", "mode=auto",
		"extra=%7B%22mode%22%3A%22auto%22%2C%22noGRPCHeader%22%3Atrue%2C%22xPaddingBytes%22%3A%22150-1040%22%7D",
		"security=reality", "sni=example.test", "fp=firefox", "pbk=", "sid="} {
		if !strings.Contains(l, want) {
			t.Fatalf("link lacks %q: %s", want, l)
		}
	}
	for _, nope := range []string{"flow=", "host="} {
		if strings.Contains(l, nope) {
			t.Fatalf("link has %q: %s", nope, l)
		}
	}
	// The client extra is the server extra: the template has no server-only keys.
	h, err := e.svc.HostFor(e.ctx, e.ni)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Extra) != 3 || h.Extra["mode"] != "auto" || h.Extra["noGRPCHeader"] != true || h.Extra["xPaddingBytes"] != "150-1040" {
		t.Fatalf("client extra %v", h.Extra)
	}

	// Mihomo 1.19+ gets xhttp-opts (the template opts in).
	rec := e.get(e.path(), "clash-verge/v2.2.3", "hw-1")
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Proxies) != 1 {
		t.Fatalf("mihomo: %v %s", err, rec.Body.String())
	}
	p := doc.Proxies[0]
	xo, _ := p["xhttp-opts"].(map[string]any)
	if p["network"] != "xhttp" || xo == nil {
		t.Fatalf("mihomo proxy %v", p)
	}
	if xo["path"] != "/" || xo["mode"] != "auto" || xo["no-grpc-header"] != true || xo["x-padding-bytes"] != "150-1040" {
		t.Fatalf("xhttp-opts %v", xo)
	}

	// Karing gets snake_case transport fields.
	krec := e.get(e.path(), "Karing/1.2.26.2934", "hw-1")
	var kdoc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(krec.Body.Bytes(), &kdoc); err != nil {
		t.Fatalf("karing: %v", err)
	}
	var tr map[string]any
	for _, ob := range kdoc.Outbounds {
		if ob["type"] == "vless" {
			tr, _ = ob["transport"].(map[string]any)
		}
	}
	if tr["mode"] != "auto" || tr["no_grpc_header"] != true || tr["x_padding_bytes"] != "150-1040" {
		t.Fatalf("karing transport %v", tr)
	}
}

// End to end on a real Xray: the node config for template E and the client config from the
// user's JSON subscription pass traffic in mode auto.
func TestXHTTPStdTrafficOnXray(t *testing.T) {
	bin := xraytest.Binary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	target := xraytest.TLSTarget(t, "example.test")
	origin := xraytest.Origin(t)
	serverPort, apiPort := xraytest.FreePort(t), xraytest.FreePort(t)
	e := newXHTTPStdEnv(t, map[string]any{"SELFSTEAL_PORT": target}, serverPort)
	if err := e.svc.SetSetting(ctx, actor, service.SettingXrayAPIPort, strconv.Itoa(apiPort)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetHostOverride(ctx, actor, e.ni.ID, map[string]any{"address": "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	ds, err := e.svc.DesiredState(ctx, e.node.ID)
	if err != nil || len(ds.Problems) != 0 {
		t.Fatalf("desired state: %v %v", err, ds.Problems)
	}
	server := xray.NewProcess(bin, filepath.Join(t.TempDir(), "server.json"), nil)
	defer server.Close()
	defer func() {
		if t.Failed() {
			t.Logf("xray server: %v", server.Tail())
		}
	}()
	var scfg map[string]any
	_ = json.Unmarshal(ds.Config, &scfg)
	// The base config blocks private IPs; the test origin is on 127.0.0.1.
	if rt, ok := scfg["routing"].(map[string]any); ok {
		var keep []any
		for _, r := range rt["rules"].([]any) {
			if b, _ := json.Marshal(r); !strings.Contains(string(b), "geoip:private") {
				keep = append(keep, r)
			}
		}
		rt["rules"] = keep
	}
	xraytest.OpenFreedom(scfg)
	if os.Getenv("XHTTP_DEBUG") != "" {
		scfg["log"] = map[string]any{"loglevel": "debug"}
	}
	sraw, _ := json.Marshal(scfg)
	if err := server.Apply(ctx, sraw); err != nil {
		t.Fatal(err)
	}
	// Users go in through the API, as the node agent does.
	api, err := xray.DialAPI("127.0.0.1:" + strconv.Itoa(apiPort))
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	if err := api.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	for _, in := range ds.Inbounds {
		for _, c := range ds.Users[in.Tag] {
			if err := api.AddVLESSUser(ctx, in.Tag, c.Email, c.ID, in.Flow); err != nil {
				t.Fatal(err)
			}
		}
	}

	var configs []map[string]any
	if err := json.Unmarshal(e.get(e.path()+"/json", "x", "hw-1").Body.Bytes(), &configs); err != nil || len(configs) != 1 {
		t.Fatalf("json subscription: %v", err)
	}
	cfg := configs[0]
	socks := xraytest.FreePort(t)
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	in["port"] = socks
	cfg["inbounds"] = []any{in}
	delete(cfg, "dns")
	delete(cfg, "routing") // geoip:private -> direct would bypass the proxy for the local origin
	xs := cfg["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
	if xs["mode"] != "auto" || xs["path"] != "/" {
		t.Fatalf("client xhttp settings %v", xs)
	}
	raw, _ := json.Marshal(cfg)
	xraytest.StartClient(t, bin, raw, socks)

	xraytest.Eventually(t, 15*time.Second, "fetch through standard XHTTP + REALITY", func() error {
		body, err := xraytest.Fetch(ctx, socks, origin)
		if err == nil && len(body) != xraytest.OriginSize {
			return errShort(len(body))
		}
		return err
	})
	// The bytes must have crossed the node, not a direct route.
	deltas, err := api.UserTrafficDeltas(ctx)
	if err != nil || len(deltas) != 1 || deltas[0].Downlink < xraytest.OriginSize {
		t.Fatalf("traffic did not go through the inbound: %+v %v", deltas, err)
	}
}

// vless-xhttp-tls defaults to mode=stream-up (not auto, which falls back to packet-up on plain TLS),
// noGRPCHeader=true, and xPaddingBytes=150-1040 across all subscription formats.
func TestXHTTPTLSDefaultLink(t *testing.T) {
	e := newXHTTPEnv(t, "vless-xhttp-tls", nil, 0)

	var happCfgs []map[string]any
	if err := json.Unmarshal(e.get(e.path(), "Happ/3.1.0", "hw-1").Body.Bytes(), &happCfgs); err != nil || len(happCfgs) != 1 {
		t.Fatalf("happ json: %v", err)
	}
	validateXrayConfigInProcess(t, happCfgs[0])
	xs := happCfgs[0]["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
	extra, _ := xs["extra"].(map[string]any)
	if xs["mode"] != "stream-up" || extra["mode"] != "stream-up" || extra["noGRPCHeader"] != true || extra["xPaddingBytes"] != "150-1040" {
		t.Fatalf("happ xhttpSettings %v", xs)
	}

	var xrayCfgs []map[string]any
	if err := json.Unmarshal(e.get(e.path()+"/json", "x", "hw-1").Body.Bytes(), &xrayCfgs); err != nil || len(xrayCfgs) != 1 {
		t.Fatalf("xray json: %v", err)
	}
	validateXrayConfigInProcess(t, xrayCfgs[0])
	xxs := xrayCfgs[0]["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
	if xxs["mode"] != "stream-up" {
		t.Fatalf("xray xhttpSettings %v", xxs)
	}

	ls := links(t, e.get(e.path()+"/base64", "Happ/3.1.0", "hw-1"))
	if len(ls) != 1 {
		t.Fatalf("links %v", ls)
	}
	if keq := links(t, e.get(e.path(), "keqwrt/0.2.2 (Xray)", "hw-1")); len(keq) != 1 || keq[0] != ls[0] {
		t.Fatalf("keqwrt mismatch: %v vs %v", keq, ls)
	}
	u, err := url.Parse(ls[0])
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("type") != "xhttp" || q.Get("security") != "tls" || q.Get("mode") != "stream-up" {
		t.Fatalf("link query %v", q)
	}
	var linkExtra map[string]any
	if err := json.Unmarshal([]byte(q.Get("extra")), &linkExtra); err != nil {
		t.Fatalf("link extra: %v", err)
	}
	if linkExtra["mode"] != "stream-up" || linkExtra["noGRPCHeader"] != true || linkExtra["xPaddingBytes"] != "150-1040" {
		t.Fatalf("link extra %v", linkExtra)
	}

	var mdoc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(e.get(e.path(), "clash-verge/v2.2.3", "hw-1").Body.Bytes(), &mdoc); err != nil || len(mdoc.Proxies) != 1 {
		t.Fatalf("mihomo: %v", err)
	}
	xo, _ := mdoc.Proxies[0]["xhttp-opts"].(map[string]any)
	if xo["mode"] != "stream-up" || xo["no-grpc-header"] != true || xo["x-padding-bytes"] != "150-1040" {
		t.Fatalf("mihomo xhttp-opts %v", xo)
	}

	var kdoc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(e.get(e.path(), "Karing/1.2.26.2934", "hw-1").Body.Bytes(), &kdoc); err != nil {
		t.Fatalf("karing: %v", err)
	}
	var tr map[string]any
	for _, ob := range kdoc.Outbounds {
		if ob["type"] == "vless" {
			tr, _ = ob["transport"].(map[string]any)
		}
	}
	if tr["mode"] != "stream-up" || tr["no_grpc_header"] != true || tr["x_padding_bytes"] != "150-1040" {
		t.Fatalf("karing transport %v", tr)
	}
}

// When server xhttpSettings.mode is "auto" and client extra specifies mode + noGRPCHeader +
// xPaddingBytes + xmux (via host override or DeriveHostFromInbound), outer mode must sync to
// extra.mode so Xray's SplitHTTPConfig.Build does not overwrite extra.mode back to "auto".
func TestXHTTPExtraModeSyncAndXmux(t *testing.T) {
	cases := []struct {
		name          string
		mode          string
		xmux          map[string]any
		wantMihomoKey string
		wantMihomoVal string
		wantKaringKey string
		wantKaringVal string
	}{
		{
			name: "stream-up-maxConcurrency",
			mode: "stream-up",
			xmux: map[string]any{
				"maxConcurrency":   "2",
				"hMaxRequestTimes": "600-900",
				"hMaxReusableSecs": "1800-3000",
			},
			wantMihomoKey: "max-concurrency", wantMihomoVal: "2",
			wantKaringKey: "max_concurrency", wantKaringVal: "2",
		},
		{
			name: "stream-one-maxConnections",
			mode: "stream-one",
			xmux: map[string]any{
				"maxConnections":   "6",
				"hMaxRequestTimes": "600-900",
				"hMaxReusableSecs": "1800-3000",
			},
			wantMihomoKey: "max-connections", wantMihomoVal: "6",
			wantKaringKey: "max_connections", wantKaringVal: "6",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			extra := map[string]any{
				"mode":          tc.mode,
				"noGRPCHeader":  true,
				"xPaddingBytes": "150-1040",
				"xmux":          tc.xmux,
			}

			// Path 1: template-based HostFor with xhttp_client_extra override.
			e := newXHTTPStdEnv(t, nil, 0)
			if err := e.svc.SetHostOverride(e.ctx, actor, e.ni.ID, map[string]any{
				"xhttp_client_extra": extra,
			}); err != nil {
				t.Fatal(err)
			}

			// Happ JSON + Xray core validation.
			var happCfgs []map[string]any
			if err := json.Unmarshal(e.get(e.path(), "Happ/3.1.0", "hw-1").Body.Bytes(), &happCfgs); err != nil || len(happCfgs) != 1 {
				t.Fatalf("happ json: %v", err)
			}
			validateXrayConfigInProcess(t, happCfgs[0])
			hxs := happCfgs[0]["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
			if hxs["mode"] != tc.mode {
				t.Fatalf("happ outer mode = %v, want %q", hxs["mode"], tc.mode)
			}

			// Xray JSON.
			var xrayCfgs []map[string]any
			if err := json.Unmarshal(e.get(e.path()+"/json", "x", "hw-1").Body.Bytes(), &xrayCfgs); err != nil || len(xrayCfgs) != 1 {
				t.Fatalf("xray json: %v", err)
			}
			validateXrayConfigInProcess(t, xrayCfgs[0])
			xxs := xrayCfgs[0]["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
			if xxs["mode"] != tc.mode {
				t.Fatalf("xray outer mode = %v, want %q", xxs["mode"], tc.mode)
			}

			// vless:// and keqwrt.
			ls := links(t, e.get(e.path()+"/base64", "Happ/3.1.0", "hw-1"))
			if keq := links(t, e.get(e.path(), "keqwrt/0.2.2 (Xray)", "hw-1")); len(keq) != 1 || keq[0] != ls[0] {
				t.Fatalf("keqwrt mismatch: %v vs %v", keq, ls)
			}
			u, err := url.Parse(ls[0])
			if err != nil {
				t.Fatal(err)
			}
			if u.Query().Get("mode") != tc.mode {
				t.Fatalf("link mode = %q, want %q", u.Query().Get("mode"), tc.mode)
			}

			// Mihomo YAML.
			var mdoc struct {
				Proxies []map[string]any `yaml:"proxies"`
			}
			if err := yaml.Unmarshal(e.get(e.path(), "clash-verge/v2.2.3", "hw-1").Body.Bytes(), &mdoc); err != nil || len(mdoc.Proxies) != 1 {
				t.Fatalf("mihomo: %v", err)
			}
			xo, _ := mdoc.Proxies[0]["xhttp-opts"].(map[string]any)
			rs, _ := xo["reuse-settings"].(map[string]any)
			if xo["mode"] != tc.mode || xo["no-grpc-header"] != true || xo["x-padding-bytes"] != "150-1040" ||
				rs[tc.wantMihomoKey] != tc.wantMihomoVal || rs["h-max-request-times"] != "600-900" || rs["h-max-reusable-secs"] != "1800-3000" {
				t.Fatalf("mihomo xhttp-opts %v", xo)
			}

			// Karing JSON.
			var kdoc struct {
				Outbounds []map[string]any `json:"outbounds"`
			}
			if err := json.Unmarshal(e.get(e.path(), "Karing/1.2.26.2934", "hw-1").Body.Bytes(), &kdoc); err != nil {
				t.Fatalf("karing: %v", err)
			}
			var tr map[string]any
			for _, ob := range kdoc.Outbounds {
				if ob["type"] == "vless" {
					tr, _ = ob["transport"].(map[string]any)
				}
			}
			kxm, _ := tr["xmux"].(map[string]any)
			if tr["mode"] != tc.mode || tr["no_grpc_header"] != true || tr["x_padding_bytes"] != "150-1040" ||
				kxm[tc.wantKaringKey] != tc.wantKaringVal || kxm["h_max_request_times"] != "600-900" || kxm["h_max_reusable_secs"] != "1800-3000" {
				t.Fatalf("karing transport %v", tr)
			}

			// Path 2: DeriveHostFromInbound (node_config mode) with server mode="auto" and extra.mode set.
			node := &store.Node{Code: "nl", Name: "NL", Country: "nl", Domain: "example.test"}
			ri := &xrayconf.RenderedInbound{
				Tag:      "vless-xhttp",
				Protocol: "vless",
				Inbound: map[string]any{
					"port":     443,
					"protocol": "vless",
					"streamSettings": map[string]any{
						"network":  "xhttp",
						"security": "tls",
						"tlsSettings": map[string]any{
							"serverName": "example.test",
							"alpn":       []any{"h2", "http/1.1"},
						},
						"xhttpSettings": map[string]any{
							"path":  "/api/stream",
							"mode":  "auto",
							"extra": extra,
						},
					},
				},
			}
			dh, err := service.DeriveHostFromInbound(node, "203.0.113.10", ri, nil, 1, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if dh.Mode != tc.mode {
				t.Fatalf("DeriveHostFromInbound Mode = %q, want %q", dh.Mode, tc.mode)
			}
		})
	}
}

func TestXHTTPNumberFormattingAndXmuxConflict(t *testing.T) {
	// Numbers decoded via json.Unmarshal arrive as float64; values >= 1e6 must not turn into "1e+06".
	h := service.Host{
		Tag: "x1", Remark: "NL", Protocol: "vless", Network: "xhttp", Security: "tls",
		Address: "example.test", Port: 443, SNI: "example.test", Path: "/api/stream", Mode: "stream-up", Mihomo: true,
		Extra: map[string]any{
			"xPaddingBytes":      float64(1000000),
			"scMaxEachPostBytes": float64(2000000),
			"xmux": map[string]any{
				"maxConcurrency":   "0",
				"maxConnections":   float64(6),
				"hMaxReusableSecs": float64(1000000),
				"hKeepAlivePeriod": float64(30),
			},
			"downloadSettings": map[string]any{
				"address":  "dl.example.test",
				"port":     443,
				"security": "tls",
				"xhttpSettings": map[string]any{
					"path": "/dl",
					"extra": map[string]any{
						"xmux": map[string]any{
							"maxConcurrency": float64(2),
							"maxConnections": float64(6),
						},
					},
				},
			},
		},
	}

	xo := mihomoXHTTP(h)
	if xo["x-padding-bytes"] != "1000000" || xo["sc-max-each-post-bytes"] != "2000000" {
		t.Fatalf("mihomo number formatting: %v", xo)
	}
	rs, _ := xo["reuse-settings"].(map[string]any)
	if rs["max-connections"] != "6" || rs["max-concurrency"] != nil || rs["h-max-reusable-secs"] != "1000000" {
		t.Fatalf("mihomo reuse-settings: %v", rs)
	}
	ds, _ := xo["download-settings"].(map[string]any)
	drs, _ := ds["reuse-settings"].(map[string]any)
	if drs["max-concurrency"] != "2" || drs["max-connections"] != nil {
		t.Fatalf("mihomo download reuse-settings conflict: %v", drs)
	}

	kt := karingXHTTP(h)
	if kt["x_padding_bytes"] != "1000000" || kt["sc_max_each_post_bytes"] != "2000000" {
		t.Fatalf("karing number formatting: %v", kt)
	}
	kxm, _ := kt["xmux"].(map[string]any)
	if kxm["max_connections"] != "6" || kxm["max_concurrency"] != nil || kxm["h_max_reusable_secs"] != "1000000" {
		t.Fatalf("karing xmux: %v", kxm)
	}
	kdl, _ := kt["download"].(map[string]any)
	kdlxm, _ := kdl["xmux"].(map[string]any)
	if kdlxm["max_concurrency"] != "2" || kdlxm["max_connections"] != nil {
		t.Fatalf("karing download xmux conflict: %v", kdlxm)
	}
}
