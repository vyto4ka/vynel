package xrayconf

import (
	"reflect"
	"slices"
	"testing"
)

func TestBuildConfigWithWarpOrdering(t *testing.T) {
	base, err := ParseBase(DefaultBaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildConfig(NodeConfig{
		Base:    base,
		APIAddr: "127.0.0.1:10085",
		Inbounds: []*RenderedInbound{
			{
				Tag:      "vless-1",
				Protocol: "vless",
				EgressIP: "203.0.113.10",
				Inbound: map[string]any{
					"tag":      "vless-1",
					"listen":   "0.0.0.0",
					"port":     443,
					"protocol": "vless",
					"settings": map[string]any{"decryption": "none"},
				},
			},
		},
		FrontRules: []any{
			map[string]any{"user": []any{"1.c1"}, "outboundTag": "CASCADE_1"},
		},
		Warp: &WarpConfig{
			SecretKey:     "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			Addresses:     []string{"172.16.0.2/32", "2606:4700:110::1/128"},
			PeerPublicKey: "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo=",
			Reserved:      []int{10, 20, 30},
			Endpoint:      "engage.cloudflareclient.com:2408",
			MTU:           1280,
			Keepalive:     25,
			Domains:       []string{"geosite:openai"},
			IPs:           []string{"geoip:netflix"},
		},
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}

	// Verify VYNEL_WARP outbound has noKernelTun=true.
	obs := cfg["outbounds"].([]any)
	var warpOut map[string]any
	for _, o := range obs {
		m := o.(map[string]any)
		if m["tag"] == WarpTag {
			warpOut = m
		}
	}
	if warpOut == nil {
		t.Fatalf("missing %s outbound", WarpTag)
	}
	settings := warpOut["settings"].(map[string]any)
	if settings["noKernelTun"] != true {
		t.Fatalf("noKernelTun must be true, got %v", settings["noKernelTun"])
	}
	if warpOut["targetStrategy"] != "ForceIPv4v6" {
		t.Fatalf("targetStrategy must be ForceIPv4v6, got %v", warpOut["targetStrategy"])
	}
	sockopt := warpOut["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	if sockopt["domainStrategy"] != "ForceIPv4v6" {
		t.Fatalf("sockopt.domainStrategy must be ForceIPv4v6, got %v", sockopt["domainStrategy"])
	}

	// Verify routing.domainStrategy auto-set to IPIfNonMatch.
	routing := cfg["routing"].(map[string]any)
	if routing["domainStrategy"] != "IPIfNonMatch" {
		t.Fatalf("expected IPIfNonMatch, got %v", routing["domainStrategy"])
	}

	// Verify exact rule order: CASCADE -> BLOCK(x3) -> WARP_PROBE -> WARP_DOM -> WARP_IP -> DIRECT@ip -> DIRECT.
	rules := routing["rules"].([]any)
	wantTags := []string{"CASCADE_1", "BLOCK", "BLOCK", "BLOCK", WarpTag, WarpTag, WarpTag, "DIRECT@203.0.113.10", "DIRECT"}
	if len(rules) != len(wantTags) {
		t.Fatalf("expected %d rules, got %d: %#v", len(wantTags), len(rules), rules)
	}
	for i, want := range wantTags {
		got := rules[i].(map[string]any)["outboundTag"]
		if got != want {
			t.Fatalf("rule %d: want outboundTag %q, got %q", i, want, got)
		}
	}
}

func TestBuildConfigMergedPresetsBlockBeforeRedirect(t *testing.T) {
	const xhttp = "vless-xhttp-tls"
	const hysteria = "hysteria2"
	for _, scoped := range []bool{false, true} {
		for _, redirect := range []string{"DIRECT@203.0.113.10", WarpTag} {
			name := "shared routing/" + redirect
			if scoped {
				name = "distinct routing/" + redirect
			}
			t.Run(name, func(t *testing.T) {
				dstPreset, _ := GetBuiltinPreset(xhttp)
				srcPreset, _ := GetBuiltinPreset(hysteria)
				dst := mergeTestConfig(t, dstPreset.ConfigJSON)
				src := mergeTestConfig(t, srcPreset.ConfigJSON)
				if scoped {
					routing := dst["routing"].(map[string]any)
					rules := routing["rules"].([]any)
					routing["rules"] = slices.Insert(rules, len(rules)-1, any(map[string]any{
						"ip": []any{"geoip:ru"}, "outboundTag": "BLOCK",
					}))
				}
				doc, ports, _ := MergeConfigs(dst, dstPreset.Ports, src, srcPreset.Ports)
				raw, err := MarshalIndent(doc)
				if err != nil {
					t.Fatal(err)
				}
				rendered, err := RenderNodeDocument(string(raw), ports, nil, NodeContext{Domain: "node.example"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				nc := NodeConfig{Base: rendered.Base, Inbounds: rendered.Inbounds, APIAddr: "127.0.0.1:10085"}
				if redirect == WarpTag {
					nc.Warp = &WarpConfig{
						SecretKey: "test-key", Addresses: []string{"172.16.0.2/32"},
						Endpoint: "engage.cloudflareclient.com:2408", RouteAll: true,
					}
				} else {
					for _, inbound := range nc.Inbounds {
						inbound.EgressIP = "203.0.113.10"
					}
				}
				cfg, err := BuildConfig(nc)
				if err != nil {
					t.Fatal(err)
				}
				rules := cfg["routing"].(map[string]any)["rules"].([]any)
				assertUniqueRuleTags(t, rules)
				for _, tag := range []string{xhttp, hysteria} {
					want := []string{"geoip:private", "geosite:private", "bittorrent"}
					if scoped && tag == xhttp {
						want = append(want, "geoip:ru")
					}
					want = append(want, redirect, "DIRECT")
					var got []string
					for _, raw := range rules {
						rule := raw.(map[string]any)
						if scope := routingInboundTags(rule); len(scope) > 0 && !slices.Contains(scope, tag) {
							continue
						}
						outbound := rule["outboundTag"].(string)
						if outbound == "BLOCK" {
							for _, field := range []string{"ip", "domain", "protocol"} {
								got = append(got, stringSlice(rule[field])...)
							}
						} else {
							got = append(got, outbound)
						}
						if outbound == "DIRECT" {
							break
						}
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s sees %v, want %v", tag, got, want)
					}
				}
			})
		}
	}
}

func TestInsertBeforeDirectRulesDisjointScopesAndRemainder(t *testing.T) {
	const existing = `{"rules":[
		{"ruleTag":"directA","inboundTag":"a","outboundTag":"DIRECT"},
		{"ruleTag":"blockBC","inboundTag":["b","c"],"outboundTag":"BLOCK"},
		{"ruleTag":"directAB","inboundTag":["a","b"],"outboundTag":"DIRECT"}
	]}`
	for _, catchAll := range []bool{false, true} {
		routing := mergeTestConfig(t, existing)
		if catchAll {
			routing["rules"] = append(routing["rules"].([]any), map[string]any{"ruleTag": "catchAll", "outboundTag": "DIRECT"})
		}
		insertBeforeDirectRules(routing, "DIRECT", []any{
			map[string]any{"ruleTag": "scoped", "inboundTag": "a,c", "outboundTag": WarpTag},
			map[string]any{"ruleTag": "unscoped", "outboundTag": WarpTag},
		})
		var got []string
		for _, raw := range routing["rules"].([]any) {
			rule := raw.(map[string]any)
			got = append(got, append([]string{rule["ruleTag"].(string)}, routingInboundTags(rule)...)...)
		}
		want := []string{"scoped", "a", "unscoped", "a", "directA", "a", "blockBC", "b", "c",
			"unscoped", "b", "directAB", "a", "b", "scoped", "c", "unscoped"}
		if catchAll {
			want = append(want, "catchAll")
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("catch-all %v: got %v, want %v", catchAll, got, want)
		}
	}
}

func TestBuildConfigWithWarpMasque(t *testing.T) {
	base, err := ParseBase(DefaultBaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []string{"masque-h3", "masque-h2"} {
		cfg, err := BuildConfig(NodeConfig{
			Base:    base,
			APIAddr: "127.0.0.1:10085",
			Warp: &WarpConfig{
				Transport:     tr,
				SecretKey:     "-----BEGIN PRIVATE KEY-----\ntest\n-----END PRIVATE KEY-----\n",
				PeerPublicKey: "-----BEGIN PUBLIC KEY-----\npeer\n-----END PUBLIC KEY-----\n",
				Addresses:     []string{"172.16.0.2/32", "2606:4700:110::2/128"},
				Endpoint:      "162.159.198.2:443",
				Domains:       []string{"geosite:openai"},
			},
		})
		if err != nil {
			t.Fatalf("BuildConfig(%s): %v", tr, err)
		}
		obs := cfg["outbounds"].([]any)
		var warpOut map[string]any
		for _, o := range obs {
			m := o.(map[string]any)
			if m["tag"] == WarpTag {
				warpOut = m
			}
		}
		if warpOut == nil || warpOut["protocol"] != "masque" {
			t.Fatalf("expected masque outbound for %s, got %#v", tr, warpOut)
		}
		ss := warpOut["streamSettings"].(map[string]any)
		alpn := ss["tlsSettings"].(map[string]any)["alpn"].([]any)
		wantALPN := "h3"
		if tr == "masque-h2" {
			wantALPN = "h2"
		}
		if len(alpn) != 1 || alpn[0] != wantALPN {
			t.Fatalf("expected alpn [%s], got %#v", wantALPN, alpn)
		}
	}
}

// assertUniqueRuleTags fails like Xray does on a repeated ruleTag.
func assertUniqueRuleTags(t *testing.T, rules []any) {
	t.Helper()
	seen := map[string]bool{}
	for _, raw := range rules {
		tag, _ := raw.(map[string]any)["ruleTag"].(string)
		if tag != "" && seen[tag] {
			t.Fatalf("duplicate ruleTag %q in %v", tag, rules)
		}
		seen[tag] = true
	}
}

func TestBuildConfigWarpScopedDirectsKeepRuleTagsUnique(t *testing.T) {
	base := mergeTestConfig(t, `{"outbounds":[{"tag":"DIRECT","protocol":"freedom"}],"routing":{"rules":[
		{"ruleTag":"directA","inboundTag":["a"],"outboundTag":"DIRECT"},
		{"ruleTag":"directB","inboundTag":["b"],"outboundTag":"DIRECT"},
		{"ruleTag":"WARP_ALL-2","outboundTag":"DIRECT"}
	]}}`)
	cfg, err := BuildConfig(NodeConfig{Base: base, APIAddr: "127.0.0.1:10085", Warp: &WarpConfig{
		SecretKey: "test-key", Addresses: []string{"172.16.0.2/32"},
		Endpoint: "engage.cloudflareclient.com:2408", RouteAll: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]any)
	assertUniqueRuleTags(t, rules)
	var warp []string
	for _, raw := range rules {
		if rule := raw.(map[string]any); rule["outboundTag"] == WarpTag {
			warp = append(warp, rule["ruleTag"].(string))
		}
	}
	if !slices.Equal(warp, []string{"WARP_ALL", "WARP_ALL-3", "WARP_PROBE", "WARP_ALL-4"}) {
		t.Fatalf("WARP rule tags = %v", warp)
	}
}

func TestRoutingInboundTagsTrimsStringList(t *testing.T) {
	for raw, want := range map[string][]string{"": nil, " , ": nil, "a, b ,c": {"a", "b", "c"}} {
		if got := routingInboundTags(map[string]any{"inboundTag": raw}); !slices.Equal(got, want) {
			t.Errorf("routingInboundTags(%q) = %q, want %q", raw, got, want)
		}
	}
}
