package subscription

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func TestVMessConversionsProtectTLSOptions(t *testing.T) {
	payload := func(fields map[string]any) string {
		t.Helper()
		fields["id"], fields["add"], fields["port"] = StubUUID, "source.example.test", 443
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(data)
	}
	for _, field := range []string{"allowInsecure", "insecure"} {
		raw := payload(map[string]any{"tls": "TLS", field: true})
		if _, _, ok := xrayVMessOutbound(raw, "proxy"); ok {
			t.Errorf("Xray accepted %s=true", field)
		}
		got, ok := singBoxVMess(raw)
		if !ok || got["tls"].(map[string]any)["insecure"] != true {
			t.Errorf("sing-box silently changed %s=true", field)
		}
	}
	for _, field := range []string{"pcs", "pinSHA256", "vcn", "ech", "fm"} {
		raw := payload(map[string]any{"tls": "tls", field: "synthetic"})
		if _, _, ok := xrayVMessOutbound(raw, "proxy"); ok {
			t.Errorf("Xray silently discarded %s", field)
		}
		if _, ok := singBoxVMess(raw); ok {
			t.Errorf("sing-box silently discarded %s", field)
		}
	}
	for _, fields := range []map[string]any{
		{"tls": "unknown"},
		{"tls": "tls", "allowInsecure": false, "insecure": true},
		{"tls": "tls", "allowInsecure": "unknown"},
	} {
		raw := payload(fields)
		if _, _, ok := xrayVMessOutbound(raw, "proxy"); ok {
			t.Error("Xray accepted inconsistent TLS options")
		}
		if _, ok := singBoxVMess(raw); ok {
			t.Error("sing-box accepted inconsistent TLS options")
		}
	}
	if _, ok := singBoxVMess(payload(map[string]any{"tls": "tls", "pqv": "synthetic"})); ok {
		t.Error("sing-box silently discarded pqv")
	}
	if _, _, ok := xrayVMessOutbound(payload(map[string]any{"tls": "TLS", "insecure": false}), "proxy"); !ok {
		t.Error("Xray rejected verified TLS")
	}
}

func TestRawClientTLSVerificationAndCredentials(t *testing.T) {
	for _, raw := range []string{
		"vless://synthetic:extra@source.example.test:443?security=tls",
		"trojan://synthetic:extra@source.example.test:443",
		"anytls://synthetic:extra@source.example.test:443",
		"tuic://synthetic:password@source.example.test:443?disable_sni=1",
		"tuic://synthetic:password@source.example.test:443?allowInsecure=false&allow_insecure=true",
		"trojan://synthetic@source.example.test:443?allowInsecure=false&insecure=true",
		"trojan://synthetic@source.example.test:443?insecure=unknown",
	} {
		if _, ok := singBoxLink(raw); ok {
			t.Errorf("sing-box accepted unsupported URI: %s", raw)
		}
	}
	if got, ok := singBoxLink("tuic://synthetic:password@source.example.test:443?allow_insecure=1"); !ok || got["tls"].(map[string]any)["insecure"] != true {
		t.Error("sing-box lost the TUIC verification flag")
	}
	for _, raw := range []string{
		"ss://method:synthetic@source.example.test:443?fm=%7B%7D",
		"socks5://source.example.test:443?fm=%7B%7D",
		"vless://synthetic@source.example.test:443?security=none&pcs=pinned",
		"vless://synthetic@source.example.test:443?security=reality&pbk=synthetic&vcn=pinned",
		"vless://synthetic@source.example.test:443?security=tls&fm=null",
		"trojan://synthetic@source.example.test:443?insecure=unknown",
	} {
		if _, _, ok := xrayRawOutbound(raw, "proxy"); ok {
			t.Errorf("Xray accepted unsupported URI: %s", raw)
		}
	}
	got, _, ok := xrayRawOutbound("hy2://synthetic@source.example.test:443?obfs=salamander&obfs-password=synthetic", "proxy")
	if !ok {
		t.Fatal("Xray rejected Hysteria2 salamander")
	}
	stream := got["streamSettings"].(map[string]any)
	mask, ok := stream["finalmask"].(map[string]any)
	if !ok || !strings.Contains(mustJSON(t, mask["udp"]), "salamander") || stream["udpmasks"] != nil {
		t.Fatal("Hysteria2 obfuscation was not written as finalmask.udp")
	}
	if _, remark, ok := xrayRawOutbound("trojan://synthetic@source.example.test:443?insecure=FALSE#Node%2520Name", "proxy"); !ok || remark != "Node%20Name" {
		t.Fatalf("Xray rejected insecure=FALSE or double-unescaped fragment: ok=%v remark=%q", ok, remark)
	}
}

