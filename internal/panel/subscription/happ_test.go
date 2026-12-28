package subscription

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func decodeHapp(t *testing.T, link string) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(link, "happ://routing/onadd/"))
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHappRoutingSubscription(t *testing.T) {
	e := newEnv(t)
	r := service.DefaultClientRouting()
	r.BlockAds = true
	r.Direct = []string{"example.com", "192.0.2.0/24", "process:game.exe"}
	r.Proxy = []string{"full:example.ru", "geoip:telegram"}
	r.Block = []string{"keyword:ads", "198.51.100.1"}
	if err := e.svc.SetClientRouting(e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}
	// Default RUDirect keeps RU matching domain-only without geoip:ru.
	wDef := e.get(e.path(), "Happ/4.1.0", "phone")
	pDef := decodeHapp(t, wDef.Header().Get("Routing"))
	if rawDef, _ := json.Marshal(pDef["DirectIp"]); strings.Contains(string(rawDef), "geoip:ru") {
		t.Fatalf("default Happ routing must not include geoip:ru: %s", rawDef)
	}
	if strings.Contains(wDef.Body.String(), `"geoip:ru"`) {
		t.Fatalf("default Happ JSON must not include geoip:ru:\n%s", wDef.Body.String())
	}

	r.RUDirectIP = true
	if err := e.svc.SetClientRouting(e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}
	w := e.get(e.path(), "Happ/4.1.0", "phone")
	p := decodeHapp(t, w.Header().Get("Routing"))
	for key, want := range map[string][]string{
		"DirectSites": {"geosite:category-ru", "domain:ru", "domain:su", "domain:xn--p1ai", "domain:example.com"},
		"DirectIp":    {"geoip:private", "192.0.2.0/24", "geoip:ru"},
		"ProxySites":  {"full:example.ru"}, "ProxyIp": {"geoip:telegram"},
		"BlockSites": {"geosite:category-ads-all", "keyword:ads"}, "BlockIp": {"198.51.100.1"},
	} {
		var got []string
		for _, v := range p[key].([]any) {
			got = append(got, v.(string))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s = %v, want %v", key, got, want)
		}
	}
	if p["DomesticDNSIP"] != "77.88.8.8" || p["RemoteDNSDomain"] != "https://1.1.1.1/dns-query" {
		t.Fatalf("DNS: %v", p)
	}
	var cfgs []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &cfgs); err != nil || len(cfgs) == 0 {
		t.Fatalf("expected Happ JSON configs by default, got err=%v body=%s", err, w.Body.String())
	}
	for _, cfg := range cfgs {
		validateXrayConfigInProcess(t, cfg)
		bodyBytes, _ := json.Marshal(cfg)
		body := string(bodyBytes)
		for _, want := range []string{
			`"geosite:category-ru"`, `"domain:ru"`, `"domain:su"`, `"domain:xn--p1ai"`,
			`"geoip:ru"`, `"domain:example.com"`, `"192.0.2.0/24"`, `"game.exe"`,
			`"full:example.ru"`, `"geoip:telegram"`, `"geosite:category-ads-all"`, `"keyword:ads"`, `"198.51.100.1"`,
			`"77.88.8.8"`, `"skipFallback":true`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("Happ JSON config missing %s:\n%s", want, body)
			}
		}
	}
	if len(decodeB64Links(t, e.get(e.path()+"/base64", "Happ/4.1.0", "phone").Body.String())) == 0 {
		t.Fatal("no servers in /base64")
	}
	r.RUDirect, r.BlockAds = false, false
	r.Direct = nil
	if err := e.svc.SetClientRouting(e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}
	w2 := e.get(e.path(), "Happ/4.1.0", "phone")
	p2 := decodeHapp(t, w2.Header().Get("Routing"))
	if p2["Name"] != p["Name"] || len(p2["DirectSites"].([]any)) != 0 {
		t.Fatalf("profile not updated: %v", p2)
	}
	if strings.Contains(w2.Body.String(), "geosite:category-ru") || strings.Contains(w2.Body.String(), "geoip:ru") {
		t.Fatalf("Happ JSON still contains RU direct after disabling RUDirect:\n%s", w2.Body.String())
	}
	if got := e.get(e.path()+"/json", "Happ/4", "phone").Header().Get("Routing"); !strings.HasPrefix(got, "happ://routing/onadd/") {
		t.Fatalf("expected routing header for Happ /json, got %q", got)
	}
	for _, req := range []struct{ path, ua string }{{e.path(), "karing/1.2"}, {e.path(), "v2rayNG/2"}, {e.path(), "keqwrt/0.2.2 (Xray)"}} {
		if got := e.get(req.path, req.ua, "phone").Header().Get("Routing"); got != "" {
			t.Fatalf("unexpected routing for %s %s", req.ua, req.path)
		}
	}
	// A manual profile or disabling command is never replaced by the generated one.
	for _, value := range []string{"happ://routing/off", "happ://routing/add/eyJOYW1lIjoiT3duIn0="} {
		if err := e.svc.SetSubHeaders(e.ctx, actor, []service.SubHeader{{Name: "Routing", Value: value, Enabled: true}}); err != nil {
			t.Fatal(err)
		}
		if got := e.get(e.path(), "Happ/4", "phone").Header().Get("Routing"); got != value {
			t.Fatalf("manual header replaced: %s", got)
		}
	}
}

