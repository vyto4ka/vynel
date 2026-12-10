package service

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func TestApplyNodeConfigMergeTemplates(t *testing.T) {
	const xhttp = "vless-xhttp-tls"
	const hysteria = "hysteria2"
	preset, ok := xrayconf.GetBuiltinPreset(hysteria)
	if !ok {
		t.Fatal("hysteria2 preset not found")
	}
	for _, tc := range []struct {
		name  string
		input NodeConfigApplyInput
	}{
		{"append", NodeConfigApplyInput{TemplateID: hysteria, Append: true}},
		{"append pasted config", NodeConfigApplyInput{ConfigJSON: preset.ConfigJSON, Ports: preset.Ports, Append: true}},
		{"multiple", NodeConfigApplyInput{TemplateIDs: []string{xhttp, hysteria}}},
		{"combined and deduped", NodeConfigApplyInput{TemplateID: xhttp, TemplateIDs: []string{" " + hysteria, xhttp, hysteria}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
			f.nginxNode(t, n)
			if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, n.Domain); err != nil {
				t.Fatal(err)
			}
			if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
				t.Fatal(err)
			}
			var firstID int64
			if tc.input.Append {
				first := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: xhttp}))
				firstID = first.Inbounds[0].NodeInboundID
			}

			preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, tc.input, false))
			if len(preview.Problems) != 0 || len(preview.RuleProblems) != 0 || len(preview.RemovedInbounds) != 0 {
				t.Fatalf("unexpected preview problems: %v, %v, removed %v", preview.Problems, preview.RuleProblems, preview.RemovedInbounds)
			}
			applied := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, tc.input))
			audit := must(store.ListAudit(f.ctx, f.s.st.DB, 1))[0]
			var diff struct {
				TemplateIDs []string `json:"templateIds"`
				Append      *bool    `json:"append"`
			}
			wantTemplates := []string{xhttp, hysteria}
			if tc.input.Append {
				wantTemplates = []string{hysteria}
				if tc.input.ConfigJSON != "" {
					wantTemplates = []string{}
				}
			}
			if err := json.Unmarshal([]byte(audit.Diff), &diff); err != nil ||
				audit.Action != "node.xray_config.apply" || diff.TemplateIDs == nil ||
				!slices.Equal(diff.TemplateIDs, wantTemplates) || diff.Append == nil || *diff.Append != tc.input.Append {
				t.Fatalf("unexpected apply audit entry: %+v", audit)
			}
			if applied.ConfigJSON != preview.ConfigJSON || !reflect.DeepEqual(applied.Ports, preview.Ports) {
				t.Fatal("applied config or port rules differ from preview")
			}
			nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			if preview.TemplateID != "" || nc.TemplateID != "" || nc.TemplateVersion != 0 || nc.AppliedHash != "" {
				t.Fatalf("merged config still linked to a fleet template: %q, version %d, hash %q", nc.TemplateID, nc.TemplateVersion, nc.AppliedHash)
			}
			for _, template := range []string{xhttp, hysteria} {
				fleet := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, template, []int64{n.ID}, []int64{n.ID}))
				if len(fleet.Updated) != 0 {
					t.Fatalf("fleet update for %s overwrote merged config", template)
				}
			}

			rows := must(f.s.NodeInbounds(f.ctx, n.ID))
			if len(rows) != 2 || rows[0].Tag != xhttp || rows[1].Tag != hysteria {
				t.Fatalf("expected %s then %s, got %+v", xhttp, hysteria, applied.Inbounds)
			}
			if tc.input.Append && rows[0].ID != firstID {
				t.Fatalf("append changed the original row ID from %d to %d", firstID, rows[0].ID)
			}
			for _, row := range rows {
				wantTemplate := row.Tag
				if tc.input.ConfigJSON != "" && row.Tag == hysteria {
					wantTemplate = ""
				}
				if row.TemplateID != wantTemplate || row.TemplateTag != row.Tag {
					t.Fatalf("lost inbound provenance: %+v", row)
				}
			}
			ds := must(f.s.DesiredState(f.ctx, n.ID))
			if len(ds.Problems) != 0 {
				t.Fatalf("unexpected problems: %v", ds.Problems)
			}
			xh := inboundByTag(t, ds.Config, xhttp)
			if xh["listen"] != "127.0.0.1" || xh["port"] != float64(10443) {
				t.Fatalf("xhttp not offloaded: %v:%v", xh["listen"], xh["port"])
			}
			hy := inboundByTag(t, ds.Config, hysteria)
			if hy["listen"] != "0.0.0.0" || hy["port"] != float64(443) {
				t.Fatalf("hysteria2 moved: %v:%v", hy["listen"], hy["port"])
			}
			contains(t, ds.Nginx, "listen 443 ssl http2;", "proxy_pass http://127.0.0.1:10443;")

			replaced := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: hysteria}))
			if replaced.TemplateID != hysteria || len(replaced.Inbounds) != 1 || replaced.Inbounds[0].Tag != hysteria {
				t.Fatalf("plain apply did not replace the config: template %q, inbounds %+v", replaced.TemplateID, replaced.Inbounds)
			}
		})
	}
}