func mustJSON(t *testing.T, data any) string {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestClientTemplatesRejectMalformedShapeAndFallBack(t *testing.T) {
	for _, body := range []string{
		`{"log":[]}`, `{"dns":false}`, `{"inbounds":[null]}`, `{"inbounds":{}}`,
		`{"outbounds":[0]}`, `{"routing":{"rules":{}}}`, `{"routing":{"balancers":[null]}}`,
	} {
		if _, err := service.ParseClientConfig(body); err == nil {
			t.Errorf("accepted malformed client config %s", body)
		}
	}
	if _, err := service.ParseClientConfig(`{"log":null,"dns":null,"inbounds":null,"outbounds":[{}],"routing":{"rules":null,"balancers":[{}]}}`); err != nil {
		t.Fatal(err)
	}
	for _, tpl := range []string{"null", ""} {
		if _, err := MihomoFromTemplate(nil, StubUUID, tpl); err == nil {
			t.Errorf("Mihomo accepted template %q", tpl)
		}
		if _, err := SingBoxFromTemplate(nil, StubUUID, tpl); err == nil {
			t.Errorf("sing-box accepted template %q", tpl)
		}
	}
	e := newEnv(t)
	for format, marker := range map[string]string{"mihomo": "proxies:", "sing-box": `"outbounds"`} {
		rules := []service.SubRule{{Enabled: true, Pattern: "^Synthetic", Format: format, Template: "null"}}
		if err := e.svc.SetSetting(e.ctx, actor, service.SettingSubRules, mustJSON(t, rules)); err != nil {
			t.Fatal(err)
		}
		resp := e.get(e.path(), "Synthetic", "device")
		if resp.Code != 200 || !strings.Contains(resp.Body.String(), marker) {
			t.Fatalf("%s legacy template broke live delivery: %d %s", format, resp.Code, resp.Body)
		}
	}
}

func TestXHTTPModeAgreesAcrossFormats(t *testing.T) {
	for _, tc := range []struct {
		name, outer, want string
		override          map[string]any
	}{
		{name: "explicit", outer: "packet-up", want: "packet-up"},
		{name: "auto", outer: "auto", want: "stream-up"},
		{name: "unset", want: "stream-up"},
		{name: "other client override", outer: "packet-up", want: "packet-up", override: map[string]any{"noGRPCHeader": true}},
		{name: "client mode override", outer: "packet-up", want: "stream-one", override: map[string]any{"mode": "stream-one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &xrayconf.RenderedInbound{Tag: "edge", Protocol: "vless", Inbound: map[string]any{
				"tag": "edge", "protocol": "vless", "port": 443,
				"streamSettings": map[string]any{"network": "xhttp", "security": "tls",
					"xhttpSettings": map[string]any{"mode": tc.outer, "extra": map[string]any{"mode": "stream-up"}}},
			}}
			h, err := service.DeriveHostFromInbound(&store.Node{Code: "edge", Domain: "edge.example.test"},
				"192.0.2.1", in, nil, 1, "", map[string]any{"xhttp_client_only": tc.override})
			if err != nil {
				t.Fatal(err)
			}
			link, err := url.Parse(Link(h, StubUUID))
			if err != nil {
				t.Fatal(err)
			}
			settings := XrayOutbound(h, StubUUID)["streamSettings"].(map[string]any)["xhttpSettings"].(map[string]any)
			for format, mode := range map[string]any{
				"host": h.Mode, "Xray": settings["mode"], "URI": link.Query().Get("mode"),
				"Mihomo": mihomoXHTTP(h)["mode"], "Karing": karingXHTTP(h)["mode"],
			} {
				if mode != tc.want {
					t.Errorf("%s mode = %v, want %s", format, mode, tc.want)
				}
			}
		})
	}
}

