package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func TestCaddyNodeConfigRejectsLayoutRequiringSNIRouter(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	input := NodeConfigApplyInput{TemplateIDs: []string{"vless-reality-selfsteal", "vless-xhttp-reality-std"}}
	preset, _ := xrayconf.GetBuiltinPreset(input.TemplateIDs[0])
	input.TemplateID = input.TemplateIDs[0]
	input.ConfigJSON = strings.ReplaceAll(preset.ConfigJSON, "$NODE_DOMAIN", "other.example.com")
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false))
	if !strings.Contains(preview.CompiledNginx, "ssl_preread on;") || strings.Contains(preview.CompiledNginx, "uses Caddy") {
		t.Fatalf("expected an nginx SNI router for a new node, got %q", preview.CompiledNginx)
	}
	detail := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	if len(detail.Problems) != 0 || !strings.Contains(detail.CompiledNginx, "ssl_preread on;") {
		t.Fatalf("new node apply did not return the validated SNI router: %v, %q", detail.Problems, detail.CompiledNginx)
	}
	for _, tag := range []string{"vless-reality", "vless-xhttp-reality"} {
		inboundByTag(t, []byte(detail.CompiledXray), tag)
	}

	must0(t, store.SetNodeFacts(f.ctx, f.s.st.DB, n.ID, store.NodeFacts{Capabilities: []string{"inventory"}}))
	if p := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false)); !slices.ContainsFunc(p.Problems, func(s string) bool { return strings.Contains(s, "both listen") }) {
		t.Errorf("Caddy preview should report both TCP listeners on 443, got %v", p.Problems)
	}
	must0(t, store.SetNodeRuntime(f.ctx, f.s.st.DB, n.ID, store.NodeRuntime{}))
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "both listen") {
		t.Errorf("Caddy apply should reject both TCP listeners on 443, got %v", err)
	}
	input.ConfigJSON = strings.Replace(input.ConfigJSON, `"port": 443`, `"port": 9443`, 1)
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	rows := must(f.s.NodeInbounds(f.ctx, n.ID))
	port := 443
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, rows[0].ID, nil, nil, nil, false, &port); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "both listen") {
		t.Errorf("Caddy binding should reject both TCP listeners on 443, got %v", err)
	}
}

func TestCaddyNodeConfigReportsBlockedPanelSite(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	must0(t, store.SetNodeRuntime(f.ctx, f.s.st.DB, n.ID, store.NodeRuntime{}))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
	preset, _ := xrayconf.GetBuiltinPreset("vless-reality-selfsteal")
	input := NodeConfigApplyInput{
		TemplateID: preset.ID,
		ConfigJSON: strings.ReplaceAll(preset.ConfigJSON, "127.0.0.1:8443", "other.example.com:443"),
		Ports:      preset.Ports[:1],
	}
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false))
	if !slices.ContainsFunc(preview.Problems, func(p string) bool { return strings.Contains(p, "the site cannot hide behind it") }) {
		t.Errorf("Caddy preview should report the blocked site, got %v", preview.Problems)
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "the site cannot hide behind it") {
		t.Errorf("Caddy apply should reject the blocked site, got %v", err)
	}
}

func TestCaddyNodeConfigIgnoresNginxSnippet(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	must0(t, store.SetNodeRuntime(f.ctx, f.s.st.DB, n.ID, store.NodeRuntime{}))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, n.Domain))
	preset, _ := xrayconf.GetBuiltinPreset("vless-xhttp-tls")
	ports := slices.Clone(preset.Ports)
	ports[1].ServerSnippet = "location / {"
	input := NodeConfigApplyInput{TemplateID: preset.ID, TemplateIDs: []string{"hysteria2"}, Ports: ports}
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false))
	if len(preview.Problems) != 0 || !strings.HasPrefix(preview.CompiledNginx, "# ") || !strings.Contains(preview.CompiledNginx, "Caddy") {
		t.Errorf("Caddy preview should ignore nginx snippet and identify Caddy, got problems %v and nginx preview %q", preview.Problems, preview.CompiledNginx)
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); err != nil {
		t.Fatalf("Caddy apply should ignore nginx snippet, got %v", err)
	}
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, must(f.s.NodeInbounds(f.ctx, n.ID))[0].ID, nil, nil, nil, false, nil); err != nil {
		t.Errorf("Caddy binding should ignore nginx snippet, got %v", err)
	}
	desired := must(f.s.DesiredState(f.ctx, n.ID))
	if len(desired.Problems) != 0 {
		t.Fatalf("unexpected desired state problems: %v", desired.Problems)
	}
	for _, cfg := range [][]byte{preview.RawXrayForTest, desired.Config} {
		xhttp := inboundByTag(t, cfg, preset.ID)
		hysteria := inboundByTag(t, cfg, "hysteria2")
		if xhttp["listen"] != "127.0.0.1" || xhttp["port"] != float64(10443) || hysteria["port"] != float64(443) {
			t.Fatalf("expected XHTTP behind Caddy and Hysteria2 on UDP 443, got %v and %v", xhttp, hysteria)
		}
	}
}

