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
			{"inboundTag":["api"],"outboundTag":"api"},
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
	if rules := doc["routing"].(map[string]any)["rules"]; !reflect.DeepEqual(rules, []any{catchAll, catchAll, private}) {
		t.Fatalf("rules = %v, want destination rules before unscoped incoming rules", rules)
	}
}

func TestMergeConfigsRenamesDuplicateRuleTags(t *testing.T) {
	dst := mergeTestConfig(t, `{"inbounds":[{"tag":"a","protocol":"vless"}],"routing":{"rules":[{"ruleTag":"block","inboundTag":["a"],"ip":["geoip:private"],"outboundTag":"BLOCK"}]}}`)
	src := mergeTestConfig(t, `{"inbounds":[{"tag":"b","protocol":"vless"}],"routing":{"rules":[{"ruleTag":"block","ip":["geoip:ru"],"outboundTag":"BLOCK"}]}}`)
	doc, _, _ := MergeConfigs(dst, nil, src, nil)
	rules := doc["routing"].(map[string]any)["rules"].([]any)
	assertUniqueRuleTags(t, rules)
	if len(rules) != 2 || rules[0].(map[string]any)["ruleTag"] != "block" || rules[1].(map[string]any)["ruleTag"] != "block-2" {
		t.Fatalf("rules = %v, want incoming block first and existing renamed", rules)
	}
}

func TestMergeConfigsIdenticalRoutesAfterTagRewrite(t *testing.T) {
	dst := mergeTestConfig(t, `{
		"inbounds":[{"protocol":"dokodemo-door","tag":"api"}],
		"routing":{"rules":[{"inboundTag":"api","outboundTag":"api"},{"outboundTag":"DIRECT","network":"tcp,udp"}]}
	}`)
	src := mergeTestConfig(t, `{
		"inbounds":[{"protocol":"dokodemo-door","tag":"API"},{"protocol":"vless","tag":"proxy"}],
		"routing":{"rules":[{"inboundTag":"API","outboundTag":"api"},{"outboundTag":"DIRECT","network":"tcp,udp"}]}
	}`)
	doc, _, _ := MergeConfigs(dst, nil, src, nil)
	if !reflect.DeepEqual(doc["routing"], dst["routing"]) {
		t.Fatalf("identical rules should be shared, got %v", doc["routing"])
	}
}

func TestMergeConfigsInboundTags(t *testing.T) {
	dst := mergeTestConfig(t, `{"inbounds":[{"tag":" proxy "},{"tag":" api ","protocol":"dokodemo-door"}]}`)
	src := mergeTestConfig(t, `{
		"inbounds":[{"tag":"proxy"},{"tag":"proxy"},{"tag":" fresh "},{"tag":"fresh"},
			{"protocol":"vless"},{"tag":"vless-in","protocol":"vless"},{"protocol":"vless"},
			{"tag":"API","protocol":"dokodemo-door"}],
		"routing":{"rules":[
			{"inboundTag":"proxy,fresh,API","outboundTag":"DIRECT"},
			{"inboundTag":[" proxy "," fresh "],"outboundTag":"DIRECT"},
			{"inboundTag":[],"outboundTag":"BLOCK"}
		]}
	}`)
	doc, ports, renames := MergeConfigs(dst, nil, src, []PortRule{{Kind: RuleDirect, InboundTag: "proxy"}, {Kind: RuleDirect, InboundTag: "fresh"}})
	wantTags := []any{"proxy-2", "proxy-3", "fresh", "fresh-2", "vless-in-2", "vless-in", "vless-in-3"}
	inbounds := doc["inbounds"].([]any)
	if len(inbounds) != 2+len(wantTags) {
		t.Fatalf("unexpected inbounds: %v", inbounds)
	}
	for i, tag := range wantTags {
		if got := inbounds[i+2].(map[string]any)["tag"]; got != tag {
			t.Errorf("inbound %d tag = %v, want %v", i, got, tag)
		}
	}
	wantRules := []any{
		map[string]any{"inboundTag": "proxy-2,fresh,api", "outboundTag": "DIRECT"},
		map[string]any{"inboundTag": []any{"proxy-2", "fresh"}, "outboundTag": "DIRECT"},
		map[string]any{"inboundTag": wantTags, "outboundTag": "BLOCK"},
	}
	if got := doc["routing"].(map[string]any)["rules"]; !reflect.DeepEqual(got, wantRules) {
		t.Errorf("rules = %v, want %v", got, wantRules)
	}
	if len(ports) != 2 || ports[0].InboundTag != "proxy-2" || ports[1].InboundTag != "fresh" || renames["API"] != "api" {
		t.Errorf("unexpected port rules %v or renames %v", ports, renames)
	}
}

func TestMergeConfigsRoutingOptionsAndDNS(t *testing.T) {
	src := mergeTestConfig(t, `{
		"inbounds":[{"tag":"proxy"}],
		"dns":{"servers":["9.9.9.9"]},
		"routing":{
			"domainStrategy":"IPIfNonMatch","domainMatcher":"hybrid",
			"balancers":[{"tag":"pool","selector":["proxy"]},{"tag":"pool-2","selector":["proxy"]},{"tag":"shared","selector":["DIRECT"]}],
			"rules":[{"network":"tcp","balancerTag":"pool"},{"network":"udp","balancerTag":"pool-2"}]
		}
	}`)
	t.Run("missing options", func(t *testing.T) {
		doc, _, _ := MergeConfigs(nil, nil, src, nil)
		routing := doc["routing"].(map[string]any)
		if routing["domainStrategy"] != "IPIfNonMatch" || routing["domainMatcher"] != "hybrid" ||
			!reflect.DeepEqual(routing["balancers"], src["routing"].(map[string]any)["balancers"]) || !reflect.DeepEqual(doc["dns"], src["dns"]) {
			t.Fatalf("missing source options: %v", doc)
		}
	})
	t.Run("conflicting options", func(t *testing.T) {
		dst := mergeTestConfig(t, `{
			"dns":{"servers":["localhost"]},
			"routing":{"domainStrategy":"AsIs","domainMatcher":"linear",
				"balancers":[{"tag":"pool","selector":["DIRECT"]},{"tag":"shared","selector":["DIRECT"]}],
				"rules":[{"network":"tcp","balancerTag":"pool"}]}
		}`)
		doc, _, _ := MergeConfigs(dst, nil, src, nil)
		want := mergeTestConfig(t, `{
			"inbounds":[{"tag":"proxy"}],
			"dns":{"servers":["localhost"]},
			"routing":{"domainStrategy":"AsIs","domainMatcher":"linear",
				"balancers":[{"tag":"pool","selector":["DIRECT"]},{"tag":"shared","selector":["DIRECT"]},
					{"tag":"pool-3","selector":["proxy"]},{"tag":"pool-2","selector":["proxy"]}],
				"rules":[{"network":"tcp","balancerTag":"pool-3","inboundTag":["proxy"]},
					{"network":"udp","balancerTag":"pool-2","inboundTag":["proxy"]},{"network":"tcp","balancerTag":"pool"}]}
		}`)
		if !reflect.DeepEqual(doc, want) {
			t.Fatalf("merged config = %v, want %v", doc, want)
		}
	})
}

func mergeTestConfig(t *testing.T, raw string) map[string]any {
	t.Helper()
	doc, err := ParseConfigJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
