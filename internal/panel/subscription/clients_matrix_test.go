package subscription

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func (e *env) req(path, ua, hwid string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	if hwid != "" {
		r.Header.Set("x-hwid", hwid)
	}
	return r
}

// TestAllClientsSubscriptionMatrix verifies format detection, headers, routing delivery,
// server ordering, custom remarks, hidden server handling, and client-core validity across
// all supported client applications (INCY, Happ, KeqDroid, v2RayTun, v2rayNG, v2rayN,
// Clash Verge, FlClashX, Stash, sing-box SFA, Karing, Hiddify, Streisand, Shadowrocket).
func TestAllClientsSubscriptionMatrix(t *testing.T) {
	f := newBalancerFixture(t)
	if err := f.e.svc.GrantAccess(f.e.ctx, actor, f.mainGrp.ID, store.AccessAll, 0); err != nil {
		t.Fatal(err)
	}

	// Rich routing profile exercising every category (RU direct, ads block, torrent, custom domain/IP/process, DNS, fragment).
	r := service.DefaultClientRouting()
	r.RUDirect = true
	r.RUDirectIP = true
	r.BlockAds = true
	r.Torrent = "direct"
	r.DNSDirect = []string{"77.88.8.8", "https://common.dot.dns.yandex.net/dns-query"}
	r.DNSProxy = []string{"https://cloudflare-dns.com/dns-query"}
	r.Direct = []string{"corp.local", "198.51.100.0/24", "process:Steam.exe"}
	r.Proxy = []string{"openai.com", "203.0.113.10", "process:Discord.exe"}
	r.Block = []string{"ads.bad.example", "192.0.2.0/24"}
	r.Fragment = service.ClientFragment{Enabled: true, Packets: "tlshello", Length: "10-20", Delay: "5-15"}
	if err := f.e.svc.SetClientRouting(f.e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}
	if err := f.e.svc.SetSubBasics(f.e.ctx, actor, service.SubBasics{
		Title:       "Vynel Test VPN",
		UpdateHours: 6,
		SupportURL:  "https://t.me/vynel_support",
		Announce:    "Тестовое объявление",
		AnnounceURL: "https://t.me/vynel_news",
	}); err != nil {
		t.Fatal(err)
	}

	// Add a client-side balancer and an external subscription (with both VLESS and raw VMess).
	bal, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "Europe Auto", Remark: "🇪🇺 Европа Авто", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.nlReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawVMess := "vmess://eyJ2IjoiMiIsInBzIjoiRXh0IFZNZXNzIiwiYWRkIjoiZXh0LmV4YW1wbGUuY29tIiwicG9ydCI6IjQ0MyIsImlkIjoiMTExMTExMTEtMjIyMi00MzMzLTg0NDQtNTU1NTU1NTU1NTU1IiwiYWlkIjoiMCIsIm5ldCI6IndzIiwidHlwZSI6Im5vbmUiLCJob3N0IjoiZXh0LmV4YW1wbGUuY29tIiwicGF0aCI6Ii93cyIsInRscyI6InRscyJ9"
	ext, err := f.e.svc.CreateExternalSub(f.e.ctx, actor, service.ExternalSubInput{
		Name: "Partner Sub", URL: rawVMess, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
		GroupID: f.mainGrp.ID, Kind: store.GrantExternal, RefID: ext.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// Custom server ordering & custom remarks via «Подписка → Серверы».
	if err := f.e.svc.SetSubServers(f.e.ctx, actor, []service.SubServerEdit{
		{Key: service.SubKeyBalancer(bal.ID), Remark: "🇪🇺 Европа Авто"},
		{Key: service.SubKeyNodeInbound(f.deReal.ID), Remark: "🇩🇪 Берлин Основной"},
		{Key: service.SubKeyCascade(f.cascade.ID), Remark: "🛡️ Каскад NL-DE"},
		{Key: service.SubKeyNodeInbound(f.nlReal.ID), Remark: "🇳🇱 Амстердам"},
		{Key: service.SubKeyNodeInbound(f.fiHy2.ID), Remark: "🇫🇮 Хельсинки Hy2"},
		{Key: service.SubKeyNodeInbound(f.nlXHTTP.ID), Remark: "🇳🇱 Амстердам XHTTP"},
		{Key: service.SubKeyExternal(ext.ID)},
	}); err != nil {
		t.Fatal(err)
	}

	checkCommonHeaders := func(t *testing.T, w *httptest.ResponseRecorder, wantTitle bool) {
		t.Helper()
		if w.Code != 200 {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("Subscription-Userinfo"), "download=") {
			t.Fatalf("missing Subscription-Userinfo: %v", w.Header())
		}
		if w.Header().Get("Profile-Update-Interval") != "6" {
			t.Fatalf("Profile-Update-Interval = %q, want 6", w.Header().Get("Profile-Update-Interval"))
		}
		if wantTitle && !strings.HasPrefix(w.Header().Get("Profile-Title"), "base64:") {
			t.Fatalf("Profile-Title missing base64 prefix: %q", w.Header().Get("Profile-Title"))
		}
	}

	// Helper to assert Happ / INCY decoded Routing header content.
	assertHappOrIncyRouting := func(t *testing.T, hdr, wantKind, wantScheme string) {
		t.Helper()
		if !strings.HasPrefix(hdr, wantScheme+"://routing/onadd/") {
			t.Fatalf("Routing header = %q, want prefix %s://routing/onadd/", hdr, wantScheme)
		}
		raw, kind, ok := DecodeRoutingHeader(hdr)
		if !ok || kind != wantKind {
			t.Fatalf("DecodeRoutingHeader failed: ok=%v kind=%q want=%q", ok, kind, wantKind)
		}
		p := raw.(map[string]any)
		toStrs := func(k string) []string {
			arr, _ := p[k].([]any)
			out := make([]string, 0, len(arr))
			for _, v := range arr {
				out = append(out, v.(string))
			}
			return out
		}
		directSites := toStrs("DirectSites")
		directIP := toStrs("DirectIp")
		proxySites := toStrs("ProxySites")
		proxyIP := toStrs("ProxyIp")
		blockSites := toStrs("BlockSites")
		blockIP := toStrs("BlockIp")
		if !contains(directSites, "geosite:category-ru") || !contains(directSites, "domain:corp.local") {
			t.Fatalf("%s DirectSites missing expected entries: %v", wantKind, directSites)
		}
		if !contains(directIP, "geoip:private") || !contains(directIP, "geoip:ru") || !contains(directIP, "198.51.100.0/24") {
			t.Fatalf("%s DirectIp missing expected entries: %v", wantKind, directIP)
		}
		if !contains(proxySites, "domain:openai.com") || !contains(proxyIP, "203.0.113.10") {
			t.Fatalf("%s Proxy lists mismatch: sites=%v ip=%v", wantKind, proxySites, proxyIP)
		}
		if !contains(blockSites, "geosite:category-ads-all") || !contains(blockSites, "domain:ads.bad.example") || !contains(blockIP, "192.0.2.0/24") {
			t.Fatalf("%s Block lists mismatch: sites=%v ip=%v", wantKind, blockSites, blockIP)
		}
		if p["DomesticDNSType"] != "DoU" || p["DomesticDNSIP"] != "77.88.8.8" {
			t.Fatalf("%s DomesticDNS mismatch: %v", wantKind, p)
		}
		if p["RemoteDNSType"] != "DoH" || p["RemoteDNSIP"] != "1.1.1.1" {
			t.Fatalf("%s RemoteDNS mismatch: %v", wantKind, p)
		}
		dnsHosts, _ := p["DnsHosts"].(map[string]any)
		if dnsHosts["cloudflare-dns.com"] != "1.1.1.1" {
			t.Fatalf("%s DnsHosts missing cloudflare-dns.com bootstrap: %v", wantKind, dnsHosts)
		}
		if p["RouteOrder"] != "block-proxy-direct" {
			t.Fatalf("%s RouteOrder = %v, want block-proxy-direct", wantKind, p["RouteOrder"])
		}
	}

	assertURIRemarksOrder := func(t *testing.T, uris []string, wantPrefix []string) {
		t.Helper()
		var got []string
		for _, line := range uris {
			if strings.HasPrefix(line, "vmess://") {
				got = append(got, "vmess")
				continue
			}
			u, err := url.Parse(line)
			if err != nil {
				t.Fatalf("invalid URI %q: %v", line, err)
			}
			got = append(got, u.Fragment)
		}
		if len(got) < len(wantPrefix) {
			t.Fatalf("too few URIs: got %v, want prefix %v", got, wantPrefix)
		}
		for i, want := range wantPrefix {
			if got[i] != want {
				t.Fatalf("URI #%d remark = %q, want %q (all: %v)", i, got[i], want, got)
			}
		}
	}

	// ---- 1. INCY (base64 default + Xray JSON /json) ----
	t.Run("INCY_base64", func(t *testing.T) {
		w := f.e.get(f.e.path(), "INCY/3.6.5", "incy-b64")
		checkCommonHeaders(t, w, true)
		assertHappOrIncyRouting(t, w.Header().Get("Routing"), "incy", "incy")
		if w.Header().Get("fragmentation-enable") != "true" || w.Header().Get("fragmentation-packets") != "tlshello" ||
			w.Header().Get("fragmentation-length") != "10-20" || w.Header().Get("fragmentation-interval") != "5-15" {
			t.Fatalf("INCY missing fragmentation headers: %v", w.Header())
		}
		uris := decodeB64Links(t, w.Body.String())
		assertURIRemarksOrder(t, uris, []string{"🇩🇪 Берлин Основной · alice", "🛡️ Каскад NL-DE", "🇳🇱 Амстердам", "🇫🇮 Хельсинки Hy2", "🇳🇱 Амстердам XHTTP"})
	})

	t.Run("INCY_xray_json", func(t *testing.T) {
		w := f.e.get(f.e.path()+"/json", "INCY/3.6.5", "incy-json")
		checkCommonHeaders(t, w, true)
		// INCY receives Routing header in JSON mode too (for Tunnel DNS / Trimmed GEO).
		assertHappOrIncyRouting(t, w.Header().Get("Routing"), "incy", "incy")
		var cfgs []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &cfgs); err != nil || len(cfgs) < 5 {
			t.Fatalf("INCY /json invalid: err=%v count=%d", err, len(cfgs))
		}
		if cfgs[0]["remarks"] != "🇪🇺 Европа Авто · alice" || cfgs[1]["remarks"] != "🇩🇪 Берлин Основной" || cfgs[2]["remarks"] != "🛡️ Каскад NL-DE" {
			t.Fatalf("INCY /json order mismatch: %v, %v, %v", cfgs[0]["remarks"], cfgs[1]["remarks"], cfgs[2]["remarks"])
		}
		for i, cfg := range cfgs {
			validateXrayConfigInProcess(t, cfg)
			raw, _ := json.Marshal(cfg)
			if !strings.Contains(string(raw), "domain:openai.com") || !strings.Contains(string(raw), "domain:corp.local") || !strings.Contains(string(raw), "domain:ads.bad.example") {
				t.Fatalf("INCY /json config #%d missing routing rules", i)
			}
		}
	})

	// ---- 2. Happ (Happ JSON default + /base64 links + /json Xray JSON) ----
	t.Run("Happ_json_and_base64", func(t *testing.T) {
		wHapp := f.e.get(f.e.path(), "Happ/4.8.0", "happ-default")
		checkCommonHeaders(t, wHapp, true)
		assertHappOrIncyRouting(t, wHapp.Header().Get("Routing"), "happ", "happ")
		var happCfgs []map[string]any
		if err := json.Unmarshal(wHapp.Body.Bytes(), &happCfgs); err != nil || len(happCfgs) < 6 {
			t.Fatalf("Happ default JSON invalid: err=%v count=%d", err, len(happCfgs))
		}
		if happCfgs[0]["remarks"] != "🇪🇺 Европа Авто · alice" || happCfgs[0]["stats"] == nil {
			t.Fatalf("Happ balancer config must include stats:{} and remarks: %+v", happCfgs[0])
		}
		hasVMess := false
		for i, cfg := range happCfgs {
			validateXrayConfigInProcess(t, cfg)
			raw, _ := json.Marshal(cfg)
			s := string(raw)
			for _, want := range []string{"geosite:category-ru", "geoip:ru", "domain:openai.com", "domain:corp.local", "domain:ads.bad.example"} {
				if !strings.Contains(s, want) {
					t.Fatalf("Happ JSON config #%d missing routing rule %q", i, want)
				}
			}
			if strings.Contains(s, `"protocol":"vmess"`) {
				hasVMess = true
			}
		}
		if !hasVMess {
			t.Fatal("Happ JSON did not convert external raw vmess:// into an Xray outbound")
		}

		w := f.e.get(f.e.path()+"/base64", "Happ/4.8.0", "happ-b64")
		checkCommonHeaders(t, w, true)
		assertHappOrIncyRouting(t, w.Header().Get("Routing"), "happ", "happ")
		if w.Header().Get("fragmentation-enable") != "true" {
			t.Fatalf("Happ /base64 missing fragmentation-enable: %v", w.Header())
		}
		wJSON := f.e.get(f.e.path()+"/json", "Happ/4.8.0", "happ-json")
		checkCommonHeaders(t, wJSON, true)
		assertHappOrIncyRouting(t, wJSON.Header().Get("Routing"), "happ", "happ")
		var cfgs []map[string]any
		if err := json.Unmarshal(wJSON.Body.Bytes(), &cfgs); err != nil || len(cfgs) < 5 {
			t.Fatalf("Happ /json invalid: %v", err)
		}
		for _, cfg := range cfgs {
			validateXrayConfigInProcess(t, cfg)
		}
	})

	// ---- 3. KeqDroid (base64 + mixed Xray JSON via rule) ----
	t.Run("KeqDroid_base64_and_mixed", func(t *testing.T) {
		w := f.e.get(f.e.path(), "keqdroid/0.39.3", "keq-b64")
		checkCommonHeaders(t, w, true)
		raw, kind, ok := DecodeRoutingHeader(w.Header().Get("Routing"))
		if !ok || kind != "keqdroid" {
			t.Fatalf("KeqDroid Routing decode failed: ok=%v kind=%q hdr=%q", ok, kind, w.Header().Get("Routing"))
		}
		doc := raw.(map[string]any)
		rulesJSON, _ := json.Marshal(doc["rules"])
		if !strings.Contains(string(rulesJSON), "domain:openai.com") || !strings.Contains(string(rulesJSON), "geosite:category-ru") {
			t.Fatalf("KeqDroid Routing missing rules: %s", rulesJSON)
		}

		// Switch KeqDroid rule to xray to exercise KeqMixed (JSON balancer + JSON hosts + raw vmess://).
		rules, _ := f.e.svc.SubRules(f.e.ctx)
		savedRules := append([]service.SubRule(nil), rules...)
		for i := range rules {
			if strings.Contains(rules[i].Pattern, "keqdroid") {
				rules[i].Format = "xray"
			}
		}
		if err := f.e.svc.SetSubRules(f.e.ctx, actor, rules); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.e.svc.SetSubRules(f.e.ctx, actor, savedRules) }()

		wMix := f.e.get(f.e.path(), "keqdroid/0.39.3", "keq-mix")
		checkCommonHeaders(t, wMix, true)
		if _, kind, ok := DecodeRoutingHeader(wMix.Header().Get("Routing")); !ok || kind != "keqdroid" {
			t.Fatalf("KeqDroid mixed mode missing Routing header: ok=%v kind=%q", ok, kind)
		}
		lines := strings.Split(strings.TrimSpace(wMix.Body.String()), "\n")
		if len(lines) < 6 {
			t.Fatalf("KeqMixed expected >=6 lines, got %d", len(lines))
		}
		var firstCfg map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &firstCfg); err != nil || firstCfg["remarks"] != "🇪🇺 Европа Авто · alice" {
			t.Fatalf("KeqMixed line 0 must be balancer JSON: %v\n%s", err, lines[0])
		}
		validateXrayConfigInProcess(t, firstCfg)
		if !strings.HasPrefix(lines[6], "vmess://") {
			t.Fatalf("KeqMixed line 6 should preserve raw vmess:// link at ordered position: %s", lines[6])
		}
	})

	// ---- 4. v2RayTun (base64 with fm= & Routing + /json with balancer) ----
	t.Run("v2RayTun", func(t *testing.T) {
		w := f.e.get(f.e.path(), "v2RayTun/5.25.82", "v2t-1")
		checkCommonHeaders(t, w, true)
		raw, kind, ok := DecodeRoutingHeader(w.Header().Get("Routing"))
		if !ok || kind != "v2raytun" {
			t.Fatalf("v2RayTun Routing decode failed: ok=%v kind=%q", ok, kind)
		}
		doc := raw.(map[string]any)
		for _, item := range doc["rules"].([]any) {
			rm := item.(map[string]any)
			if rm["domain"] != nil && rm["ip"] != nil {
				t.Fatalf("v2RayTun rule must not AND domain + ip: %v", rm)
			}
		}
		uris := decodeB64Links(t, w.Body.String())
		if !strings.Contains(uris[0], "fm=") {
			t.Fatalf("v2RayTun VLESS link missing fm= fragment param: %s", uris[0])
		}
		wJSON := f.e.get(f.e.path()+"/json", "v2RayTun/5.25.82", "v2t-2")
		var cfgs []map[string]any
		if err := json.Unmarshal(wJSON.Body.Bytes(), &cfgs); err != nil || len(cfgs) < 5 {
			t.Fatalf("v2RayTun /json failed: %v", err)
		}
		validateXrayConfigInProcess(t, cfgs[0])
	})

	// ---- 5. Mihomo family: Clash Verge, FlClashX, Stash ----
	for _, ua := range []string{"clash-verge/v2.2.3", "FlClashX/0.5.8 core/1.19.34", "Stash/2.6"} {
		t.Run("Mihomo_"+ua, func(t *testing.T) {
			w := f.e.get(f.e.path(), ua, "")
			checkCommonHeaders(t, w, true)
			if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment;") {
				t.Fatalf("%s missing Content-Disposition: %v", ua, w.Header())
			}
			var doc map[string]any
			if err := yaml.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatalf("%s invalid YAML: %v", ua, err)
			}
			rulesRaw, _ := yaml.Marshal(doc["rules"])
			rulesStr := string(rulesRaw)
			for _, want := range []string{"DOMAIN-SUFFIX,openai.com,VPN", "DOMAIN-SUFFIX,corp.local,DIRECT", "DOMAIN-SUFFIX,ads.bad.example,REJECT", "PROCESS-NAME,Discord.exe,VPN", "MATCH,VPN"} {
				if !strings.Contains(rulesStr, want) {
					t.Fatalf("%s missing Mihomo rule %q:\n%s", ua, want, rulesStr)
				}
			}
			if doc["dns"] == nil {
				t.Fatalf("%s missing dns section", ua)
			}
		})
	}

	// ---- 6. sing-box family: SFA & sing-box CLI ----
	for _, ua := range []string{"SFA/1.14.0", "sing-box 1.12.0"} {
		t.Run("SingBox_"+ua, func(t *testing.T) {
			w := f.e.get(f.e.path(), ua, "")
			checkCommonHeaders(t, w, true)
			var doc map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatalf("%s invalid JSON: %v", ua, err)
			}
			raw := w.Body.String()
			for _, want := range []string{`"urltest"`, `"🇪🇺 Европа Авто · alice"`, `"openai.com"`, `"corp.local"`, `"ads.bad.example"`, `"Discord.exe"`, `"Steam.exe"`, `"bittorrent"`, `"dns-proxy"`} {
				if !strings.Contains(raw, want) {
					t.Fatalf("%s sing-box output missing %s", ua, want)
				}
			}
		})
	}

	// ---- 7. Karing (1.2.26+ with XHTTP and remote /karing-rules/* endpoints) ----
	t.Run("Karing_1_2_26_and_rulesets", func(t *testing.T) {
		w := f.e.get(f.e.path(), "karing/1.2.26.2934", "kr-26")
		checkCommonHeaders(t, w, true)
		var doc map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatalf("Karing JSON: %v", err)
		}
		route := doc["route"].(map[string]any)
		sets := route["rule_set"].([]any)
		checkedLocalSets := 0
		for _, item := range sets {
			rs := item.(map[string]any)
			u, _ := rs["url"].(string)
			if !strings.Contains(u, "/karing-rules/") {
				continue
			}
			parsed, err := url.Parse(u)
			if err != nil {
				t.Fatalf("bad karing rule_set url %q: %v", u, err)
			}
			rw := f.e.get(parsed.Path, "karing/1.2.26.2934", "")
			if rw.Code != 200 {
				t.Fatalf("GET %s = %d", parsed.Path, rw.Code)
			}
			var src struct {
				Version int              `json:"version"`
				Rules   []map[string]any `json:"rules"`
			}
			if err := json.Unmarshal(rw.Body.Bytes(), &src); err != nil || src.Version != 3 || len(src.Rules) == 0 {
				t.Fatalf("invalid karing source rule-set %s: %v %s", parsed.Path, err, rw.Body.String())
			}
			checkedLocalSets++
		}
		if checkedLocalSets < 4 {
			t.Fatalf("expected >=4 panel-hosted karing rule sets (block/proxy/private/direct/final), got %d", checkedLocalSets)
		}
	})

	// ---- 8. Pure base64 link clients: v2rayNG, v2rayN, Hiddify, Streisand, Shadowrocket ----
	for _, ua := range []string{"v2rayNG/2.2.6", "v2rayN/7.19.3", "Hiddify/4.1.1 (android)", "Streisand/1.6.76", "Shadowrocket/2.2"} {
		t.Run("Base64_"+ua, func(t *testing.T) {
			w := f.e.get(f.e.path(), ua, "b64-"+ua)
			checkCommonHeaders(t, w, true)
			if w.Header().Get("Routing") != "" {
				t.Fatalf("%s should not receive automatic provider Routing header: %q", ua, w.Header().Get("Routing"))
			}
			uris := decodeB64Links(t, w.Body.String())
			assertURIRemarksOrder(t, uris, []string{"🇩🇪 Берлин Основной · alice", "🛡️ Каскад NL-DE", "🇳🇱 Амстердам", "🇫🇮 Хельсинки Hy2", "🇳🇱 Амстердам XHTTP"})
			if strings.Contains(uris[0], "fm=") {
				t.Fatalf("%s must not get v2RayTun fm= param: %s", ua, uris[0])
			}
		})
	}

	// ---- 9. keqwrt (OpenWrt Xray/Hy2/AWG base64 links; filters out unsupported vmess://) ----
	t.Run("keqwrt_openwrt", func(t *testing.T) {
		w := f.e.get(f.e.path(), "keqwrt/0.2.2 (Xray)", "keqwrt-router", "X-Device-Os", "OpenWrt")
		checkCommonHeaders(t, w, true)
		if w.Header().Get("Routing") != "" {
			t.Fatalf("keqwrt should not receive Happ/KeqDroid Routing header: %q", w.Header().Get("Routing"))
		}
		uris := decodeB64Links(t, w.Body.String())
		assertURIRemarksOrder(t, uris, []string{"🇩🇪 Берлин Основной · alice", "🛡️ Каскад NL-DE", "🇳🇱 Амстердам", "🇫🇮 Хельсинки Hy2", "🇳🇱 Амстердам XHTTP"})
		for _, uri := range uris {
			if strings.HasPrefix(uri, "vmess://") || strings.HasPrefix(uri, "trojan://") || strings.Contains(uri, "fm=") {
				t.Fatalf("keqwrt received unsupported link or fm= param: %s", uri)
			}
		}
	})
}

func contains(list []string, target string) bool {
	for _, x := range list {
		if x == target {
			return true
		}
	}
	return false
}