func TestFleetTemplateUpdateSkipsConflictingBinding(t *testing.T) {
	f := newFixture(t)
	bad, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	good := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "DE", Country: "de"}))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, "444"))
	const template = "two-inbounds"
	in := XrayTemplateInput{Title: "Two inbounds", ConfigJSON: `{"inbounds":[
		{"tag":"first","port":443,"protocol":"vless","settings":{"decryption":"none"}},
		{"tag":"second","port":9443,"protocol":"vless","settings":{"decryption":"none"}}
	]}`}
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, template, in, true))
	apply := NodeConfigApplyInput{TemplateID: template}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, bad.ID, apply))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, good.ID, apply))
	port := 8443
	row := must(f.s.NodeInbounds(f.ctx, bad.ID))[0]
	must0(t, f.s.SetNodeInboundBinding(f.ctx, ActorCLI, row.ID, nil, nil, nil, false, &port))
	before := must(store.GetNodeConfig(f.ctx, f.s.st.DB, bad.ID))
	in.ConfigJSON = strings.Replace(in.ConfigJSON, `9443`, `8443`, 1)
	tpl := must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, template, in, false))
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, bad.ID, apply); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "both listen") {
		t.Fatalf("individual apply should fail with the preserved binding, got %v", err)
	}
	result := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, template, nil, nil))
	if !slices.Equal(result.Updated, []string{good.Code}) || len(result.Skipped) != 1 ||
		!strings.Contains(result.Skipped[0], bad.Code) || !strings.Contains(result.Skipped[0], "both listen") {
		t.Errorf("fleet update should skip the conflicting node and update the other, got %+v", result)
	}
	if after := must(store.GetNodeConfig(f.ctx, f.s.st.DB, bad.ID)); !reflect.DeepEqual(before, after) {
		t.Error("fleet update changed the conflicting node's config")
	}
	if after := must(store.GetNodeConfig(f.ctx, f.s.st.DB, good.ID)); after.TemplateVersion != tpl.Version {
		t.Errorf("valid node template version = %d, want %d", after.TemplateVersion, tpl.Version)
	}
}

func TestFleetTemplateUpdateRechecksLayout(t *testing.T) {
	for _, change := range []string{"config", "domain", "capabilities", "address", "API port", "heartbeat"} {
		t.Run(change, func(t *testing.T) {
			testFleetTemplateUpdateRechecksLayout(t, change)
		})
	}
}

