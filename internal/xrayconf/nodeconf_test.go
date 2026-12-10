package xrayconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestDetectPortRulesRealityTargetOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, listen string
		wantFallback           bool
	}{
		{"UDP wildcard", "hysteria", "0.0.0.0", true},
		{"UDP loopback", "hysteria", "127.0.0.1", true},
		{"TCP public address", "vless", "203.0.113.1", true},
		{"TCP wildcard", "vless", "0.0.0.0", false},
		{"TCP loopback", "vless", "127.0.0.1", false},
		{"TCP IPv6 loopback", "vless", "::1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseConfigJSON(fmt.Sprintf(`{"inbounds":[
			  {"tag":"reality","port":443,"protocol":"vless","streamSettings":{"security":"reality",
			   "realitySettings":{"target":"127.0.0.1:8443"}}},
			  {"tag":"other","port":8443,"protocol":%q,"listen":%q}
			]}`, tc.protocol, tc.listen))
			if err != nil {
				t.Fatal(err)
			}
			rules, _ := DetectPortRules(doc)
			found := false
			for _, r := range rules {
				if r.Kind == RuleRealityFallback && r.InboundTag == "reality" {
					found = true
				}
			}
			if found != tc.wantFallback {
				t.Fatalf("Reality fallback = %t, want %t; rules: %+v", found, tc.wantFallback, rules)
			}
		})
	}
}

func TestDetectPortRulesFallbackAddress(t *testing.T) {
	for _, dest := range []string{"127.0.0.1:8443", "[::1]:8443"} {
		t.Run(dest, func(t *testing.T) {
			doc, err := ParseConfigJSON(fmt.Sprintf(`{"inbounds":[
				{"tag":"front","protocol":"vless","port":443,"settings":{"fallbacks":[{"dest":%q}]}},
				{"tag":"v4","port":8443,"listen":"127.0.0.1","streamSettings":{"network":"xhttp"}},
				{"tag":"v6","port":8443,"listen":"::1","streamSettings":{"network":"xhttp"}}
			]}`, dest))
			if err != nil {
				t.Fatal(err)
			}
			want := "v6"
			if dest[0] == '[' {
				want = "v4"
			}
			rules, _ := DetectPortRules(doc)
			if len(rules) != 2 || rules[1].Kind != RuleNginxTLS || rules[1].InboundTag != want {
				t.Fatalf("expected nginx TLS rule for %s, got %+v", want, rules)
			}
		})
	}
}

func TestComputeNodeNeedsDualTransport(t *testing.T) {
	doc, err := ParseConfigJSON(`{"inbounds":[
		{"tag":"both","port":2443,"protocol":"shadowsocks","settings":{"network":"tcp,udp"}}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	needs := ComputeNodeNeeds(doc, []PortRule{{Kind: RuleDirect, InboundTag: "both"}})
	if len(needs.Ports) != 2 || needs.Ports[0].Proto != "tcp" || needs.Ports[1].Proto != "udp" {
		t.Fatalf("expected both protocols, got %+v", needs.Ports)
	}
}

func TestAnalyzeConfigReservesExplicitTags(t *testing.T) {
	analyzed, err := AnalyzeConfig(`{"inbounds":[{"protocol":"vless","port":443},
		{"tag":"vless-1","protocol":"vless","port":8443}]}`, false)
	if err != nil {
		t.Fatal(err)
	}
	inbounds := analyzed.Doc["inbounds"].([]any)
	if inbounds[0].(map[string]any)["tag"] != "vless-2" || inbounds[1].(map[string]any)["tag"] != "vless-1" {
		t.Fatalf("unexpected generated and explicit tags: %v", inbounds)
	}
	_, err = AnalyzeConfig(`{"inbounds":[{"tag":"repeated","protocol":"vless","port":443},
		{"tag":"repeated","protocol":"hysteria","port":443}]}`, false)
	if err == nil || !strings.Contains(err.Error(), `duplicate inbound tag "repeated"`) {
		t.Fatalf("expected duplicate tag error, got %v", err)
	}
}

func TestLowercaseDirectAndFreedomEgressAndWarp(t *testing.T) {
	baseRaw := `{
		"log": { "loglevel": "warning" },
		"outbounds": [
			{ "tag": "block", "protocol": "blackhole" },
			{ "tag": "direct", "protocol": "freedom" }
		],
		"routing": {
			"rules": [
				{ "ip": ["geoip:private"], "outboundTag": "block" },
				{ "network": "tcp,udp", "outboundTag": "direct" }
			]
		}
	}`
	base, err := ParseConfigJSON(baseRaw)
	if err != nil {
		t.Fatal(err)
	}
	inbounds := []*RenderedInbound{
		{
			Tag:      "vless-in",
			Protocol: "vless",
			EgressIP: "203.0.113.20",
			Inbound: map[string]any{
				"tag":      "vless-in",
				"port":     443,
				"listen":   "0.0.0.0",
				"protocol": "vless",
				"settings": map[string]any{"clients": []any{}, "decryption": "none"},
			},
		},
	}
	priv, pub, err := NewX25519()
	if err != nil {
		t.Fatal(err)
	}
	_ = pub
	cfg, err := BuildConfig(NodeConfig{
		Base:     base,
		Inbounds: inbounds,
		APIAddr:  "127.0.0.1:10085",
		Warp: &WarpConfig{
			Transport: "wireguard",
			SecretKey: priv,
			Addresses: []string{"172.16.0.2/32"},
			Endpoint:  "162.159.192.1:2408",
			Domains:   []string{"geosite:openai"},
		},
	})
	if err != nil {
		t.Fatalf("BuildConfig with lowercase direct failed: %v", err)
	}

	rules := cfg["routing"].(map[string]any)["rules"].([]any)
	// Expected order: block rule -> WARP_PROBE -> WARP_DOM -> direct@203.0.113.20 -> catch-all direct.
	var tags []string
	for _, r := range rules {
		tags = append(tags, r.(map[string]any)["outboundTag"].(string))
	}
	want := []string{"block", WarpTag, WarpTag, "direct@203.0.113.20", "direct"}
	if strings.Join(tags, ",") != strings.Join(want, ",") {
		t.Fatalf("routing rule order = %v, want %v", tags, want)
	}
}

func TestAnalyzeConfigPastedRealWorldJSONC(t *testing.T) {
	raw := `{
		// Community config with comments, api section, certbot paths, and trailing commas
		"log": { "loglevel": "warning" },
		"api": { "tag": "api", "services": ["StatsService"] },
		"stats": {},
		"policy": {},
		"inbounds": [
			{
				"tag": "api",
				"listen": "127.0.0.1",
				"port": 10085,
				"protocol": "dokodemo-door",
				"settings": { "address": "127.0.0.1" }
			},
			{
				"port": 443,
				"protocol": "vless",
				"settings": {
					"clients": [
						{ "id": "11111111-2222-4333-8444-555555555555", "email": "alice@example.com", "flow": "xtls-rprx-vision" },
					],
					"decryption": "none",
				},
				"streamSettings": {
					"network": "xhttp",
					"security": "tls",
					"tlsSettings": {
						"certificates": [
							{
								"certificateFile": "/etc/letsencrypt/live/nl.example.com/fullchain.pem",
								"keyFile": "/etc/letsencrypt/live/nl.example.com/privkey.pem",
							}
						]
					},
					"xhttpSettings": { "path": "/stream" },
				},
			},
			{
				"tag": "xhttp-local",
				"listen": "127.0.0.1",
				"port": 8085,
				"protocol": "vless",
				"settings": { "clients": [], "decryption": "none" },
				"streamSettings": {
					"network": "xhttp",
					"xhttpSettings": { "path": "/cdn" }
				}
			}
		],
		"outbounds": [
			{ "protocol": "freedom", "tag": "direct" }
		],
		"routing": {
			"rules": [
				{ "inboundTag": ["api"], "outboundTag": "api", "type": "field" },
				{ "network": "tcp,udp", "outboundTag": "direct" }
			]
		}
	}`

	res, err := AnalyzeConfig(raw, false)
	if err != nil {
		t.Fatalf("AnalyzeConfig: %v", err)
	}
	if len(res.Clients) != 1 || res.Clients[0].ID != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("extracted clients = %+v", res.Clients)
	}
	if !strings.Contains(res.ConfigJSON, "vynel:cert:nl.example.com") || !strings.Contains(res.ConfigJSON, "vynel:key:nl.example.com") {
		t.Fatalf("certbot paths not converted:\n%s", res.ConfigJSON)
	}
	if strings.Contains(res.ConfigJSON, `"dokodemo-door"`) || strings.Contains(res.ConfigJSON, `"StatsService"`) {
		t.Fatalf("api sections not stripped:\n%s", res.ConfigJSON)
	}
	// Expected rules: cert(nl.example.com), direct(vless-2), nginx_tls(xhttp-local).
	var kinds []string
	for _, p := range res.Ports {
		kinds = append(kinds, p.Kind+":"+p.InboundTag+":"+p.Domain)
	}
	want := []string{
		"cert::nl.example.com",
		"direct:vless-2:",
		"nginx_tls:xhttp-local:$NODE_DOMAIN",
	}
	if strings.Join(kinds, "|") != strings.Join(want, "|") {
		t.Fatalf("detected ports = %v, want %v", kinds, want)
	}
	if probs := ValidatePortRules(res.Doc, res.Ports); len(probs) != 0 {
		t.Fatalf("unexpected rule problems: %+v", probs)
	}
}

