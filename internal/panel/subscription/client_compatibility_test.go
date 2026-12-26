package subscription

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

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