func testFleetTemplateUpdateRechecksLayout(t *testing.T, change string) {
	t.Helper()
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	const template = "vless-reality-selfsteal"
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: template}))
	expected := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	audit := must(store.ListAudit(f.ctx, f.s.st.DB, 100))
	event := must(store.LastEventID(f.ctx, f.s.st.DB))
	wakeups := 0
	f.s.OnChange = func() { wakeups++ }

	dir := t.TempDir()
	bin := filepath.Join(dir, "nginx")
	must0(t, os.WriteFile(bin, []byte(`#!/bin/sh
case "$1" in
  -V|-v) echo 'nginx version: nginx/1.26.3' >&2; exit 0 ;;
esac
dir=${0%/*}
: > "$dir/checking"
while [ ! -f "$dir/release" ]; do sleep 0.01; done
`), 0700))
	original := NginxCheckBin
	t.Cleanup(func() { NginxCheckBin = original })
	NginxCheckBin = bin
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	var result *FleetUpdateResult
	var updateErr error
	go func() {
		defer close(done)
		result, updateErr = f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, template, nil, nil)
	}()
	release := filepath.Join(dir, "release")
	defer func() {
		_ = os.WriteFile(release, nil, 0600)
		<-done
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(dir, "checking")); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("fleet update finished before nginx validation: %+v, %v", result, updateErr)
		case <-ctx.Done():
			t.Fatal("timed out waiting for nginx validation")
		case <-ticker.C:
		}
	}
	reason := " (node layout or settings changed during update)"
	switch change {
	case "config":
		expected.TemplateID = ""
		must0(t, store.SaveNodeConfig(ctx, f.s.st.DB, expected))
		reason = " (changed during update)"
	case "domain":
		n.Domain = "new.example.com"
		must0(t, store.UpdateNode(ctx, f.s.st.DB, n))
	case "capabilities":
		must0(t, store.SetNodeFacts(ctx, f.s.st.DB, n.ID, store.NodeFacts{Capabilities: []string{"inventory"}}))
	case "address":
		must0(t, store.UpsertAddress(ctx, f.s.st.DB, &store.Address{
			NodeID: n.ID, IP: "192.0.2.10", Family: "ipv4", OnInterface: true, IsPrimary: true,
		}))
	case "API port":
		must0(t, store.SetSetting(ctx, f.s.st.DB, SettingXrayAPIPort, "443"))
	case "heartbeat":
		// A live node keeps reporting during the update: that is not a layout change.
		must0(t, store.SetStatsCursor(ctx, f.s.st.DB, n.ID, "epoch", 42))
		must0(t, store.SetNodeRuntime(ctx, f.s.st.DB, n.ID, store.NodeRuntime{AgentVersion: "9.9.9", AppliedHash: "x"}))
		must0(t, store.SetSetting(ctx, f.s.st.DB, nodeInventoryKey(n.ID), `{"agent":{}}`))
		must0(t, store.SetSetting(ctx, f.s.st.DB, SettingBotSummaryLast, "2026-12-10"))
	}
	must0(t, os.WriteFile(release, nil, 0600))
	<-done
	must0(t, updateErr)
	if change == "heartbeat" {
		if !slices.Equal(result.Updated, []string{n.Code}) || len(result.Skipped) != 0 {
			t.Errorf("fleet update should go through a heartbeat, got %+v", result)
		}
		return
	}
	if len(result.Updated) != 0 || !slices.Equal(result.Skipped, []string{n.Code + reason}) {
		t.Errorf("fleet update should skip the changed node, got %+v", result)
	}
	if after := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID)); !reflect.DeepEqual(after, expected) {
		t.Error("fleet update overwrote the edited node config")
	}
	if wakeups != 0 || !reflect.DeepEqual(audit, must(store.ListAudit(f.ctx, f.s.st.DB, 100))) ||
		event != must(store.LastEventID(f.ctx, f.s.st.DB)) {
		t.Fatal("fleet update with only skipped nodes published a change")
	}
}

func TestFleetTemplateUpdateWithoutMatchingNodes(t *testing.T) {
	f := newFixture(t)
	audit := must(store.ListAudit(f.ctx, f.s.st.DB, 100))
	event := must(store.LastEventID(f.ctx, f.s.st.DB))
	f.s.OnChange = func() { t.Error("fleet update with no matching nodes woke the reconciler") }

	result := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, "vless-reality-selfsteal", nil, nil))
	if len(result.Updated) != 0 || len(result.Skipped) != 0 ||
		!reflect.DeepEqual(audit, must(store.ListAudit(f.ctx, f.s.st.DB, 100))) ||
		event != must(store.LastEventID(f.ctx, f.s.st.DB)) {
		t.Fatalf("fleet update with no matching nodes published a change: %+v", result)
	}
}

func TestFleetTemplateUpdateReturnsPreviewStoreError(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	const template = "vless-reality-selfsteal"
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: template}))
	must(f.s.st.DB.ExecContext(f.ctx, "DROP TABLE geo_files"))

	result, err := f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, template, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "geo_files") || len(result.Skipped) != 0 || len(result.Updated) != 0 {
		t.Fatalf("expected the preview database error, got %+v, %v", result, err)
	}
}

func TestFleetTemplateUpdateReportsOnlyCommittedNodes(t *testing.T) {
	f := newFixture(t)
	const template = "vless-reality-selfsteal"
	var before []*store.NodeXrayConfig
	for _, country := range []string{"nl", "de"} {
		n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: country, Country: country, Domain: country + ".example.com"}))
		must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: template}))
		nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
		nc.TemplateVersion = 0
		must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))
		before = append(before, nc)
	}
	must(f.s.st.DB.ExecContext(f.ctx, `CREATE TRIGGER reject_second_fleet_update BEFORE UPDATE ON node_configs
		WHEN OLD.node_id > (SELECT MIN(node_id) FROM node_configs)
		BEGIN SELECT RAISE(ABORT, 'fleet update rejected'); END;`))
	f.s.OnChange = func() { t.Error("rolled-back fleet update woke the reconciler") }

	result, err := f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, template, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "fleet update rejected") || len(result.Updated) != 0 {
		t.Fatalf("expected the transaction error with no updated nodes, got %+v, %v", result, err)
	}
	for _, expected := range before {
		if got := must(store.GetNodeConfig(f.ctx, f.s.st.DB, expected.NodeID)); !reflect.DeepEqual(got, expected) {
			t.Fatalf("failed transaction saved config for node %d", expected.NodeID)
		}
	}
}

