package service

import (
	"errors"
	"reflect"
	"slices"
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
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	rows := must(f.s.NodeInbounds(f.ctx, n.ID))
	if len(rows) != 3 || rows[0].ID != original.ID || rows[0].Enabled || !reflect.DeepEqual(rows[0].Values, original.Values) {
		t.Fatalf("append did not preserve the original disabled row and its keys")
	}
	if renamed := rows[2]; !renamed.Enabled || renamed.Tag != original.Tag+"-2" ||
		renamed.TemplateID != original.TemplateID || renamed.TemplateTag != original.TemplateTag {
		t.Fatalf("unexpected provenance or tag on renamed row: %+v", renamed)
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
			if !slices.Equal(preview.Problems, []string{want}) || len(preview.RuleProblems) != 0 {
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