func TestHappJSONRoutesAndCustomTemplate(t *testing.T) {
	e := newEnv(t)
	// Reject mixed inbound (breaks Happ iOS) in Happ template validation.
	badTpl := `{"inbounds":[{"tag":"mixed","listen":"127.0.0.1","port":10808,"protocol":"mixed"}]}`
	if err := service.CheckClientTemplate("happ", badTpl); err == nil {
		t.Fatal("expected CheckClientTemplate(happ) to reject protocol=mixed inbound")
	}

	// Custom Happ JSON template with meta.serverDescription, custom loglevel, mux on proxy placeholder,
	// and NO routing.rules must automatically inherit panel routes (including RU direct and split DNS).
	customTpl := `{
  "meta": {
    "serverDescription": "Fast Reality & XHTTP"
  },
  "log": {
    "loglevel": "error"
  },
  "inbounds": [
    {
      "tag": "socks",
      "listen": "127.0.0.1",
      "port": 10808,
      "protocol": "socks",
      "settings": { "auth": "noauth", "udp": true },
      "sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls", "quic"] }
    },
    {
      "tag": "http",
      "listen": "127.0.0.1",
      "port": 10809,
      "protocol": "http",
      "sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls"] }
    }
  ],
  "outbounds": [
    {
      "tag": "proxy",
      "mux": { "enabled": false, "concurrency": -1 }
    },
    { "tag": "direct", "protocol": "freedom" },
    { "tag": "block", "protocol": "blackhole" },
    { "tag": "dns-out", "protocol": "dns" }
  ]
}`
	if err := service.CheckClientTemplate("happ", customTpl); err != nil {
		t.Fatalf("valid Happ template rejected: %v", err)
	}
	res, err := ReadTemplate("happ", customTpl)
	if err != nil || !strings.Contains(strings.Join(res.Summary, " | "), "Fast Reality & XHTTP") {
		t.Fatalf("ReadTemplate(happ) unexpected summary: err=%v %+v", err, res)
	}

	r := service.DefaultClientRouting() // RUDirect: true by default
	r.Direct = []string{"gosuslugi.ru"}
	r.Proxy = []string{"openai.com"}
	if err := e.svc.SetClientRouting(e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}
	rules, err := e.svc.SubRules(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	foundHappRule := false
	for i := range rules {
		if rules[i].Format == "happ" {
			rules[i].Template = customTpl
			foundHappRule = true
		}
	}
	if !foundHappRule {
		t.Fatalf("default rules missing separate Happ rule: %+v", rules)
	}
	if err := e.svc.SetSubRules(e.ctx, actor, rules); err != nil {
		t.Fatal(err)
	}

	w := e.get(e.path(), "Happ/4.8.0", "phone-1")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Happ custom template response: code=%d type=%s", w.Code, w.Header().Get("Content-Type"))
	}
	var cfgs []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &cfgs); err != nil || len(cfgs) != 2 {
		t.Fatalf("Happ custom template JSON: err=%v len=%d", err, len(cfgs))
	}
	for i, cfg := range cfgs {
		validateXrayConfigInProcess(t, cfg)
		meta, _ := cfg["meta"].(map[string]any)
		if meta["serverDescription"] != "Fast Reality & XHTTP" {
			t.Fatalf("config #%d lost meta.serverDescription: %+v", i, cfg["meta"])
		}
		logObj, _ := cfg["log"].(map[string]any)
		if logObj["loglevel"] != "error" {
			t.Fatalf("config #%d lost custom loglevel: %+v", i, cfg["log"])
		}
		// Verify default RU direct rule routes RU domains directly without forcing geoip:ru.
		routingObj, _ := cfg["routing"].(map[string]any)
		ruleList, _ := routingObj["rules"].([]any)
		hasRUDomainsDirect, hasRUIPDirect, hasOpenAIProxy := false, false, false
		for _, item := range ruleList {
			rm, _ := item.(map[string]any)
			rawRule, _ := json.Marshal(rm)
			rs := string(rawRule)
			if rm["outboundTag"] == "direct" && strings.Contains(rs, `"geosite:category-ru"`) && strings.Contains(rs, `"domain:ru"`) && strings.Contains(rs, `"domain:xn--p1ai"`) {
				hasRUDomainsDirect = true
			}
			if rm["outboundTag"] == "direct" && strings.Contains(rs, `"geoip:ru"`) {
				hasRUIPDirect = true
			}
			if rm["outboundTag"] == "proxy" && strings.Contains(rs, `"domain:openai.com"`) {
				hasOpenAIProxy = true
			}
		}
		if !hasRUDomainsDirect || hasRUIPDirect || !hasOpenAIProxy {
			t.Fatalf("config #%d unexpected injected panel routes (ruDomains=%v ruIP=%v openai=%v): %+v",
				i, hasRUDomainsDirect, hasRUIPDirect, hasOpenAIProxy, ruleList)
		}
		if cfg["dns"] == nil {
			t.Fatalf("config #%d missing injected split DNS", i)
		}
	}

	// Custom template with its own routing.rules referencing extra geosite/geoip tags syncs them
	// into the Routing header so Happ iOS geo chunking includes those categories.
	tplWithExtraGeo := `{
  "inbounds": [
    { "tag": "socks", "listen": "127.0.0.1", "port": 10808, "protocol": "socks", "settings": { "auth": "noauth", "udp": true } }
  ],
  "outbounds": [
    { "tag": "proxy" },
    { "tag": "direct", "protocol": "freedom" }
  ],
  "routing": {
    "domainStrategy": "IPIfNonMatch",
    "rules": [
      { "type": "field", "domain": ["geosite:telegram"], "outboundTag": "proxy" },
      { "type": "field", "ip": ["geoip:telegram"], "outboundTag": "proxy" },
      { "type": "field", "domain": ["geosite:category-ru", "domain:ru"], "outboundTag": "direct" },
      { "type": "field", "ip": ["geoip:ru"], "outboundTag": "direct" }
    ]
  }
}`
	for i := range rules {
		if rules[i].Format == "happ" {
			rules[i].Template = tplWithExtraGeo
		}
	}
	if err := e.svc.SetSubRules(e.ctx, actor, rules); err != nil {
		t.Fatal(err)
	}
	wGeo := e.get(e.path(), "Happ/4.8.0", "phone-1")
	pGeo := decodeHapp(t, wGeo.Header().Get("Routing"))
	rawProxySites, _ := json.Marshal(pGeo["ProxySites"])
	rawProxyIP, _ := json.Marshal(pGeo["ProxyIp"])
	if !strings.Contains(string(rawProxySites), "geosite:telegram") || !strings.Contains(string(rawProxyIP), "geoip:telegram") {
		t.Fatalf("Routing header did not sync extra geo tags from Happ JSON template: sites=%s ip=%s", rawProxySites, rawProxyIP)
	}
}