func TestApplyNodeConfigAppendSameTemplate(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	const template = "vless-reality-selfsteal"
	const wantProblem = "template " + template + " is already applied to this node"
	input := NodeConfigApplyInput{TemplateID: template}
	before := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	original := must(f.s.NodeInbounds(f.ctx, n.ID))[0]
	input.Append = true
	for _, conflict := range []NodeConfigApplyInput{
		input,
		{TemplateIDs: []string{"hysteria2", " " + template + " "}, Append: true},
	} {
		var invalid *invalidError
		if _, err := f.s.PreviewNodeConfigApply(f.ctx, n.ID, conflict, false); !errors.As(err, &invalid) || invalid.text() != wantProblem {
			t.Fatalf("preview error = %v, want %q", err, wantProblem)
		}
		if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, conflict); !errors.As(err, &invalid) || invalid.text() != wantProblem {
			t.Fatalf("apply error = %v, want %q", err, wantProblem)
		}
	}
	after := must(f.s.GetNodeXrayConfig(f.ctx, n.ID, false))
	if after.ConfigJSON != before.ConfigJSON || len(after.Inbounds) != 1 || after.Inbounds[0].NodeInboundID != original.ID {
		t.Fatalf("conflicting apply changed the original inbound: %+v", after.Inbounds)
	}

	disabled := false
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, original.ID, &disabled, nil, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	detached := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "hysteria2", Append: true}))
	if detached.TemplateID != "" {
		t.Fatalf("expected a detached config, got template %q", detached.TemplateID)
	}
	for _, conflict := range []NodeConfigApplyInput{input, {TemplateID: "hysteria2", Append: true}} {
		var invalid *invalidError
		want := "template " + conflict.TemplateID + " is already applied to this node"
		if _, err := f.s.PreviewNodeConfigApply(f.ctx, n.ID, conflict, false); !errors.As(err, &invalid) || invalid.text() != want {
			t.Fatalf("detached preview error = %v, want %q", err, want)
		}
		if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, conflict); !errors.As(err, &invalid) || invalid.text() != want {
			t.Fatalf("detached apply error = %v, want %q", err, want)
		}
	}
	rows := must(f.s.NodeInbounds(f.ctx, n.ID))
	if len(rows) != 2 || rows[0].ID != original.ID || rows[0].Enabled || !reflect.DeepEqual(rows[0].Values, original.Values) {
		t.Fatalf("append did not preserve the original disabled row and its keys")
	}
}

