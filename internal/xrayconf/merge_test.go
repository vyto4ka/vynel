package xrayconf

import (
	"reflect"
	"testing"
)

func TestMergeConfigs(t *testing.T) {
	const dstJSON = `{
		"log": {"loglevel":"warning"},
		"inbounds": [{"tag":"proxy"}, {"tag":"proxy-2"}, {"tag":"api","protocol":"dokodemo-door"}],
		"outbounds": [{"tag":"direct","protocol":"freedom"}],
		"routing": {"domainStrategy":"AsIs","rules":[
			{"inboundTag":["api"],"outboundTag":"api"},
			{"network":"tcp,udp","outboundTag":"direct"}
		]}
	}`
	const srcJSON = `{
		"log": {"loglevel":"debug"},
		"inbounds": [{"tag":"proxy"}, {"tag":"proxy-3"}, {"tag":"API","protocol":"dokodemo-door"}],
		"outbounds": [{"tag":"direct","protocol":"blackhole"}, {"tag":"block","protocol":"blackhole"}],
		"routing": {"domainStrategy":"IPIfNonMatch","rules":[
			{"inboundTag":["API"],"outboundTag":"api"},
			{"inboundTag":["proxy","proxy-3","API"],"outboundTag":"block"}
		]}
	}`
	dst, err := ParseConfigJSON(dstJSON)
	if err != nil {
		t.Fatal(err)
	}
	src, err := ParseConfigJSON(srcJSON)
	if err != nil {
		t.Fatal(err)
	}

	tcp := PortRule{Kind: RuleOpenPort, Port: 443}
	udp := PortRule{Kind: RuleOpenPort, Port: 443, Proto: "udp"}
	tcpExplicit := PortRule{Kind: RuleOpenPort, Port: 443, Proto: "tcp"}
	proxy := PortRule{Kind: RuleNginxTLS, InboundTag: "proxy", Domain: "example.com", LocalPort: 10443, ExtraDomains: []string{"alias.example.com"}}
	withOtherAlias := proxy
	withOtherAlias.ExtraDomains = []string{"other.example.com"}
	withOtherPort := proxy
	withOtherPort.LocalPort++
	withSnippet := proxy
	withSnippet.ServerSnippet = "add_header X-Test yes;"
	doc, rules, renamed := MergeConfigs(dst, []PortRule{tcp}, src, []PortRule{udp, tcpExplicit, proxy, proxy, withOtherAlias, withOtherPort, withSnippet})

	if renamed["proxy"] != "proxy-4" || renamed["API"] != "api" {
		t.Fatalf("unexpected renames: %v", renamed)
	}
	const wantJSON = `{
		"log": {"loglevel":"warning"},
		"inbounds": [{"tag":"proxy"}, {"tag":"proxy-2"}, {"tag":"api","protocol":"dokodemo-door"}, {"tag":"proxy-4"}, {"tag":"proxy-3"}],
		"outbounds": [{"tag":"direct","protocol":"freedom"}, {"tag":"block","protocol":"blackhole"}],
		"routing": {"domainStrategy":"AsIs","rules":[
			{"inboundTag":["proxy-4","proxy-3","api"],"outboundTag":"block"},
			{"inboundTag":["api"],"outboundTag":"api"},
			{"network":"tcp,udp","outboundTag":"direct"}
		]}
	}`
	want, err := ParseConfigJSON(wantJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("unexpected config: %#v", doc)
	}
	proxy.InboundTag = "proxy-4"
	withOtherAlias.InboundTag = "proxy-4"
	withOtherPort.InboundTag = "proxy-4"
	withSnippet.InboundTag = "proxy-4"
	if wantRules := []PortRule{tcp, udp, proxy, withOtherAlias, withOtherPort, withSnippet}; !reflect.DeepEqual(rules, wantRules) {
		t.Fatalf("port rules = %+v, want %+v", rules, wantRules)
	}
	for raw, original := range map[string]map[string]any{dstJSON: dst, srcJSON: src} {
		before, err := ParseConfigJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(original, before) {
			t.Fatalf("input config was mutated: %#v", original)
		}
	}
}

func TestMergeConfigsScopedRoutesBeforeCatchAll(t *testing.T) {
	private := map[string]any{"ip": []any{"geoip:private"}, "outboundTag": "BLOCK"}
	catchAll := map[string]any{"network": "tcp,udp", "outboundTag": "DIRECT"}
	dst := map[string]any{
		"inbounds": []any{map[string]any{"tag": "a", "protocol": "vless", "port": 443}},
		"routing":  map[string]any{"rules": []any{private, catchAll}},
	}
	src := map[string]any{
		"inbounds": []any{
			map[string]any{"tag": "a", "protocol": "hysteria", "port": 443},
			map[string]any{"tag": "b", "protocol": "vmess", "port": 8388},
			map[string]any{"tag": "api", "protocol": "dokodemo-door"},
		},
		"routing": map[string]any{"rules": []any{
			private,
			map[string]any{"inboundTag": []any{"a"}, "outboundTag": "DIRECT"},
			catchAll,
		}},
	}
	doc, _, renamed := MergeConfigs(dst, nil, src, nil)
	if renamed["a"] != "a-2" {
		t.Fatalf("renamed = %v", renamed)
	}
	rules := doc["routing"].(map[string]any)["rules"].([]any)
	want := []any{
		map[string]any{"ip": []any{"geoip:private"}, "outboundTag": "BLOCK", "inboundTag": []any{"a-2", "b"}},
		map[string]any{"inboundTag": []any{"a-2"}, "outboundTag": "DIRECT"},
		map[string]any{"network": "tcp,udp", "outboundTag": "DIRECT", "inboundTag": []any{"a-2", "b"}},
		private,
		catchAll,
	}
	if !reflect.DeepEqual(rules, want) {
		t.Fatalf("rules = %v, want %v", rules, want)
	}
}

func TestMergeConfigsRoutesWithoutIncomingTags(t *testing.T) {
	catchAll := map[string]any{"network": "tcp,udp", "outboundTag": "DIRECT"}
	private := map[string]any{"ip": []any{"geoip:private"}, "outboundTag": "BLOCK"}
	dst := map[string]any{"routing": map[string]any{"rules": []any{catchAll}}}
	src := map[string]any{
		"inbounds": []any{map[string]any{"tag": "api", "protocol": "dokodemo-door"}},
		"routing":  map[string]any{"rules": []any{catchAll, private}},
	}
	doc, _, _ := MergeConfigs(dst, nil, src, nil)
	if rules := doc["routing"].(map[string]any)["rules"]; !reflect.DeepEqual(rules, []any{catchAll, private}) {
		t.Fatalf("rules = %v, want destination catch-all then incoming unscoped rule", rules)
	}
}