func TestSubRulesMigrationHappAndKeqwrt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// Simulate an existing DB created before Happ JSON and keqwrt existed.
	oldRules := []service.SubRule{
		{Pattern: `(?i)keqdroid|keqdis`, Format: "base64", Enabled: true, Note: "KeqDroid"},
		{Pattern: `(?i)karing`, Format: "karing", Enabled: true, Note: "Karing"},
		{Pattern: `(?i)clash|mihomo|stash|flclash|koala`, Format: "mihomo", Enabled: true, Note: "Clash / Mihomo"},
		{Pattern: `(?i)sing-?box|\bSF[AIMT]\b`, Format: "singbox", Enabled: true, Note: "sing-box"},
		{Pattern: `(?i)happ|v2raytun|v2rayn|v2rayng|streisand|hiddify|incy|shadowrocket|nekobox|nekoray|v2box|foxray`, Format: "base64", Enabled: true, Note: "Xray-приложения"},
	}
	svc := service.New(st)
	rawOld, _ := json.Marshal(oldRules)
	if err := svc.SetSetting(ctx, actor, service.SettingSubRules, string(rawOld)); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetting(ctx, actor, service.SettingSubKeqDroidLinks, "1"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	migrated, err := svc.SubRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hasHapp, hasKeqwrt, cleanXrayApps bool
	for _, r := range migrated {
		if r.Note == "Happ" && r.Format == "happ" && r.Pattern == `(?i)\bhapp\b` {
			hasHapp = true
		}
		if r.Note == "keqwrt" && r.Format == "base64" && r.Pattern == `(?i)keqwrt` {
			hasKeqwrt = true
		}
		if r.Note == "Xray-приложения" && !strings.Contains(r.Pattern, "happ") {
			cleanXrayApps = true
		}
	}
	if !hasHapp || !hasKeqwrt || !cleanXrayApps {
		t.Fatalf("migration did not split Happ JSON and add keqwrt properly: %+v", migrated)
	}

	// If the admin subsequently switches Happ to base64, another EnsureDefaults must NOT overwrite it.
	for i := range migrated {
		if migrated[i].Note == "Happ" {
			migrated[i].Format = "base64"
		}
	}
	if err := svc.SetSubRules(ctx, actor, migrated); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := svc.SubRules(ctx)
	for _, r := range after {
		if r.Note == "Happ" && r.Format != "base64" {
			t.Fatalf("EnsureDefaults overwrote admin choice for Happ: %+v", r)
		}
	}
}