func TestApplyNodeConfigRejectsDuplicateListeners(t *testing.T) {
	f := newFixture(t)
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "vless", XrayTemplateInput{
		Title:      "VLESS",
		ConfigJSON: `{"inbounds":[{"tag":"vless","protocol":"vless","listen":"0.0.0.0","port":8388,"settings":{"decryption":"none","clients":[]}}]}`,
	}, true))
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "vmess", XrayTemplateInput{
		Title:      "VMess",
		ConfigJSON: `{"inbounds":[{"tag":"vmess","protocol":"vmess","listen":"0.0.0.0","port":8388,"settings":{"clients":[]}}]}`,
	}, true))

	for _, tc := range []struct {
		name  string
		input NodeConfigApplyInput
	}{
		{"multiple", NodeConfigApplyInput{TemplateIDs: []string{"vless", "vmess"}}},
		{"append", NodeConfigApplyInput{TemplateID: "vmess", Append: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: tc.name, Code: tc.name, Country: "nl", Manual: true}))
			var before string
			if tc.input.Append {
				before = must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "vless"})).ConfigJSON
			}
			const want = "xray config: inbounds vless and vmess both listen on tcp 0.0.0.0:8388"
			preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, tc.input, false))
			if !preview.Blocked || preview.CompiledXray != "" || !slices.Equal(preview.Problems, []string{want}) || len(preview.RuleProblems) != 0 {
				t.Fatalf("preview problems = %v, port rule problems = %v, want %q", preview.Problems, preview.RuleProblems, want)
			}
			var invalid *invalidError
			if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, tc.input); !errors.As(err, &invalid) || invalid.text() != want {
				t.Fatalf("apply error = %v, want %q", err, want)
			}
			if after := must(f.s.GetNodeXrayConfig(f.ctx, n.ID, false)); after.ConfigJSON != before {
				t.Fatalf("rejected apply changed the stored config to %s", after.ConfigJSON)
			}
		})
	}
}

func TestPreviewNodeConfigAppendPreservesFallback(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	base := strings.Replace(xrayconf.DefaultBaseJSON, "geoip:private", "geoip:loopback", 1)
	base = strings.Replace(base, `"log":`, `"dns":{"servers":["$NODE_DOMAIN"]},"log":`, 1)
	if err := store.UpsertBaseConfig(f.ctx, f.s.st.DB, &store.BaseConfig{Name: "default", IsDefault: true, JSON: base}); err != nil {
		t.Fatal(err)
	}
	const input = `{"inbounds":[{"tag":"vmess","protocol":"vmess","port":8388}]}`
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: input}))
	before := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, NodeConfigApplyInput{ConfigJSON: input}, false))
	after := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, NodeConfigApplyInput{TemplateID: "hysteria2", Append: true}, false))
	if before.Blocked || after.Blocked {
		t.Fatalf("preview blocked: %v / %v", before.Problems, after.Problems)
	}
	beforeDoc := must(xrayconf.ParseConfigJSON(before.CompiledXray))
	afterDoc := must(xrayconf.ParseConfigJSON(after.CompiledXray))
	beforeRules := beforeDoc["routing"].(map[string]any)["rules"].([]any)
	afterRules := afterDoc["routing"].(map[string]any)["rules"].([]any)
	if len(afterRules) != 2*len(beforeRules) || !reflect.DeepEqual(afterRules[len(beforeRules):], beforeRules) {
		t.Fatalf("fallback rules lost in append: before %v, after %v", beforeRules, afterRules)
	}
	for _, key := range []string{"log", "outbounds", "dns"} {
		if !reflect.DeepEqual(afterDoc[key], beforeDoc[key]) {
			t.Errorf("%s changed after append: %v -> %v", key, beforeDoc[key], afterDoc[key])
		}
	}
}