func TestHappProfileTemplateChecksClientCompatibility(t *testing.T) {
	const mixed = `{"inbounds":[{"protocol":"mixed","tag":"mixed","port":12345}]}`
	const socksHTTP = `{"inbounds":[{"protocol":"socks","tag":"my-socks","port":12345},{"protocol":"http","tag":"my-http","port":12346}]}`
	h := Stub("synthetic")
	h.Client = &service.ProfileClient{Custom: true, Mode: "json", Config: mixed}
	if err := service.CheckProfileClient(h.Client); err != nil {
		t.Fatal(err)
	}
	body, err := HappJSON([]service.Host{h}, StubUUID, service.ClientRouting{})
	if err != nil || strings.Contains(string(body), "mixed") || !strings.Contains(string(body), `"port": 10808`) {
		t.Fatalf("Happ should use its default inbounds for that profile: %s (%v)", body, err)
	}
	h.Client.Config = socksHTTP
	body, err = HappJSON([]service.Host{h}, StubUUID, service.ClientRouting{})
	if err != nil || !strings.Contains(string(body), `"tag": "my-socks"`) || !strings.Contains(string(body), `"tag": "my-http"`) {
		t.Fatalf("valid Happ inbounds were lost: %s (%v)", body, err)
	}
}

func TestXraySubscriptionUsesDefaultsForInvalidStoredTemplate(t *testing.T) {
	e := newEnv(t)
	rules := []service.SubRule{{Enabled: true, Pattern: "^Synthetic", Format: "xray", Template: `{"routing":[]}`}}
	if err := e.svc.SetSubRules(e.ctx, actor, rules); err == nil {
		t.Fatal("invalid routing was accepted")
	}
	legacy, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingSubRules, string(legacy)); err != nil {
		t.Fatal(err)
	}
	resp := e.get(e.path(), "Synthetic", "device")
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"tag": "proxy"`) {
		t.Fatalf("invalid legacy template broke live delivery: %d %s", resp.Code, resp.Body)
	}

	rules[0].Template = `{"routing":{},"log":{"loglevel":"debug"}}`
	if err := e.svc.SetSubRules(e.ctx, actor, rules); err != nil {
		t.Fatal(err)
	}
	resp = e.get(e.path(), "Synthetic", "device")
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"loglevel": "debug"`) {
		t.Fatalf("valid template was not rendered: %d %s", resp.Code, resp.Body)
	}
}

func TestRawTransportOptionsAreKeptOrRejectedByFormat(t *testing.T) {
	mask := "vless://synthetic@source.example.test:443?security=tls&fm=%7B%22tcp%22%3A%5B%5D%7D"
	hy2 := "hy2://synthetic@source.example.test:443?insecure=TRUE"
	for _, raw := range []string{mask, hy2} {
		hosts := service.ParseLinks(raw)
		if got := Link(hosts[0], StubUUID); got != raw {
			t.Errorf("URI changed during generation: got %s, want %s", got, raw)
		}
	}
	if _, ok := karingLink(mask); ok {
		t.Fatal("Karing accepted a URI whose mask it cannot carry")
	}
	ob, _, ok := xrayRawOutbound(mask, "proxy")
	if !ok || ob["streamSettings"].(map[string]any)["finalmask"] == nil {
		t.Fatal("Xray translation lost the mask")
	}
	if _, _, ok := xrayRawOutbound(hy2, "proxy"); ok {
		t.Fatal("Xray translation accepted an unsupported TLS verification override")
	}
	ob, ok = karingLink(hy2)
	if !ok || ob["tls"].(map[string]any)["insecure"] != true {
		t.Fatal("Karing translation changed the explicitly supplied TLS option")
	}
}