func TestBuiltinPresetsValidateAndRenderWithXray(t *testing.T) {
	presets := BuiltinPresets()
	wantIDs := []string{
		"vless-reality-selfsteal",
		"vless-xhttp-reality-std",
		"hysteria2",
		"vless-xhttp-tls",
	}
	if len(presets) != len(wantIDs) {
		t.Fatalf("expected %d built-in presets, got %d", len(wantIDs), len(presets))
	}
	for i, want := range wantIDs {
		if presets[i].ID != want {
			t.Fatalf("preset[%d].ID = %q, want %q", i, presets[i].ID, want)
		}
		if want == "vless-xhttp-tls" && !strings.Contains(presets[i].Title, "Legacy") {
			t.Fatalf("vless-xhttp-tls title %q must be marked as Legacy", presets[i].Title)
		}
	}
	nctx := NodeContext{
		Code:     "NL",
		Name:     "Нидерланды",
		Country:  "NL",
		Domain:   "nl.example.com",
		ListenIP: "203.0.113.10",
	}
	fallback, err := ParseBase(DefaultBaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	xrayBin := os.Getenv("XRAY_BIN")

	for _, p := range presets {
		t.Run(p.ID, func(t *testing.T) {
			doc, err := ParseConfigJSON(p.ConfigJSON)
			if err != nil {
				t.Fatalf("ParseConfigJSON: %v", err)
			}
			if probs := ValidatePortRules(doc, p.Ports); len(probs) > 0 {
				t.Fatalf("ValidatePortRules: %+v", probs)
			}
			bindings := map[string]InboundNodeBinding{}
			for tag, in := range InboundByTagMap(doc) {
				vals, _, err := EnsureInboundSecrets(in, nil)
				if err != nil {
					t.Fatal(err)
				}
				bindings[tag] = InboundNodeBinding{Enabled: true, Values: vals}
			}
			compiled, err := RenderNodeDocument(p.ConfigJSON, p.Ports, fallback, nctx, bindings)
			if err != nil {
				t.Fatalf("RenderNodeDocument: %v", err)
			}
			uuid, _ := NewUUID()
			clients := map[string][]Client{}
			for _, in := range compiled.Inbounds {
				clients[in.Tag] = []Client{{Email: "1.i1", ID: uuid}}
			}
			cfg, err := BuildConfig(NodeConfig{
				Base:     compiled.Base,
				Inbounds: compiled.Inbounds,
				Clients:  clients,
				APIAddr:  "127.0.0.1:10085",
			})
			if err != nil {
				t.Fatalf("BuildConfig: %v", err)
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "$NODE_DOMAIN") || strings.Contains(string(raw), "$REALITY_") {
				t.Fatalf("unexpanded tokens in compiled config:\n%s", raw)
			}
			// Skip live Xray binary test on vynel:cert: placeholders unless resolved to real temp cert files;
			// Reality presets have no vynel:cert: placeholders and can be tested directly!
			if xrayBin != "" && !strings.Contains(string(raw), "vynel:cert:") {
				cmd := exec.Command(xrayBin, "run", "-test", "-config", "stdin:")
				if asset := os.Getenv("XRAY_LOCATION_ASSET"); asset != "" {
					cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+asset)
				}
				cmd.Stdin = bytes.NewReader(raw)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("xray -test failed: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestTemplateBlockRuTrafficRouting(t *testing.T) {
	preset, ok := GetBuiltinPreset("vless-reality-selfsteal")
	if !ok {
		t.Fatal("vless-reality-selfsteal preset missing")
	}
	if strings.Contains(preset.ConfigJSON, "geoip:ru") || strings.Contains(preset.ConfigJSON, "geosite:category-ru") {
		t.Fatal("default preset must not block RU traffic until toggled")
	}

	doc, err := ParseConfigJSON(preset.ConfigJSON)
	if err != nil {
		t.Fatal(err)
	}
	doc["routing"] = map[string]any{
		"domainStrategy": "IPIfNonMatch",
		"rules": []any{
			map[string]any{"ip": []any{"geoip:private"}, "outboundTag": "BLOCK"},
			map[string]any{"domain": []any{"geosite:private"}, "outboundTag": "BLOCK"},
			map[string]any{"protocol": []any{"bittorrent"}, "outboundTag": "BLOCK"},
			map[string]any{"domain": []any{"geosite:category-ru", "domain:ru", "domain:su", "domain:xn--p1ai"}, "outboundTag": "BLOCK"},
			map[string]any{"ip": []any{"geoip:ru"}, "outboundTag": "BLOCK"},
			map[string]any{"ip": []any{"0.0.0.0/0", "::/0"}, "outboundTag": "DIRECT"},
		},
	}
	cfgBytes, err := MarshalIndent(doc)
	if err != nil {
		t.Fatal(err)
	}

	nctx := NodeContext{Code: "NL", Name: "Нидерланды", Country: "NL", Domain: "nl.example.com", ListenIP: "203.0.113.10"}
	fallback, err := ParseBase(DefaultBaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	bindings := map[string]InboundNodeBinding{}
	for tag, in := range InboundByTagMap(doc) {
		vals, _, err := EnsureInboundSecrets(in, nil)
		if err != nil {
			t.Fatal(err)
		}
		bindings[tag] = InboundNodeBinding{Enabled: true, EgressIP: "203.0.113.20", Values: vals}
	}
	compiled, err := RenderNodeDocument(string(cfgBytes), preset.Ports, fallback, nctx, bindings)
	if err != nil {
		t.Fatalf("RenderNodeDocument: %v", err)
	}
	priv, _, err := NewX25519()
	if err != nil {
		t.Fatal(err)
	}
	uuid, _ := NewUUID()
	cfg, err := BuildConfig(NodeConfig{
		Base:     compiled.Base,
		Inbounds: compiled.Inbounds,
		Clients:  map[string][]Client{"vless-reality": {{Email: "1.i1", ID: uuid}}},
		APIAddr:  "127.0.0.1:10085",
		Warp: &WarpConfig{
			Transport: "wireguard",
			SecretKey: priv,
			Addresses: []string{"172.16.0.2/32"},
			Endpoint:  "162.159.192.1:2408",
			Domains:   []string{"geosite:openai"},
		},
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}

	routing := cfg["routing"].(map[string]any)
	if routing["domainStrategy"] != "IPIfNonMatch" {
		t.Fatalf("domainStrategy = %v, want IPIfNonMatch", routing["domainStrategy"])
	}
	rules := routing["rules"].([]any)
	var tags []string
	for _, r := range rules {
		tags = append(tags, r.(map[string]any)["outboundTag"].(string))
	}
	// Expected order: 3 base BLOCK + 2 RU BLOCK -> WARP_PROBE + WARP_DOM -> DIRECT@egress -> catch-all DIRECT.
	want := []string{"BLOCK", "BLOCK", "BLOCK", "BLOCK", "BLOCK", WarpTag, WarpTag, "DIRECT@203.0.113.20", "DIRECT"}
	if strings.Join(tags, ",") != strings.Join(want, ",") {
		t.Fatalf("routing rule order = %v, want %v", tags, want)
	}

	if xrayBin := os.Getenv("XRAY_BIN"); xrayBin != "" {
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(xrayBin, "run", "-test", "-config", "stdin:")
		if asset := os.Getenv("XRAY_LOCATION_ASSET"); asset != "" {
			cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+asset)
		}
		cmd.Stdin = bytes.NewReader(raw)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("xray -test with RU block rules failed: %v\n%s", err, out)
		}
	}
}

func TestRenderNodeDocumentReservesExplicitTags(t *testing.T) {
	const raw = `{"inbounds":[
		{"port":443,"protocol":"vless"},
		{"tag":" vless-1 ","port":444,"protocol":"vless"},
		{"tag":"vless-2","port":445,"protocol":"vless"}
	]}`
	cfg, err := RenderNodeDocument(raw, nil, nil, NodeContext{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"vless-3", "vless-1", "vless-2"}; !slices.Equal(cfg.AllTags, want) {
		t.Fatalf("rendered tags = %v, want %v", cfg.AllTags, want)
	}
}

func TestUnixSocketInboundIsNotPublic(t *testing.T) {
	for _, network := range []string{"raw", "xhttp", "ws", "grpc", "httpupgrade"} {
		doc, err := ParseConfigJSON(`{"inbounds":[{"tag":"sock","listen":"/dev/shm/vless.sock","port":443,"protocol":"vless",
			"streamSettings":{"network":"` + network + `","security":"none"}}]}`)
		if err != nil {
			t.Fatal(err)
		}
		rules, _ := DetectPortRules(doc)
		if len(rules) != 0 {
			t.Fatalf("%s: unix socket inbound got port rules: %+v", network, rules)
		}
		in := doc["inbounds"].([]any)[0].(map[string]any)
		if !IsInternalInbound(in, rules) {
			t.Fatalf("%s: unix socket inbound must not be offered to clients", network)
		}
		if problems := ValidatePortRules(doc, []PortRule{{Kind: RuleDirect, InboundTag: "sock"}}); len(problems) == 0 {
			t.Fatalf("%s: a direct rule on a unix socket passed validation", network)
		}
	}
	rendered, err := RenderNodeDocument(`{"inbounds":[{"tag":"sock","listen":"/dev/shm/vless.sock","protocol":"vless"}]}`, nil, nil,
		NodeContext{Domain: "node.example"}, map[string]InboundNodeBinding{"sock": {Enabled: true, ListenIP: "203.0.113.10"}})
	if err != nil {
		t.Fatal(err)
	}
	if listen := rendered.Inbounds[0].Inbound["listen"]; listen != "/dev/shm/vless.sock" {
		t.Fatalf("listen address binding replaced the unix socket: %v", listen)
	}
}