func TestPreviewNodeConfigMultiTemplateKeepsFallbackRouting(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	base := strings.Replace(xrayconf.DefaultBaseJSON, "geoip:private", "geoip:loopback", 1)
	if err := store.UpsertBaseConfig(f.ctx, f.s.st.DB, &store.BaseConfig{Name: "default", IsDefault: true, JSON: base}); err != nil {
		t.Fatal(err)
	}
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "plain-vmess", XrayTemplateInput{
		Title:      "VMess",
		ConfigJSON: `{"inbounds":[{"tag":"vmess","protocol":"vmess","listen":"0.0.0.0","port":8388,"settings":{"clients":[]}}]}`,
	}, true))
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, NodeConfigApplyInput{TemplateIDs: []string{"plain-vmess", "hysteria2"}}, false))
	if preview.Blocked {
		t.Fatalf("preview blocked: %v", preview.Problems)
	}
	doc := must(xrayconf.ParseConfigJSON(preview.CompiledXray))
	for _, raw := range doc["routing"].(map[string]any)["rules"].([]any) {
		rule := raw.(map[string]any)
		scope, _ := json.Marshal(rule["inboundTag"])
		ips, _ := json.Marshal(rule["ip"])
		if (rule["inboundTag"] == nil || strings.Contains(string(scope), `"vmess"`)) && strings.Contains(string(ips), "geoip:loopback") && rule["outboundTag"] == "BLOCK" {
			return
		}
	}
	t.Fatalf("vmess lost the base BLOCK rule: %s", preview.CompiledXray)
}

func TestPreviewNodeConfigAppendPortRuleIndexes(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Manual: true}))
	const first = `{"inbounds":[{"tag":"first","protocol":"vmess","port":8388}]}`
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: first}))
	nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	bad := xrayconf.PortRule{Kind: xrayconf.RuleOpenPort, Port: 0}
	good := xrayconf.PortRule{Kind: xrayconf.RuleOpenPort, Port: 8080}
	nc.Ports = []xrayconf.PortRule{bad, bad, good}
	if err := store.SaveNodeConfig(f.ctx, f.s.st.DB, nc); err != nil {
		t.Fatal(err)
	}
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, NodeConfigApplyInput{
		Append:     true,
		ConfigJSON: `{"inbounds":[{"tag":"second","protocol":"vmess","port":8389}]}`,
		Ports:      []xrayconf.PortRule{good, {Kind: xrayconf.RuleOpenPort, Port: 70000}},
	}, false))
	if !preview.Blocked || !slices.Equal(preview.PortRuleIndexes, []int{-1, -1, 1}) ||
		len(preview.RuleProblems) != 2 || preview.RuleProblems[0].Index != 0 || preview.RuleProblems[1].Index != 2 {
		t.Fatalf("unexpected preview: blocked %v, indexes %v, problems %v", preview.Blocked, preview.PortRuleIndexes, preview.RuleProblems)
	}
}

func TestApplyNodeConfigSavesMergedTemplateAndLinksNode(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	const saved = "combined"
	applied := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		TemplateIDs:    []string{"vless-xhttp-tls", "hysteria2"},
		SaveAsTemplate: &SaveAsTemplateSpec{ID: saved, Title: "Combined"},
	}))
	nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	if applied.TemplateID != saved || nc.TemplateID != saved || nc.TemplateVersion == 0 || nc.AppliedHash == "" {
		t.Fatalf("node did not bind to saved template: %+v", nc)
	}
	rows := must(f.s.NodeInbounds(f.ctx, n.ID))
	if len(rows) != 2 {
		t.Fatalf("expected two inbounds, got %d", len(rows))
	}
	for _, row := range rows {
		if row.TemplateID != saved || row.TemplateTag != row.Tag {
			t.Errorf("inbound not linked to saved template: %+v", row)
		}
	}
}

func TestApplyNodeConfigRejectsSaveAsTemplateWithAppend(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Manual: true}))
	input := NodeConfigApplyInput{
		Append:         true,
		ConfigJSON:     `{"inbounds":[{"tag":"vmess","protocol":"vmess","port":8388}]}`,
		SaveAsTemplate: &SaveAsTemplateSpec{Title: "Saved config"},
	}
	const want = "cannot save as template when appending to a node configuration"
	var invalid *invalidError
	if _, err := f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false); !errors.As(err, &invalid) || invalid.text() != want {
		t.Fatalf("preview error = %v, want %q", err, want)
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); !errors.As(err, &invalid) || invalid.text() != want {
		t.Fatalf("apply error = %v, want %q", err, want)
	}
}