func TestNodeConfigAllowsPanelSessionPathsWarning(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "nl.example.com")
	f.nginxNode(t, n)
	must0(t, f.s.EnsureWebDefaults(f.ctx))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubPrefix, "/"))
	must0(t, f.s.SetLoginMode(f.ctx, ActorCLI, ModeLink))
	must0(t, f.s.SetSessionPaths(f.ctx, ActorCLI, true))
	input := NodeConfigApplyInput{TemplateID: "vless-reality-selfsteal"}
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false))
	if !slices.ContainsFunc(preview.Problems, func(p string) bool {
		return strings.Contains(p, "subscription links at the domain root conflict with session paths")
	}) {
		t.Fatalf("expected session paths warning, got %v", preview.Problems)
	}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	row := must(f.s.NodeInbounds(f.ctx, n.ID))[0]
	must0(t, f.s.SetNodeInboundBinding(f.ctx, ActorCLI, row.ID, nil, nil, nil, false, nil))
	result := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, input.TemplateID, nil, nil))
	if !slices.Equal(result.Updated, []string{n.Code}) || len(result.Skipped) != 0 {
		t.Errorf("fleet update should allow the session paths warning, got %+v", result)
	}
}

func TestNodeConfigUsesGlobalXrayAPIPort(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Manual: true}))
	input := NodeConfigApplyInput{ConfigJSON: `{"inbounds":[{"tag":"proxy","port":12085,"protocol":"vless","settings":{"decryption":"none"}}]}`}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort, "12085"))
	const conflict = "inbound proxy conflicts with the Xray API listener on 127.0.0.1:12085"
	if p := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false)); !slices.ContainsFunc(p.Problems, func(s string) bool { return strings.Contains(s, conflict) }) {
		t.Errorf("preview should report the global API port conflict, got %v", p.Problems)
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), conflict) {
		t.Errorf("apply should report the global API port conflict, got %v", err)
	}
	row := must(f.s.NodeInbounds(f.ctx, n.ID))[0]
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, row.ID, nil, nil, nil, false, nil); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), conflict) {
		t.Errorf("binding should report the global API port conflict, got %v", err)
	}
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort+"."+n.Code, "12086"))
	preview := must(f.s.PreviewNodeConfigApply(f.ctx, n.ID, input, false))
	contains(t, preview.CompiledXray, "127.0.0.1:12086")
	desired := must(f.s.DesiredState(f.ctx, n.ID))
	contains(t, string(desired.Config), "127.0.0.1:12086")
}

func TestNodeXrayAPIAddrFallsBackFromEmptySettings(t *testing.T) {
	f := newFixture(t)
	const code = "NL"
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort, "12085"))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort+"."+code, ""))
	if got := must(f.s.nodeXrayAPIAddr(f.ctx, code)); got != "127.0.0.1:12085" {
		t.Fatalf("empty node setting: got %q", got)
	}
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort, ""))
	if got := must(f.s.nodeXrayAPIAddr(f.ctx, code)); got != "127.0.0.1:10085" {
		t.Fatalf("empty global setting: got %q", got)
	}
}

func TestNodeConfigChecksGeneratedNginx(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	input := NodeConfigApplyInput{TemplateID: "vless-reality-selfsteal"}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input))

	const diagnostic = "nginx syntax check failed"
	bin := filepath.Join(t.TempDir(), "nginx")
	must0(t, os.WriteFile(bin, []byte(`#!/bin/sh
case "$1" in
  -V|-v) echo 'nginx version: nginx/1.26.3' >&2; exit 0 ;;
esac
echo '`+diagnostic+`' >&2
exit 1
`), 0700))
	original := NginxCheckBin
	t.Cleanup(func() { NginxCheckBin = original })
	NginxCheckBin = bin
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, input); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), diagnostic) {
		t.Errorf("apply should report the failed nginx check, got %v", err)
	}
	result := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, input.TemplateID, nil, nil))
	if len(result.Updated) != 0 || len(result.Skipped) != 1 || !strings.Contains(result.Skipped[0], diagnostic) {
		t.Errorf("fleet update should skip the node after the failed nginx check, got %+v", result)
	}
}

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
