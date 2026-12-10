package xrayconf

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

const (
	fixturePriv = "SG1wpwXVHo3KVNFGjW-qT9Qh3k0p9_sWoJ88nyRvt30"
	fixturePub  = "T3DegLM5VyRFQ7h004W_c8AdxAUasUpIV8dZlRGUpmE" // from `xray x25519` for fixturePriv
)

func mustBase(t *testing.T) map[string]any {
	t.Helper()
	b, err := ParseBase(DefaultBaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func normJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func readFixture(t *testing.T, name string) any {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertJSONEqual(t *testing.T, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(normJSON(t, want), normJSON(t, got)) {
		w, _ := json.MarshalIndent(want, "", "  ")
		g, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("JSON mismatch\nwant:\n%s\ngot:\n%s", w, g)
	}
}

func realitySpec() InboundSpec {
	return InboundSpec{
		TemplateID: "vless-reality-selfsteal",
		NodeValues: map[string]any{
			"REALITY_PRIVATE_KEY": fixturePriv,
			"REALITY_SHORT_ID":    "a1b2c3d4e5f60718",
		},
		Context: NodeContext{Code: "NL", Name: "Нидерланды", Country: "nl", Domain: "nl2.vyto4ka.ru"},
	}
}

// retired parses a template that is no longer built in (still used by these fixtures).
func retired(id string) *Template {
	src, ok := RetiredTemplate(id)
	if !ok {
		panic("no retired template " + id)
	}
	t, err := ParseTemplate([]byte(src))
	if err != nil {
		panic(err)
	}
	return t
}

func xhttpSpec() InboundSpec {
	return InboundSpec{
		Template:      retired("vless-xhttp-vkcdn"),
		ProfileValues: map[string]any{"UPLINK_PATH": "/upload"},
		NodeValues:    map[string]any{"CDN_DOMAIN": "cdn.example.com"},
		Context:       NodeContext{Code: "NL", Name: "Нидерланды", Country: "NL", Domain: "origin.example.com"},
	}
}

func TestTemplatesLoad(t *testing.T) {
	ts, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 4 {
		t.Fatalf("want 4 templates, got %d", len(ts))
	}
	if IsBuiltin("vless-xhttp-vkcdn") {
		t.Fatal("the VK CDN template is no longer built in")
	}
	if IsBuiltin("vless-xhttp-reality") {
		t.Fatal("the old obfuscated XHTTP+REALITY template is no longer built in")
	}
}

func TestX25519MatchesXray(t *testing.T) {
	pub, err := X25519Public(fixturePriv)
	if err != nil {
		t.Fatal(err)
	}
	if pub != fixturePub {
		t.Fatalf("public key %s, xray says %s", pub, fixturePub)
	}
	priv, pub2, err := NewX25519()
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := X25519Public(priv); d != pub2 {
		t.Fatal("generated pair does not match")
	}
}

// The rendered template A must equal the working Remnawave profile from the PDF.
func TestGoldenRealityMatchesPDF(t *testing.T) {
	r, err := RenderInbound(realitySpec())
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "VLESS_NL" || r.Flow != "xtls-rprx-vision" {
		t.Fatalf("tag %q flow %q", r.Tag, r.Flow)
	}
	if r.Values["REALITY_PUBLIC_KEY"] != fixturePub {
		t.Fatalf("derived public key %v", r.Values["REALITY_PUBLIC_KEY"])
	}
	cfg, err := BuildConfig(NodeConfig{Base: mustBase(t), Inbounds: []*RenderedInbound{r}, APIAddr: "127.0.0.1:10085"})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range SystemKeys {
		if _, ok := cfg[k]; !ok {
			t.Fatalf("system section %q missing", k)
		}
		delete(cfg, k)
	}
	// The panel's own blackhole for addresses over the limit is not part of the profile.
	obs := cfg["outbounds"].([]any)
	if last := obs[len(obs)-1].(map[string]any); last["tag"] != IPBlockTag {
		t.Fatalf("no %s outbound: %v", IPBlockTag, last)
	}
	cfg["outbounds"] = obs[:len(obs)-1]
	assertJSONEqual(t, readFixture(t, "pdf_reality.json"), cfg)
}

// The rendered template B must equal the inbound from the VK CDN guide.
func TestGoldenXHTTPMatchesGuide(t *testing.T) {
	r, err := RenderInbound(xhttpSpec())
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, readFixture(t, "guide_xhttp_inbound.json"), r.Inbound)
	if r.Values["ORIGIN_DOMAIN"] != "origin.example.com" {
		t.Fatalf("ORIGIN_DOMAIN not taken from node domain: %v", r.Values["ORIGIN_DOMAIN"])
	}
}

func xhttpRealitySpec() InboundSpec {
	return InboundSpec{
		Template:      retired("vless-xhttp-reality"),
		ProfileValues: map[string]any{"XHTTP_PATH": "/assets/sync", "XHTTP_OBFS": "cookie"},
		NodeValues: map[string]any{
			"REALITY_PRIVATE_KEY": fixturePriv,
			"REALITY_SHORT_ID":    "0123456789abcdef",
		},
		Context: NodeContext{Code: "NL", Name: "Нидерланды", Country: "NL", Domain: "node.example.com", Tag: "VLESS_XHTTP_STREAM_REALITY"},
	}
}

// The rendered template C must equal the stream-up inbound from the XHTTP + REALITY guide,
// apart from the sniffing and sockopt the template adds on top.
func TestGoldenXHTTPRealityMatchesGuide(t *testing.T) {
	r, err := RenderInbound(xhttpRealitySpec())
	if err != nil {
		t.Fatal(err)
	}
	if r.Flow != "" {
		t.Fatalf("flow %q: Vision does not work over XHTTP", r.Flow)
	}
	in := normJSON(t, r.Inbound).(map[string]any)
	if in["sniffing"] == nil {
		t.Fatal("sniffing missing")
	}
	delete(in, "sniffing")
	ss := in["streamSettings"].(map[string]any)
	if ss["sockopt"] == nil {
		t.Fatal("sockopt missing")
	}
	delete(ss, "sockopt")
	rs := ss["realitySettings"].(map[string]any)
	if rs["minClientVer"] != "1.0.0" {
		t.Fatalf("minClientVer = %v, want 1.0.0", rs["minClientVer"])
	}
	delete(rs, "minClientVer")
	assertJSONEqual(t, readFixture(t, "guide_xhttp_reality_inbound.json"), in)

	spec := xhttpRealitySpec()
	spec.ProfileValues["XHTTP_MODE"] = "packet-up"
	r, err = RenderInbound(spec)
	if err != nil {
		t.Fatal(err)
	}
	if m := r.Inbound["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)["mode"]; m != "packet-up" {
		t.Fatalf("mode %v", m)
	}
	spec.ProfileValues["XHTTP_MODE"] = "stream-one"
	if _, err := RenderInbound(spec); err == nil || !strings.Contains(err.Error(), "not one of") {
		t.Fatalf("mode outside options accepted: %v", err)
	}
}

func TestOverridesInheritance(t *testing.T) {
	spec := realitySpec()
	spec.ProfileOverride = map[string]any{
		"streamSettings": map[string]any{"sockopt": map[string]any{"tcpKeepAliveIdle": 60, "tcpcongestion": nil}},
	}
	spec.NodeOverride = map[string]any{
		"streamSettings": map[string]any{"sockopt": map[string]any{"tcpKeepAliveIdle": 90}},
		"sniffing":       map[string]any{"enabled": false},
	}
	spec.PortOverride = 8443
	spec.Context.ListenIP = "203.0.113.12"
	r, err := RenderInbound(spec)
	if err != nil {
		t.Fatal(err)
	}
	so := r.Inbound["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	if so["tcpKeepAliveIdle"] != 90 {
		t.Fatalf("node override should win, got %v", so["tcpKeepAliveIdle"])
	}
	if _, ok := so["tcpcongestion"]; ok {
		t.Fatal("null in profile override should delete the key")
	}
	if so["tcpFastOpen"] != true {
		t.Fatal("untouched template field lost")
	}
	if r.Inbound["port"] != 8443 || r.Inbound["listen"] != "203.0.113.12" {
		t.Fatalf("port/listen: %v %v", r.Inbound["port"], r.Inbound["listen"])
	}
}

func TestMissingValues(t *testing.T) {
	spec := realitySpec()
	spec.Context.Domain = ""
	spec.NodeValues = map[string]any{}
	_, err := RenderInbound(spec)
	if err == nil || !strings.Contains(err.Error(), "NODE_DOMAIN") || !strings.Contains(err.Error(), "REALITY_PRIVATE_KEY") {
		t.Fatalf("want missing NODE_DOMAIN and REALITY_PRIVATE_KEY, got %v", err)
	}
}

func TestValidation(t *testing.T) {
	spec := xhttpSpec()
	spec.ProfileValues["UPLINK_PATH"] = "/upload/"
	if _, err := RenderInbound(spec); err == nil || !strings.Contains(err.Error(), "UPLINK_PATH") {
		t.Fatalf("trailing slash must be rejected, got %v", err)
	}
	spec = realitySpec()
	spec.Context.Domain = "not a domain"
	if _, err := RenderInbound(spec); err == nil {
		t.Fatal("bad domain must be rejected")
	}
}

func TestGenerateValues(t *testing.T) {
	tpl, _ := GetTemplate("vless-reality-selfsteal")
	vals, err := tpl.GenerateValues(ScopeNode, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals["REALITY_SHORT_ID"].(string)) != 16 {
		t.Fatalf("shortId %v", vals["REALITY_SHORT_ID"])
	}
	if _, err := X25519Public(vals["REALITY_PRIVATE_KEY"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, ok := vals["REALITY_PUBLIC_KEY"]; ok {
		t.Fatal("derived values must not be stored")
	}
	again, _ := tpl.GenerateValues(ScopeNode, vals)
	if len(again) != 0 {
		t.Fatal("existing values must not be regenerated")
	}
	b := retired("vless-xhttp-vkcdn")
	pv, _ := b.GenerateValues(ScopeProfile, nil)
	if p := pv["UPLINK_PATH"]; p != "/upload" && p != "/hls" && p != "/segment" && p != "/media" {
		t.Fatalf("path %v", p)
	}
}

func TestLintNestedExtra(t *testing.T) {
	spec := xhttpSpec()
	spec.NodeOverride = map[string]any{"streamSettings": map[string]any{"xhttpSettings": map[string]any{
		"extra": map[string]any{"extra": map[string]any{"xPaddingKey": "x"}, "uplinkHTTPMethod": "POST"},
	}}}
	_, err := RenderInbound(spec)
	if !IsLintError(err) {
		t.Fatalf("want lint error, got %v", err)
	}
	if !strings.Contains(err.Error(), "nested") || !strings.Contains(err.Error(), "GET") {
		t.Fatalf("both problems should be reported: %v", err)
	}
}

func TestEgressRouting(t *testing.T) {
	a := realitySpec()
	a.Context.ListenIP = "203.0.113.12"
	a.EgressIP = "203.0.113.12"
	ra, err := RenderInbound(a)
	if err != nil {
		t.Fatal(err)
	}
	b := xhttpSpec()
	rb, err := RenderInbound(b)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildConfig(NodeConfig{
		Base:     mustBase(t),
		Inbounds: []*RenderedInbound{ra, rb},
		Clients:  map[string][]Client{"VLESS_NL": {{Email: "7", ID: "11111111-1111-4111-8111-111111111111"}}},
		APIAddr:  "127.0.0.1:10085",
	})
	if err != nil {
		t.Fatal(err)
	}
	outs := cfg["outbounds"].([]any)
	if last := outs[len(outs)-1].(map[string]any); last["tag"] != IPBlockTag || last["protocol"] != "blackhole" {
		t.Fatalf("block outbound: %v", last)
	}
	last := outs[len(outs)-2].(map[string]any)
	if last["tag"] != "DIRECT@203.0.113.12" || last["sendThrough"] != "203.0.113.12" {
		t.Fatalf("egress outbound: %v", last)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]any)
	if len(rules) != 5 {
		t.Fatalf("want 5 rules, got %d", len(rules))
	}
	egress := rules[3].(map[string]any)
	if egress["outboundTag"] != "DIRECT@203.0.113.12" {
		t.Fatalf("egress rule must sit after block rules and before DIRECT: %v", rules)
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	clients := in["settings"].(map[string]any)["clients"].([]any)
	if len(clients) != 1 || clients[0].(map[string]any)["flow"] != "xtls-rprx-vision" {
		t.Fatalf("clients: %v", clients)
	}
	// The base must not be mutated by BuildConfig.
	if len(mustBase(t)["outbounds"].([]any)) != 2 {
		t.Fatal("base mutated")
	}
}

func TestDuplicateListen(t *testing.T) {
	r1, _ := RenderInbound(realitySpec())
	s2 := realitySpec()
	s2.Context.Tag = "VLESS_NL_2"
	r2, _ := RenderInbound(s2)
	_, err := BuildConfig(NodeConfig{Base: mustBase(t), Inbounds: []*RenderedInbound{r1, r2}, APIAddr: "127.0.0.1:1"})
	if err == nil || !strings.Contains(err.Error(), "both listen") {
		t.Fatalf("want listen conflict, got %v", err)
	}
}

func TestBuildConfigListenerOverlap(t *testing.T) {
	inbound := func(tag, address string, port int, protocol string) *RenderedInbound {
		return &RenderedInbound{Tag: tag, Protocol: protocol, Inbound: map[string]any{
			"tag": tag, "listen": address, "port": port, "protocol": protocol,
		}}
	}
	for _, tt := range []struct {
		name, first, second, protocol, api, want string
	}{
		{"ipv4 wildcard", "0.0.0.0", "192.0.2.1", "vless", "127.0.0.1:10085", "inbounds first and second both listen on tcp 192.0.2.1:443"},
		{"dual stack wildcard", "::", "0.0.0.0", "vless", "127.0.0.1:10085", "inbounds first and second both listen on tcp 0.0.0.0:443"},
		{"implicit wildcard", "192.0.2.1", "", "vless", "127.0.0.1:10085", "inbounds first and second both listen on tcp 0.0.0.0:443"},
		{"equivalent ipv6", "2001:db8::1", "2001:db8:0:0::1", "vless", "127.0.0.1:10085", "inbounds first and second both listen on tcp [2001:db8:0:0::1]:443"},
		{"separate addresses", "192.0.2.1", "192.0.2.2", "vless", "127.0.0.1:10085", ""},
		{"separate transports", "::", "0.0.0.0", "hysteria", "127.0.0.1:10085", ""},
		{"api exact address", "192.0.2.1", "127.0.0.1", "vless", "127.0.0.1:443", "inbounds api and second both listen on tcp 127.0.0.1:443"},
		{"api IPv4 with localhost inbound", "192.0.2.1", " localhost ", "vless", " 127.0.0.1:443 ", "inbounds api and second both listen on tcp localhost:443"},
		{"api IPv6 with localhost inbound", "192.0.2.1", "localhost", "vless", "[::1]:443", "inbounds api and second both listen on tcp localhost:443"},
		{"api localhost with IPv6 inbound", "192.0.2.1", " ::1 ", "vless", " localhost :443 ", "inbounds api and second both listen on tcp [::1]:443"},
		{"api and wildcard", "::", "192.0.2.2", "hysteria", "127.0.0.1:443", "inbounds api and first both listen on tcp [::]:443"},
		{"api and udp", "192.0.2.1", "0.0.0.0", "hysteria", "127.0.0.1:443", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BuildConfig(NodeConfig{APIAddr: tt.api, Inbounds: []*RenderedInbound{
				inbound("first", tt.first, 443, "vless"), inbound("second", tt.second, 443, tt.protocol),
			}})
			if (err == nil && tt.want != "") || (err != nil && err.Error() != tt.want) {
				t.Fatalf("BuildConfig error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestBuildConfigUnixListeners(t *testing.T) {
	inbound := func(tag, address string, port int) *RenderedInbound {
		return &RenderedInbound{Tag: tag, Inbound: map[string]any{"listen": address, "port": port}}
	}
	for _, path := range []string{"/dev/shm/vless.sock", "@vless"} {
		for _, wildcard := range []string{"", "0.0.0.0", "0:0:0:0:0:0:0:0"} {
			if ListenAddressesOverlap(path, wildcard) || ListenAddressesOverlap(wildcard, path) {
				t.Fatalf("Unix socket %q overlaps wildcard %q", path, wildcard)
			}
		}
		first := inbound("socket", " "+path+" ", 443)
		nc := NodeConfig{APIAddr: " localhost :10085 ", Inbounds: []*RenderedInbound{first, inbound("public", " ", 443)}}
		cfg, err := BuildConfig(nc)
		if err != nil {
			t.Fatal(err)
		}
		inbounds := cfg["inbounds"].([]any)
		if got := inbounds[0].(map[string]any)["listen"]; got != path || first.Inbound["listen"] == path {
			t.Fatalf("compiled listen = %q, original listen = %q", got, first.Inbound["listen"])
		}
		if got := inbounds[1].(map[string]any)["listen"]; got != "0.0.0.0" {
			t.Fatalf("compiled wildcard listen = %q", got)
		}
		if got := cfg["api"].(map[string]any)["listen"]; got != "localhost:10085" {
			t.Fatalf("compiled API listen = %q", got)
		}
		nc.Inbounds[1] = inbound("duplicate", path, 0)
		if _, err := BuildConfig(nc); err == nil || !strings.Contains(err.Error(), "both listen on Unix socket "+path) {
			t.Fatalf("expected Unix socket conflict, got %v", err)
		}
	}
}

func TestBuildConfigPortRangesAndTransports(t *testing.T) {
	for _, tt := range []struct {
		name                string
		first, second       any
		protocol, network   string
		otherHost, otherNet string
		want                string
	}{
		{name: "disjoint ranges", first: "10000-10010", second: "20000-20010"},
		{name: "range overlaps a single port", first: "440-450", second: 443, want: "tcp 0.0.0.0:443"},
		{name: "list overlaps a range boundary", first: "443,8443", second: "8440-8443", want: "tcp 0.0.0.0:8443"},
		{name: "mixed list overlaps a single port", first: "440-450,500", second: 500, want: "tcp 0.0.0.0:500"},
		{name: "port zero does not mask a fixed port", first: "0,443", second: 443, want: "tcp 0.0.0.0:443"},
		{name: "overlap across distinct addresses", first: "440-450", second: 443, otherHost: "192.0.2.2"},
		{name: "overlap across distinct transports", first: "440-450", second: 443, protocol: "dokodemo-door", network: "udp"},
		{name: "dual transport overlaps TCP", first: "440-450", second: 443, protocol: "shadowsocks", network: "tcp,udp", want: "tcp 0.0.0.0:443"},
		{name: "dual transport overlaps UDP", first: "440-450,500", second: 443, protocol: "dokodemo-door", network: "tcp,udp", otherNet: "hysteria", want: "udp 0.0.0.0:443"},
		{name: "wireguard overlaps UDP", first: 443, second: 443, protocol: "wireguard", otherNet: "kcp", want: "udp 0.0.0.0:443"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			firstHost, secondHost := "0.0.0.0", "0.0.0.0"
			if tt.otherHost != "" {
				firstHost, secondHost = "192.0.2.1", tt.otherHost
			}
			nc := NodeConfig{APIAddr: "127.0.0.1:10085", Inbounds: []*RenderedInbound{
				{Tag: "first", Inbound: map[string]any{"port": tt.first, "listen": firstHost, "protocol": tt.protocol, "settings": map[string]any{"network": tt.network}}},
				{Tag: "second", Inbound: map[string]any{"port": tt.second, "listen": secondHost, "streamSettings": map[string]any{"network": tt.otherNet}}},
			}}
			_, err := BuildConfig(nc)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), "both listen on "+tt.want)) {
				t.Fatalf("BuildConfig error = %v, want conflict on %q", err, tt.want)
			}
		})
	}
	_, err := BuildConfig(NodeConfig{APIAddr: "127.0.0.1:10085", Inbounds: []*RenderedInbound{
		{Tag: "in", Inbound: map[string]any{"port": "10080-10090"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "inbounds api and in both listen on") {
		t.Fatalf("expected API listener conflict, got %v", err)
	}
}

func TestParseBaseRejectsSystemSections(t *testing.T) {
	if _, err := ParseBase(`{"api":{}}`); err == nil {
		t.Fatal("api in base must be rejected")
	}
}

func TestCountryFlag(t *testing.T) {
	if CountryFlag("nl") != "🇳🇱" || CountryFlag("x") != "" {
		t.Fatal("flag")
	}
}

// Hysteria2 listens on UDP: it shares the port number with Reality on TCP, and its users
// authenticate with the UUID as password.
func TestHysteriaNextToReality(t *testing.T) {
	a, err := RenderInbound(realitySpec())
	if err != nil {
		t.Fatal(err)
	}
	h, err := RenderInbound(InboundSpec{TemplateID: "hysteria2", Context: NodeContext{Code: "NL", Domain: "nl2.vyto4ka.ru"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildConfig(NodeConfig{Base: mustBase(t), Inbounds: []*RenderedInbound{a, h}, APIAddr: "127.0.0.1:10085",
		Clients: map[string][]Client{h.Tag: {{Email: "7", ID: "11111111-2222-4333-8444-555555555555"}}}})
	if err != nil {
		t.Fatalf("UDP and TCP on 443 must not conflict: %v", err)
	}
	in := cfg["inbounds"].([]any)[1].(map[string]any)
	clients := in["settings"].(map[string]any)["clients"].([]any)
	if c := clients[0].(map[string]any); c["auth"] != "11111111-2222-4333-8444-555555555555" || c["id"] != nil {
		t.Fatalf("hysteria client %v", c)
	}
	tls := in["streamSettings"].(map[string]any)["tlsSettings"].(map[string]any)
	cert := tls["certificates"].([]any)[0].(map[string]any)
	if cert["certificateFile"] != "vynel:cert:nl2.vyto4ka.ru" || cert["keyFile"] != "vynel:key:nl2.vyto4ka.ru" {
		t.Fatalf("certificate placeholders %v", cert)
	}
	if _, err := BuildConfig(NodeConfig{Base: mustBase(t), Inbounds: []*RenderedInbound{h, h}, APIAddr: "127.0.0.1:10085"}); err == nil {
		t.Fatal("duplicate accepted")
	}
}

// compat (the default) keeps Xray's own placements, which old client cores use implicitly.
func TestXHTTPRealityCompat(t *testing.T) {
	spec := xhttpRealitySpec()
	delete(spec.ProfileValues, "XHTTP_OBFS")
	r, err := RenderInbound(spec)
	if err != nil {
		t.Fatal(err)
	}
	extra := xhttpExtra(r.Inbound)
	want := map[string]any{"sessionPlacement": "path", "seqPlacement": "path", "xPaddingObfsMode": false,
		"xPaddingPlacement": "queryInHeader", "xPaddingKey": "x_padding"}
	for k, v := range want {
		if extra[k] != v {
			t.Fatalf("%s = %v, want %v", k, extra[k], v)
		}
	}
	spec.ProfileValues["XHTTP_OBFS"] = "header"
	if _, err := RenderInbound(spec); err == nil {
		t.Fatal("unknown obfuscation accepted")
	}
}

// A base config without routing still gets a routing section: otherwise Xray runs a stub router
// that refuses the rules the agent adds through the API (blocks of addresses over the limit).
func TestBuildConfigAlwaysHasRouting(t *testing.T) {
	base, err := ParseBase(`{"outbounds":[{"tag":"DIRECT","protocol":"freedom"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildConfig(NodeConfig{Base: base, APIAddr: "127.0.0.1:10085"})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := cfg["routing"].(map[string]any)
	if !ok || r["rules"] == nil {
		t.Fatalf("routing %v", cfg["routing"])
	}
	services := cfg["api"].(map[string]any)["services"].([]any)
	if services[len(services)-1] != "RoutingService" {
		t.Fatalf("api services %v", services)
	}
}