func TestKeqwrtSubscription(t *testing.T) {
	e := newEnv(t)
	// Add external links: vless, hysteria2, vmess, trojan, ss. keqwrt supports only vless, hy2, and AWG INI.
	external := strings.Join([]string{
		"hysteria2://hysecret@hy.example.org:443?sni=hy.example.org#HY2-Ext",
		"vmess://eyJ2IjoiMiIsInBzIjoiVk1lc3MtRXh0IiwiYWRkIjoidm1lc3MuZXhhbXBsZS5vcmciLCJwb3J0IjoiNDQzIiwiaWQiOiIxMTExMTExMS0yMjIyLTQzMzMtODQ0NC01NTU1NTU1NTU1NTUiLCJuZXQiOiJ3cyIsInRscyI6InRscyJ9",
		"trojan://pass@trojan.example.org:443?security=tls#Trojan-Ext",
		"ss://YWVzLTEyOC1nY206cGFzcw@ss.example.org:443#SS-Ext",
	}, "\n")
	ext, err := e.svc.CreateExternalSub(e.ctx, actor, service.ExternalSubInput{Name: "ext", URL: external, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PutGrant(e.ctx, actor, service.GrantInput{UserID: e.user.ID, Kind: store.GrantExternal, RefID: ext.ID}); err != nil {
		t.Fatal(err)
	}

	w := e.get(e.path(), "keqwrt/0.2.2 (Xray)", "openwrt-1", "X-Device-Os", "OpenWrt", "X-Device-Model", "OpenWrt Router")
	if w.Code != 200 {
		t.Fatalf("keqwrt status = %d", w.Code)
	}
	if w.Header().Get("Profile-Title") == "" || w.Header().Get("Subscription-Userinfo") == "" || w.Header().Get("Profile-Update-Interval") == "" {
		t.Fatalf("keqwrt missing metadata headers: %v", w.Header())
	}
	ls := links(t, w)
	if len(ls) != 3 { // 2 local VLESS + 1 external Hysteria2 (vmess/trojan/ss filtered out)
		t.Fatalf("keqwrt expected 3 compatible links, got %d: %v", len(ls), ls)
	}
	if !strings.HasPrefix(ls[0], "vless://") || !strings.HasPrefix(ls[1], "vless://") || !strings.HasPrefix(ls[2], "hysteria2://") {
		t.Fatalf("keqwrt unexpected link schemes: %v", ls)
	}
}

func TestHappDNSConversion(t *testing.T) {
	r := service.DefaultClientRouting()
	r.DNSDirect = []string{"localhost"}
	r.DNSProxy = []string{"https://unresolved.example/dns-query", "https://dns.google/dns-query"}
	p := decodeHapp(t, HappRouting(r))
	if _, ok := p["DomesticDNSIP"]; ok {
		t.Fatal("localhost became an invalid DNS IP")
	}
	if p["RemoteDNSIP"] != "8.8.8.8" || p["RemoteDNSType"] != "DoH" {
		t.Fatalf("DNS: %v", p)
	}
}

func TestKaringImportHWID(t *testing.T) {
	e := newEnv(t)
	p := service.DefaultSubPage()
	for i := range p.Apps {
		if p.Apps[i].ID == "karing" {
			p.Apps[i].Enabled = true
			// An existing page with the old built-in link is upgraded too.
			p.Apps[i].Link = "karing://install-config?url={url_enc}&name={title_url}"
		}
	}
	if err := e.svc.SetSubPage(e.ctx, actor, &p); err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.SubPage(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range p.Apps {
		if a.ID != "karing" {
			continue
		}
		vars := UserVars(e.user, "https://sub.example/s/token?a=b&c=d", service.SubBasics{Title: "VPN & test"}, time.Now())
		u, err := url.Parse(vars.Expand(a.Link))
		if err != nil {
			t.Fatal(err)
		}
		if u.Query().Get("x-hwid") != "true" || u.Query().Get("url") != vars["url"] || u.Query().Get("name") != "VPN & test" {
			t.Fatalf("import: %s", u)
		}
		vars = UserVars(e.user, "https://sub.example/s/token", service.SubBasics{KaringDNS: []string{"8.8.8.8", "https://dns.google/dns-query"}}, time.Now())
		u, err = url.Parse(vars.Expand(a.Link))
		if err != nil || u.Query().Get("outbound-dns") != "udp://8.8.8.8,https://dns.google/dns-query" {
			t.Fatalf("Karing DNS import: %s %v", u, err)
		}
	}
}

func TestClientMetadataAndDisabledSubscription(t *testing.T) {
	for _, ua := range []string{"Happ/4.1.0", "karing/1.2.24", "keqwrt/0.2.2 (Xray)"} {
		t.Run(ua, func(t *testing.T) {
			e := newEnv(t)
			expiry := time.Now().Add(24 * time.Hour).Truncate(time.Second)
			if _, err := e.svc.SetUserExpiry(e.ctx, actor, e.user.ID, &expiry); err != nil {
				t.Fatal(err)
			}
			limit := int64(1024)
			if _, err := e.svc.SetUserTrafficLimit(e.ctx, actor, e.user.ID, &limit); err != nil {
				t.Fatal(err)
			}
			for _, hours := range []int{1, 6, 0} {
				if err := e.svc.SetSubBasics(e.ctx, actor, service.SubBasics{Title: "VPN", UpdateHours: hours}); err != nil {
					t.Fatal(err)
				}
				w := e.get(e.path(), ua, "phone")
				want := fmt.Sprint(hours)
				if hours == 0 {
					want = ""
				}
				if w.Header().Get("Profile-Update-Interval") != want {
					t.Fatalf("interval %d: %v", hours, w.Header())
				}
				info := w.Header().Get("Subscription-Userinfo")
				if !strings.Contains(info, "total=1024") || !strings.Contains(info, fmt.Sprintf("expire=%d", expiry.Unix())) {
					t.Fatalf("metadata: %s", info)
				}
			}
			if _, err := e.svc.SetUserEnabled(e.ctx, actor, e.user.ID, false); err != nil {
				t.Fatal(err)
			}
			w := e.get(e.path(), ua, "phone")
			if w.Code != 200 || strings.Contains(w.Body.String(), e.user.UUID) {
				t.Fatalf("disabled user received credentials: %s", w.Body.String())
			}
		})
	}
}
