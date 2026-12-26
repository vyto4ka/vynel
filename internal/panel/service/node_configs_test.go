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

func TestApplyNodeConfigGrantsDefaultGroupOnlyOnFirstConfig(t *testing.T) {
	f := newFixture(t)
	g := must(f.s.GroupByName(f.ctx, "Основная"))
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, g.ID, store.AccessAll, 0))
	config := NodeConfigApplyInput{
		TemplateIDs: []string{"vless-reality-selfsteal", "hysteria2"}, GrantDefaultGroup: true,
	}
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "FI", Domain: "fi.example.test"}))
	detail := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, config))
	inbounds := must(f.s.NodeInbounds(f.ctx, n.ID))
	count := func() int {
		rules := must(f.s.AccessRules(f.ctx, g.ID))
		return len(ResolveAccess(rules, must(f.s.NodeInbounds(f.ctx, n.ID)))[g.ID])
	}
	if count() != 2 {
		t.Fatal("explicit initial grant should cover both inbounds")
	}
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, g.ID, store.AccessNode, n.ID))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, g.ID, store.AccessNodeInbound, inbounds[0].ID))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: detail.ConfigJSON, Ports: detail.Ports, GrantDefaultGroup: true,
	}))
	if count() != 1 {
		t.Fatal("saving an existing config expanded group access")
	}

	n, _ = must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Domain: "de.example.test"}))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, g.ID, store.AccessNodeExclude, n.ID))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, config))
	if count() != 0 {
		t.Fatal("initial config overrode a node exclusion")
	}
	must0(t, store.DeleteGroup(f.ctx, f.s.Store().DB, g.ID))
	n, _ = must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Domain: "nl.example.test"}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, config))
}

func TestSaveAsTemplateRequiresExplicitReplacement(t *testing.T) {
	f := newFixture(t)
	const title = "Shared template"
	const original = `{"inbounds":[{"tag":"original","protocol":"vmess","port":8388}]}`
	const replacement = `{"inbounds":[{"tag":"replacement","protocol":"vmess","port":8389}]}`
	customClient := &ProfileClient{Custom: true, Mode: "json", Config: `{"dns":{"servers":["192.0.2.53"]}}`}
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "", XrayTemplateInput{Title: title, ConfigJSON: original, Client: customClient}, true))
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Manual", Manual: true}))
	slug := slugifyTemplateTitle(title)
	get := func() *store.XrayTemplate {
		return must(store.GetXrayTemplate(f.ctx, f.s.Store().DB, slug))
	}
	before := get()
	if before.ClientJSON == "" {
		t.Fatal("original template lost custom client JSON")
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: replacement, SaveAsTemplate: &SaveAsTemplateSpec{Title: "   "}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank template title: %v", err)
	}
	in := NodeConfigApplyInput{
		ConfigJSON: replacement, SaveAsTemplate: &SaveAsTemplateSpec{Title: "shared-template"},
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("same normalized slug: want conflict, got %v", err)
	}
	if got := get(); got.Version != before.Version || got.ConfigJSON != before.ConfigJSON {
		t.Fatal("conflicting create modified existing template")
	}
	in.SaveAsTemplate = &SaveAsTemplateSpec{ID: slug, Title: title, Replace: true}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, in))
	if got := get(); got.Version != before.Version+1 || !strings.Contains(got.ConfigJSON, "replacement") || got.ClientJSON != before.ClientJSON {
		t.Fatalf("explicit replacement failed or cleared ClientJSON: version=%d client=%q", got.Version, got.ClientJSON)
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
			contains(t, ds.Nginx, "listen 443 ssl http2;", "grpc_pass grpc://127.0.0.1:10443;", "client_body_buffer_size 1m;")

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

func TestMergeNodeConfigPreservesClientSettingsOnRenamedInbound(t *testing.T) {
	f := newFixture(t)
	first, second := `{"dns":{"servers":["192.0.2.53"]}}`, `{"dns":{"servers":["198.51.100.53"]}}`
	for i, client := range []string{first, second} {
		id := []string{"first", "second"}[i]
		port := []string{"8388", "8389"}[i]
		must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, id, XrayTemplateInput{
			Title:      id,
			ConfigJSON: `{"inbounds":[{"tag":"public","protocol":"vmess","listen":"0.0.0.0","port":` + port + `,"settings":{"clients":[]}}]}`,
			Client:     &ProfileClient{Custom: true, Mode: "json", Config: client},
		}, true))
	}
	for _, mode := range []string{"multiple", "append"} {
		t.Run(mode, func(t *testing.T) {
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: mode, Code: mode, Country: "nl", Manual: true}))
			in := NodeConfigApplyInput{TemplateIDs: []string{"first", "second"}}
			if mode == "append" {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "first"}))
				in = NodeConfigApplyInput{TemplateID: "second", Append: true}
			}
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, in))
			saved := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: saved.ConfigJSON, Ports: saved.Ports}))
			current := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			inbounds := must(f.s.NodeInbounds(f.ctx, n.ID))
			if len(inbounds) != 2 || inbounds[0].Tag == inbounds[1].Tag {
				t.Fatalf("expected two distinct inbound tags, got %v", inbounds)
			}
			for i, ni := range inbounds {
				var c ProfileClient
				want := []string{first, second}[i]
				if err := json.Unmarshal([]byte(current.ClientForInbound(ni.Tag)), &c); err != nil || c.Config != want {
					t.Fatalf("inbound %s: client=%+v (err=%v), want %s", ni.Tag, c, err, want)
				}
			}

			apply := NodeConfigApplyInput{
				ConfigJSON:     current.ConfigJSON,
				Ports:          current.Ports,
				SaveAsTemplate: &SaveAsTemplateSpec{ID: mode + "-unified", Title: "Unified profiles"},
			}
			if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, apply); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "разные клиентские настройки") {
				t.Fatalf("save with distinct client profiles: %v", err)
			}
			apply.Client = &ProfileClient{Custom: true, Mode: "json", Config: first}
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, apply))
			current = must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			savedTemplate := must(store.GetXrayTemplate(f.ctx, f.s.st.DB, apply.SaveAsTemplate.ID))
			if len(current.InboundClients) != 0 || current.ClientJSON == "" || savedTemplate.ClientJSON != current.ClientJSON {
				t.Fatalf("explicit client profile did not replace the per-inbound settings: %+v", current)
			}
			var client ProfileClient
			if err := json.Unmarshal([]byte(current.ClientJSON), &client); err != nil || client.Config != first {
				t.Fatalf("saved client profile = %+v (%v), want %s", client, err, first)
			}
		})
	}
}

func TestNormalizeNodeClientProfiles(t *testing.T) {
	doc := must(xrayconf.ParseConfigJSON(`{"inbounds":[
		{"tag":"api","protocol":"dokodemo-door"},
		{"tag":"z","protocol":"vmess"},
		{"tag":"a","protocol":"vless"},
		{"tag":"b","protocol":"trojan"}
	]}`))
	base, overrides := normalizeNodeClientProfiles(doc, "old", map[string]string{
		"removed": "old", "api": "old", "z": "", "a": "other", "b": "",
	})
	if base != "" || !reflect.DeepEqual(overrides, map[string]string{"a": "other"}) {
		t.Fatalf("first remaining profile not promoted: %q, %v", base, overrides)
	}
	base, overrides = normalizeNodeClientProfiles(doc, "old", map[string]string{"z": "other", "a": "old"})
	if base != "old" || !reflect.DeepEqual(overrides, map[string]string{"z": "other"}) {
		t.Fatalf("base still in use changed: %q, %v", base, overrides)
	}
	base, overrides = normalizeNodeClientProfiles(nil, "old", overrides)
	if base != "old" || overrides != nil {
		t.Fatalf("no client inbounds: %q, %v", base, overrides)
	}
}

func TestRemoveInboundPromotesRemainingClientProfile(t *testing.T) {
	const remaining = `{"inbounds":[{"tag":"b","protocol":"vmess","port":8389}]}`
	for _, tc := range []struct {
		name   string
		client ProfileClient
	}{
		{"custom", ProfileClient{Custom: true, Mode: "json", Config: `{"dns":{"servers":["198.51.100.53"]}}`}},
		{"empty", ProfileClient{}},
	} {
		for _, mode := range []string{"detach", "edit", "edit-and-save"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				f := newFixture(t)
				n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Manual: true}))
				must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "first", XrayTemplateInput{
					Title:      "First",
					ConfigJSON: `{"inbounds":[{"tag":"a","protocol":"vmess","port":8388}]}`,
					Client:     &ProfileClient{Custom: true, Mode: "json", Config: `{"dns":{"servers":["192.0.2.53"]}}`},
				}, true))
				must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "second", XrayTemplateInput{
					Title: "Second", ConfigJSON: remaining, Client: &tc.client,
				}, true))
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateIDs: []string{"first", "second"}}))
				want := must(encodeClient(tc.client))
				checkProfile := func() string {
					t.Helper()
					nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
					if nc.ClientJSON != want || len(nc.InboundClients) != 0 {
						t.Errorf("base = %q, overrides = %v, want only %q", nc.ClientJSON, nc.InboundClients, want)
					}
					return nc.ConfigJSON
				}

				in := NodeConfigApplyInput{ConfigJSON: remaining}
				switch mode {
				case "detach":
					a := must(store.GetNodeInboundByNodeAndTag(f.ctx, f.s.st.DB, n.ID, "a"))
					must0(t, f.s.DetachInbound(f.ctx, ActorCLI, a.ID))
					in.ConfigJSON = checkProfile()
				case "edit":
					must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, in))
					checkProfile()
				}
				in.SaveAsTemplate = &SaveAsTemplateSpec{ID: "remaining", Title: "Remaining"}
				detail, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, in)
				if err != nil {
					t.Fatal(err)
				}
				checkProfile()
				tpl := must(store.GetXrayTemplate(f.ctx, f.s.st.DB, in.SaveAsTemplate.ID))
				if tpl.ClientJSON != want || detail.Client != tc.client {
					t.Fatalf("template = %q, node client = %+v, want %q", tpl.ClientJSON, detail.Client, want)
				}
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
					Append: true, ConfigJSON: `{"inbounds":[{"tag":"c","protocol":"vmess","port":8390}]}`,
				}))
				checkProfile()
			})
		}
	}
}

func TestApplyNodeConfigOmitsServiceInboundsFromClientProfiles(t *testing.T) {
	f := newFixture(t)
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "plain", XrayTemplateInput{
		Title:      "Plain",
		ConfigJSON: `{"inbounds":[{"tag":"plain","protocol":"vmess","port":8388},{"tag":"metrics","protocol":"dokodemo-door","listen":"127.0.0.1","port":10086,"settings":{"address":"127.0.0.1"}}]}`,
	}, true))
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "custom", XrayTemplateInput{
		Title:      "Custom",
		ConfigJSON: `{"inbounds":[{"tag":"custom","protocol":"vmess","port":8389}]}`,
		Client:     &ProfileClient{Custom: true, Mode: "json", Config: `{"dns":{"servers":["192.0.2.53"]}}`},
	}, true))

	for _, mode := range []string{"merge", "append"} {
		t.Run(mode, func(t *testing.T) {
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: mode, Code: mode, Manual: true}))
			apply := NodeConfigApplyInput{TemplateIDs: []string{"plain", "custom"}}
			if mode == "append" {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "plain"}))
				apply = NodeConfigApplyInput{TemplateID: "custom", Append: true}
			}
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, apply))
			nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			plain, hasPlain := nc.InboundClients["plain"]
			if len(nc.InboundClients) != 1 || !hasPlain || plain != "" || nc.ClientJSON == "" {
				t.Fatalf("client profiles: default = %q, overrides = %v", nc.ClientJSON, nc.InboundClients)
			}

			// A stored empty override for a service inbound must not block saving a shared client profile.
			nc.InboundClients = map[string]string{"metrics": ""}
			must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
				ConfigJSON:     nc.ConfigJSON,
				Ports:          nc.Ports,
				SaveAsTemplate: &SaveAsTemplateSpec{ID: mode + "-service", Title: "Service inbound"},
			}))
			if nc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID)); len(nc.InboundClients) != 0 {
				t.Fatalf("in-place edit retained service inbound overrides: %v", nc.InboundClients)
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

func TestXrayTemplatesIncludesCombinedNodes(t *testing.T) {
	const xhttp = "vless-xhttp-tls"
	const hysteria = "hysteria2"

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *fixture, nodeID int64)
	}{
		{
			name: "multiple templates",
			run: func(t *testing.T, f *fixture, nodeID int64) {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateIDs: []string{xhttp, hysteria}}))
			},
		},
		{
			name: "append template",
			run: func(t *testing.T, f *fixture, nodeID int64) {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateID: xhttp}))
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateID: hysteria, Append: true}))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
			tc.run(t, f, n.ID)

			all := must(f.s.XrayTemplates(f.ctx))
			for _, tplID := range []string{xhttp, hysteria} {
				var info *XrayTemplateInfo
				for _, item := range all {
					if item.ID == tplID {
						info = item
						break
					}
				}
				if info == nil {
					t.Fatalf("template %s missing from XrayTemplates()", tplID)
				}
				if info.NodesTotal != 1 || info.NodesOutdated != 0 || info.NodesModified != 0 || len(info.Nodes) != 1 {
					t.Fatalf("%s unexpected fleet summary: %+v", tplID, info)
				}
				ns := info.Nodes[0]
				if ns.NodeID != n.ID || ns.NodeCode != n.Code || !ns.Combined || ns.AppliedVersion != 0 || ns.Outdated || ns.Modified {
					t.Fatalf("%s unexpected node status: %+v", tplID, ns)
				}
				single := must(f.s.GetXrayTemplate(f.ctx, tplID))
				if single.NodesTotal != 1 || len(single.Nodes) != 1 || !single.Nodes[0].Combined {
					t.Fatalf("%s GetXrayTemplate mismatch: %+v", tplID, single)
				}
			}
		})
	}
}

func TestXrayTemplatesMixedFleetAndDetach(t *testing.T) {
	f := newFixture(t)
	n1, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	n2, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))

	// Create a multi-inbound template so we also verify node deduplication when multiple inbounds share one template.
	const multiID = "multi-xhttp"
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, multiID, XrayTemplateInput{
		Title: "Multi XHTTP",
		ConfigJSON: `{
  "inbounds": [
    {"tag":"xhttp-a","port":8443,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}},
    {"tag":"xhttp-b","port":8444,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}}
  ]
}`,
	}, true))

	// n1 combines multi-xhttp + hysteria2; n2 uses multi-xhttp standalone.
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n1.ID, NodeConfigApplyInput{TemplateIDs: []string{multiID, "hysteria2"}}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{TemplateID: multiID}))

	// Bump multi-xhttp to v2 so n2 becomes outdated while n1 remains combined.
	tplV1 := must(f.s.GetXrayTemplate(f.ctx, multiID))
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, multiID, XrayTemplateInput{
		Title: tplV1.Title,
		ConfigJSON: `{
  "inbounds": [
    {"tag":"xhttp-a","port":8445,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}},
    {"tag":"xhttp-b","port":8444,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}}
  ]
}`,
	}, false))

	info := must(f.s.GetXrayTemplate(f.ctx, multiID))
	if info.NodesTotal != 2 || info.NodesOutdated != 1 || info.NodesModified != 0 || len(info.Nodes) != 2 {
		t.Fatalf("unexpected mixed fleet stats: total=%d outdated=%d modified=%d nodes=%+v",
			info.NodesTotal, info.NodesOutdated, info.NodesModified, info.Nodes)
	}
	if info.Nodes[0].NodeID != n1.ID || !info.Nodes[0].Combined || info.Nodes[0].Outdated {
		t.Fatalf("expected n1 combined and not outdated, got %+v", info.Nodes[0])
	}
	if info.Nodes[1].NodeID != n2.ID || info.Nodes[1].Combined || !info.Nodes[1].Outdated {
		t.Fatalf("expected n2 standalone and outdated, got %+v", info.Nodes[1])
	}

	// Fleet update updates only standalone n2, leaving combined n1 untouched.
	res := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, multiID, nil, nil))
	if !slices.Equal(res.Updated, []string{n2.Code}) {
		t.Fatalf("expected fleet update to update only %s, got %+v", n2.Code, res)
	}

	// Detach hysteria2 inbound from n1: hysteria2 no longer lists n1, multi-xhttp still lists n1.
	nis := must(f.s.NodeInbounds(f.ctx, n1.ID))
	var hyID int64
	for _, ni := range nis {
		if ni.TemplateID == "hysteria2" {
			hyID = ni.ID
			break
		}
	}
	if hyID == 0 {
		t.Fatal("hysteria2 inbound not found on n1")
	}
	must0(t, f.s.DetachInbound(f.ctx, ActorCLI, hyID))

	hyInfo := must(f.s.GetXrayTemplate(f.ctx, "hysteria2"))
	if hyInfo.NodesTotal != 0 || len(hyInfo.Nodes) != 0 {
		t.Fatalf("detached template still lists node: %+v", hyInfo.Nodes)
	}
	multiAfter := must(f.s.GetXrayTemplate(f.ctx, multiID))
	if multiAfter.NodesTotal != 2 || len(multiAfter.Nodes) != 2 {
		t.Fatalf("remaining template lost combined node after detach: %+v", multiAfter.Nodes)
	}
}

func TestApplyNodeConfigPreservesInboundProvenanceAndInboundTemplates(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))

	// 1. Combined config with ClientJSON preserves inbound provenance and ClientJSON on in-place edit.
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		TemplateIDs: []string{"vless-xhttp-tls", "hysteria2"},
		Client:      &ProfileClient{Custom: true, Mode: "json", Config: `{"outbounds":[{"tag":"proxy"}]}`},
	}))
	cur := must(f.s.GetNodeXrayConfig(f.ctx, n.ID, true))
	editedJSON := strings.Replace(cur.ConfigJSON, `"/api/stream"`, `"/api/stream-edited"`, 1)
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: editedJSON,
		Ports:      cur.Ports,
	}))
	afterEdit := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	if afterEdit.ClientJSON == "" {
		t.Fatal("in-place edit dropped previous ClientJSON on combined node")
	}
	for _, ni := range must(f.s.NodeInbounds(f.ctx, n.ID)) {
		if ni.TemplateID == "" {
			t.Fatalf("in-place edit wiped TemplateID on retained inbound %s", ni.Tag)
		}
	}
	for _, tplID := range []string{"vless-xhttp-tls", "hysteria2"} {
		info := must(f.s.GetXrayTemplate(f.ctx, tplID))
		if info.NodesTotal != 1 || len(info.Nodes) != 1 || !info.Nodes[0].Combined {
			t.Fatalf("template %s lost combined node after in-place edit: %+v", tplID, info.Nodes)
		}
	}

	// Explicit DetachTemplate=true clears TemplateID from node_inbounds.
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON:     editedJSON,
		Ports:          cur.Ports,
		DetachTemplate: true,
	}))
	for _, ni := range must(f.s.NodeInbounds(f.ctx, n.ID)) {
		if ni.TemplateID != "" {
			t.Fatalf("DetachTemplate=true did not clear TemplateID on %s: %q", ni.Tag, ni.TemplateID)
		}
	}

	// 2. Single-template node gains a second inbound picked from another template via InboundTemplates.
	f2 := newFixture(t)
	n2, _ := must2(f2.s.CreateNode(f2.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))
	must(f2.s.ApplyNodeConfig(f2.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))
	det2 := must(f2.s.GetNodeXrayConfig(f2.ctx, n2.ID, true))
	hyPreset, _ := xrayconf.GetBuiltinPreset("hysteria2")
	doc2 := must(xrayconf.ParseConfigJSON(det2.ConfigJSON))
	hyDoc := must(xrayconf.ParseConfigJSON(hyPreset.ConfigJSON))
	doc2["inbounds"] = append(anyList(doc2["inbounds"]), anyList(hyDoc["inbounds"])...)
	merged2 := must(xrayconf.MarshalIndent(doc2))
	ports2 := append(append([]xrayconf.PortRule(nil), det2.Ports...), hyPreset.Ports...)

	// Unknown template ID must fail with ErrNotFound.
	if _, err := f2.s.ApplyNodeConfig(f2.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{
		ConfigJSON: string(merged2),
		Ports:      ports2,
		InboundTemplates: map[string]InboundTemplateRef{
			"hysteria2": {TemplateID: "does-not-exist"},
		},
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown template in InboundTemplates, got %v", err)
	}

	res2 := must(f2.s.ApplyNodeConfig(f2.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{
		ConfigJSON: string(merged2),
		Ports:      ports2,
		InboundTemplates: map[string]InboundTemplateRef{
			"hysteria2": {TemplateID: "hysteria2", TemplateTag: "hysteria2"},
		},
	}))
	if res2.TemplateID != "" {
		t.Fatalf("expected single-template link to detach when adding inbound from another template, got %q", res2.TemplateID)
	}
	nis2 := must(f2.s.NodeInbounds(f2.ctx, n2.ID))
	if len(nis2) != 2 || nis2[0].TemplateID != "vless-xhttp-tls" || nis2[1].TemplateID != "hysteria2" || nis2[1].TemplateTag != "hysteria2" {
		t.Fatalf("unexpected inbound provenance on n2: %+v", nis2)
	}
	for _, tplID := range []string{"vless-xhttp-tls", "hysteria2"} {
		info := must(f2.s.GetXrayTemplate(f2.ctx, tplID))
		if info.NodesTotal != 1 || info.Nodes[0].NodeID != n2.ID || !info.Nodes[0].Combined {
			t.Fatalf("template %s missing n2 after InboundTemplates apply: %+v", tplID, info.Nodes)
		}
	}
}

func TestResolveApplySourceValidationAndDetachedBackfill(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))

	// Clear existing inbound TemplateID to simulate legacy/partial provenance on a single-template node.
	nis := must(f.s.NodeInbounds(f.ctx, n.ID))
	if len(nis) != 1 {
		t.Fatalf("expected 1 inbound, got %d", len(nis))
	}
	origTag := nis[0].Tag
	nis[0].TemplateID = ""
	nis[0].TemplateTag = ""
	must0(t, store.UpdateNodeInbound(f.ctx, f.s.st.DB, nis[0]))

	// Re-appending the node's own template must still be rejected even when ni.TemplateID was empty.
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		TemplateID: "vless-xhttp-tls",
		Append:     true,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when re-appending prev.TemplateID, got %v", err)
	}

	det := must(f.s.GetNodeXrayConfig(f.ctx, n.ID, true))
	hyPreset, _ := xrayconf.GetBuiltinPreset("hysteria2")
	doc := must(xrayconf.ParseConfigJSON(det.ConfigJSON))
	hyDoc := must(xrayconf.ParseConfigJSON(hyPreset.ConfigJSON))
	hyIn := anyList(hyDoc["inbounds"])[0].(map[string]any)
	hyIn["tag"] = "hysteria2-alt"
	doc["inbounds"] = append(anyList(doc["inbounds"]), hyIn)
	merged := must(xrayconf.MarshalIndent(doc))
	ports := append([]xrayconf.PortRule(nil), det.Ports...)
	for _, r := range hyPreset.Ports {
		if r.InboundTag == "hysteria2" {
			r.InboundTag = "hysteria2-alt"
		}
		ports = append(ports, r)
	}

	// Bogus TemplateTag must be rejected with ErrInvalid.
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: string(merged),
		Ports:      ports,
		InboundTemplates: map[string]InboundTemplateRef{
			"hysteria2-alt": {TemplateID: "hysteria2", TemplateTag: "nonexistent"},
		},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bogus templateTag, got %v", err)
	}

	// Ambiguous multi-inbound template with renamed tag and empty TemplateTag must be rejected.
	const multiID = "multi-vless"
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, multiID, XrayTemplateInput{
		Title: "Multi VLESS",
		ConfigJSON: `{
  "inbounds": [
    {"tag":"vless-a","port":8445,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}},
    {"tag":"vless-b","port":8446,"listen":"0.0.0.0","protocol":"vless","settings":{"clients":[],"decryption":"none"}}
  ]
}`,
	}, true))
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: string(merged),
		Ports:      ports,
		InboundTemplates: map[string]InboundTemplateRef{
			"hysteria2-alt": {TemplateID: multiID},
		},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when templateTag is omitted for renamed multi-inbound template, got %v", err)
	}

	// Renamed single-inbound template with empty TemplateTag resolves the template's single tag
	// and backfills the original TemplateID on the retained inbound when detaching.
	res := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: string(merged),
		Ports:      ports,
		InboundTemplates: map[string]InboundTemplateRef{
			"hysteria2-alt": {TemplateID: "hysteria2"},
		},
	}))
	if res.TemplateID != "" {
		t.Fatalf("expected detached TemplateID, got %q", res.TemplateID)
	}
	afterNIs := must(f.s.NodeInbounds(f.ctx, n.ID))
	if len(afterNIs) != 2 {
		t.Fatalf("expected 2 inbounds, got %d", len(afterNIs))
	}
	byTag := map[string]*store.NodeInbound{}
	for _, ni := range afterNIs {
		byTag[ni.Tag] = ni
	}
	if byTag[origTag] == nil || byTag[origTag].TemplateID != "vless-xhttp-tls" {
		t.Fatalf("expected retained inbound %s to keep vless-xhttp-tls provenance, got %+v", origTag, byTag[origTag])
	}
	if byTag["hysteria2-alt"] == nil || byTag["hysteria2-alt"].TemplateID != "hysteria2" || byTag["hysteria2-alt"].TemplateTag != "hysteria2" {
		t.Fatalf("expected renamed inbound to resolve TemplateTag=hysteria2, got %+v", byTag["hysteria2-alt"])
	}

	// Same backfill must preserve prev.TemplateID when detaching via Append=true.
	n2, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))
	nis2 := must(f.s.NodeInbounds(f.ctx, n2.ID))
	nis2[0].TemplateID = ""
	nis2[0].TemplateTag = ""
	must0(t, store.UpdateNodeInbound(f.ctx, f.s.st.DB, nis2[0]))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n2.ID, NodeConfigApplyInput{TemplateID: "hysteria2", Append: true}))
	afterAppendNIs := must(f.s.NodeInbounds(f.ctx, n2.ID))
	if len(afterAppendNIs) != 2 || afterAppendNIs[0].TemplateID != "vless-xhttp-tls" || afterAppendNIs[1].TemplateID != "hysteria2" {
		t.Fatalf("expected Append detach to backfill prev.TemplateID, got %+v", afterAppendNIs)
	}
	for _, tplID := range []string{"vless-xhttp-tls", "hysteria2"} {
		info := must(f.s.GetXrayTemplate(f.ctx, tplID))
		if info.NodesTotal != 2 || len(info.Nodes) != 2 {
			t.Fatalf("template %s missing combined nodes after backfill: %+v", tplID, info.Nodes)
		}
	}
}

func TestPreviewNodeConfigApplyBalancerWarningsAndAppend(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	de, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{TemplateID: "vless-reality-selfsteal"}))

	nlNI := must(f.s.NodeInbounds(f.ctx, nl.ID))[0]
	deNI := must(f.s.NodeInbounds(f.ctx, de.ID))[0]
	must0(t, f.s.SetHostOverride(f.ctx, ActorCLI, nlNI.ID, map[string]any{"remark": "NL Primary"}))

	casc := must(f.s.CreateCascade(f.ctx, ActorCLI, CascadeInput{
		Name: "NL-DE", EntryInboundID: nlNI.ID, ExitInboundID: deNI.ID, Enabled: true,
	}))
	balDirect := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "Bal Direct", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: nlNI.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))
	balCascade := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "Bal Cascade", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "cascade", RefID: casc.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))
	balBoth := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "Bal Both", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: nlNI.ID, Weight: 1},
			{Kind: "cascade", RefID: casc.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))

	// Append must not report RemovedInbounds and must preserve the balancer member's ID and Host overrides.
	appendPreview := must(f.s.PreviewNodeConfigApply(f.ctx, nl.ID, NodeConfigApplyInput{TemplateID: "hysteria2", Append: true}, false))
	if len(appendPreview.RemovedInbounds) != 0 {
		t.Fatalf("append preview reported removed inbounds: %+v", appendPreview.RemovedInbounds)
	}
	if !slices.Contains(appendPreview.KeptTags, nlNI.Tag) || !slices.Contains(appendPreview.AddedTags, "hysteria2") {
		t.Fatalf("unexpected append tags: kept=%v added=%v", appendPreview.KeptTags, appendPreview.AddedTags)
	}
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{TemplateID: "hysteria2", Append: true}))
	nlAfter := must(f.s.NodeInbounds(f.ctx, nl.ID))
	var keptNI *store.NodeInbound
	for _, ni := range nlAfter {
		if ni.Tag == nlNI.Tag {
			keptNI = ni
			break
		}
	}
	if keptNI == nil || keptNI.ID != nlNI.ID || str(keptNI.Host["remark"]) != "NL Primary" {
		t.Fatalf("append did not preserve member inbound ID/Host: before=%+v after=%+v", nlNI, keptNI)
	}
	storedDirect := must(store.GetBalancer(f.ctx, f.s.st.DB, balDirect.ID))
	if len(storedDirect.Members) != 2 || storedDirect.Members[0].NodeInboundID == nil || *storedDirect.Members[0].NodeInboundID != nlNI.ID {
		t.Fatalf("balancer member reference changed after append: %+v", storedDirect.Members)
	}

	// Replacing config on NL drops nlNI: preview must list balancers affected both directly and via cascade (no duplicates).
	replaceNL := must(f.s.PreviewNodeConfigApply(f.ctx, nl.ID, NodeConfigApplyInput{TemplateID: "hysteria2"}, false))
	if len(replaceNL.RemovedInbounds) != 1 || replaceNL.RemovedInbounds[0].ID != nlNI.ID || replaceNL.RemovedInbounds[0].Tag != nlNI.Tag {
		t.Fatalf("unexpected RemovedInbounds on NL replace: %+v", replaceNL.RemovedInbounds)
	}
	wNL := replaceNL.RemovedInbounds[0]
	if !slices.Equal(wNL.Cascades, []string{casc.Name}) {
		t.Fatalf("unexpected Cascades warning on NL: %v", wNL.Cascades)
	}
	wantBalancers := []string{balDirect.Name, balCascade.Name, balBoth.Name}
	if len(wNL.Balancers) != len(wantBalancers) {
		t.Fatalf("expected %d unique balancer warnings on NL, got %v", len(wantBalancers), wNL.Balancers)
	}
	for _, name := range wantBalancers {
		if !slices.Contains(wNL.Balancers, name) {
			t.Fatalf("NL RemovedInbounds.Balancers missing %q: %v", name, wNL.Balancers)
		}
	}

	// Replacing config on DE drops deNI (cascade exit + direct member): must also warn without duplicates.
	replaceDE := must(f.s.PreviewNodeConfigApply(f.ctx, de.ID, NodeConfigApplyInput{TemplateID: "hysteria2"}, false))
	if len(replaceDE.RemovedInbounds) != 1 || replaceDE.RemovedInbounds[0].ID != deNI.ID {
		t.Fatalf("unexpected RemovedInbounds on DE replace: %+v", replaceDE.RemovedInbounds)
	}
	wDE := replaceDE.RemovedInbounds[0]
	if !slices.Equal(wDE.Cascades, []string{casc.Name}) || len(wDE.Balancers) != len(wantBalancers) {
		t.Fatalf("unexpected DE warnings: cascades=%v balancers=%v", wDE.Cascades, wDE.Balancers)
	}
}

func TestUpdateNodeInboundRenamePreservesBalancerAndSubOrder(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	de, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{TemplateID: "hysteria2"}))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))

	nlNI := must(f.s.NodeInbounds(f.ctx, nl.ID))[0]
	deNI := must(f.s.NodeInbounds(f.ctx, de.ID))[0]
	oldTag := nlNI.Tag
	const newTag = "xhttp-renamed"

	bal := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "EU Auto", Remark: "EU Auto", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: nlNI.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))

	wantOrder := []string{SubKeyBalancer(bal.ID), SubKeyNodeInbound(nlNI.ID), SubKeyNodeInbound(deNI.ID)}
	must0(t, f.s.SetSubServers(f.ctx, ActorCLI, []SubServerEdit{
		{Key: wantOrder[0], Remark: "EU Auto"},
		{Key: wantOrder[1]},
		{Key: wantOrder[2]},
	}))

	renamed := must(f.s.UpdateNodeInbound(f.ctx, ActorCLI, nlNI.ID, NodeInboundInput{Tag: newTag}))
	if renamed.ID != nlNI.ID || renamed.Tag != newTag {
		t.Fatalf("unexpected renamed inbound: %+v", renamed)
	}

	// Balancer membership and health stay intact.
	storedBal := must(store.GetBalancer(f.ctx, f.s.st.DB, bal.ID))
	if len(storedBal.Members) != 2 || storedBal.Members[0].NodeInboundID == nil || *storedBal.Members[0].NodeInboundID != nlNI.ID {
		t.Fatalf("balancer member lost after tag rename: %+v", storedBal.Members)
	}
	if prob := f.s.BalancerProblem(f.ctx, bal.ID); prob != "" {
		t.Fatalf("balancer became unhealthy after tag rename: %q", prob)
	}

	// sub.server_order and SubServers keep the exact order and reflect the renamed tag.
	gotOrder := must(f.s.SubServerOrder(f.ctx))
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("sub.server_order changed: got %v want %v", gotOrder, wantOrder)
	}
	items := must(f.s.SubServers(f.ctx))
	gotKeys := make([]string, 0, len(items))
	var nlLabel string
	for _, it := range items {
		gotKeys = append(gotKeys, it.Key)
		if it.Key == SubKeyNodeInbound(nlNI.ID) {
			nlLabel = it.Label
		}
	}
	if !slices.Equal(gotKeys, wantOrder) {
		t.Fatalf("SubServers order changed: got %v want %v", gotKeys, wantOrder)
	}
	if !strings.Contains(nlLabel, newTag) || strings.Contains(nlLabel, oldTag) {
		t.Fatalf("SubServers label did not update tag: %q", nlLabel)
	}

	// DesiredStates uses the new tag for both Inbounds and Users.
	states := must(f.s.DesiredStates(f.ctx))
	ds := states[nl.ID]
	if ds == nil || len(ds.Problems) != 0 {
		t.Fatalf("unexpected NL desired state: %+v", ds)
	}
	if len(ds.Inbounds) != 1 || ds.Inbounds[0].Tag != newTag {
		t.Fatalf("DesiredStates inbounds not updated: %+v", ds.Inbounds)
	}
	if _, hasOld := ds.Users[oldTag]; hasOld {
		t.Fatalf("DesiredStates still has users under old tag %q", oldTag)
	}
	if len(ds.Users[newTag]) != 1 || ds.Users[newTag][0].Email != InboundEmail(u.ID, nlNI.ID) {
		t.Fatalf("DesiredStates missing user under renamed tag %q: %+v", newTag, ds.Users[newTag])
	}

	// UserHosts and CurrentHosts reflect the renamed tag (including inside the balancer) and preserve order.
	userHosts := must(f.s.UserHosts(f.ctx, u.ID))
	var sawRenamedUserHost bool
	for _, h := range userHosts {
		if h.Tag == oldTag {
			t.Fatalf("UserHosts still contains old tag %q", oldTag)
		}
		if h.SubKey == SubKeyNodeInbound(nlNI.ID) && h.Tag == newTag {
			sawRenamedUserHost = true
		}
	}
	if !sawRenamedUserHost {
		t.Fatalf("UserHosts missing renamed tag %q: %+v", newTag, userHosts)
	}

	curHosts := must(f.s.CurrentHosts(f.ctx, u))
	curKeys := make([]string, 0, len(curHosts))
	var balHost *Host
	for i := range curHosts {
		curKeys = append(curKeys, curHosts[i].SubKey)
		if curHosts[i].Tag == oldTag {
			t.Fatalf("CurrentHosts still contains old tag %q", oldTag)
		}
		if curHosts[i].Balancer != nil {
			balHost = &curHosts[i]
		}
	}
	if !slices.Equal(curKeys, wantOrder) {
		t.Fatalf("CurrentHosts order mismatch: got %v want %v", curKeys, wantOrder)
	}
	if balHost == nil || len(balHost.Balancer.Members) != 2 || balHost.Balancer.Members[0].Host.Tag != newTag {
		t.Fatalf("balancer member host tag not updated in CurrentHosts: %+v", balHost)
	}
}

func TestDesiredStatesFallbackKeepsBalancerUserOnWorkingInbound(t *testing.T) {
	f := newFixture(t)
	// Remove default group AccessAll so the user only gets access via the balancer grant.
	mainGrp := must(f.s.GroupByName(f.ctx, "Основная"))
	for _, r := range must(f.s.AccessRules(f.ctx, mainGrp.ID)) {
		must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, mainGrp.ID, r.Kind, r.RefID))
	}
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "bob"}))

	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	de, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{
		ConfigJSON: `{"inbounds":[
			{"tag":"conflict","listen":"0.0.0.0","port":12085,"protocol":"vless","settings":{"clients":[],"decryption":"none"}},
			{"tag":"working","listen":"0.0.0.0","port":443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}}
		]}`,
	}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{
		ConfigJSON: `{"inbounds":[
			{"tag":"de-vless","listen":"0.0.0.0","port":443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}}
		]}`,
	}))

	var workingNI *store.NodeInbound
	for _, ni := range must(f.s.NodeInbounds(f.ctx, nl.ID)) {
		if ni.Tag == "working" {
			workingNI = ni
		}
	}
	deNI := must(f.s.NodeInbounds(f.ctx, de.ID))[0]
	if workingNI == nil {
		t.Fatal("working inbound not found on NL")
	}

	bal := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "Fallback Bal", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: workingNI.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))
	must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: u.ID, Kind: store.GrantBalancer, RefID: bal.ID}))

	// Trigger per-inbound fallback on NL by colliding the Xray API port with the "conflict" inbound.
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingXrayAPIPort, "12085"))

	states := must(f.s.DesiredStates(f.ctx))
	ds := states[nl.ID]
	if ds == nil {
		t.Fatal("missing NL desired state")
	}
	if !slices.ContainsFunc(ds.Problems, func(p string) bool { return strings.HasPrefix(p, "conflict: ") && strings.Contains(p, "12085") }) {
		t.Fatalf("expected conflict inbound problem, got %v", ds.Problems)
	}
	if len(ds.Inbounds) != 1 || ds.Inbounds[0].Tag != "working" {
		t.Fatalf("expected only working inbound to survive fallback, got %+v", ds.Inbounds)
	}
	if _, hasBroken := ds.Users["conflict"]; hasBroken {
		t.Fatalf("conflicting inbound should not remain in ds.Users: %+v", ds.Users)
	}
	wantEmail := InboundEmail(u.ID, workingNI.ID)
	clients := ds.Users["working"]
	if len(clients) != 1 || clients[0].Email != wantEmail || clients[0].ID != u.UUID {
		t.Fatalf("balancer user not preserved on working inbound: got %+v want %s=%s", clients, wantEmail, u.UUID)
	}
}

func TestCreateBalancerRejectsInternalInbounds(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	noDom, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NoDomain", Code: "ND", Country: "de", Manual: true}))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{
		ConfigJSON: `{"inbounds":[
			{"tag":"pub","listen":"0.0.0.0","port":443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}},
			{"tag":"loopback-int","listen":"127.0.0.1","port":18443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}},
			{"tag":"unix-int","listen":"@vynel-internal","port":0,"protocol":"vless","settings":{"clients":[],"decryption":"none"}}
		]}`,
	}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, noDom.ID, NodeConfigApplyInput{
		ConfigJSON: `{"inbounds":[
			{"tag":"nodom-pub","listen":"0.0.0.0","port":443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}}
		]}`,
	}))

	byTag := map[string]*store.NodeInbound{}
	for _, ni := range must(f.s.NodeInbounds(f.ctx, nl.ID)) {
		byTag[ni.Tag] = ni
	}
	noDomNI := must(f.s.NodeInbounds(f.ctx, noDom.ID))[0]

	for _, tag := range []string{"loopback-int", "unix-int"} {
		ni := byTag[tag]
		if ni == nil {
			t.Fatalf("missing inbound %s", tag)
		}
		_, err := f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
			Name: "Bad " + tag, Strategy: BalancerLeastPing, Enabled: true,
			Members: []BalancerMemberInput{
				{Kind: "node_inbound", RefID: byTag["pub"].ID, Weight: 1},
				{Kind: "node_inbound", RefID: ni.ID, Weight: 1},
			},
		})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid for internal inbound %s, got %v", tag, err)
		}
	}

	// A public inbound on a node without a domain/IP must still be accepted by CreateBalancer.
	if _, err := f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "Public NoDomain", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: byTag["pub"].ID, Weight: 1},
			{Kind: "node_inbound", RefID: noDomNI.ID, Weight: 1},
		},
	}); err != nil {
		t.Fatalf("CreateBalancer should allow public inbound on node without domain/IP, got %v", err)
	}
}

func TestMultiProtocolTemplatesVisibility(t *testing.T) {
	const xhttp = "vless-xhttp-tls"
	const hysteria = "hysteria2"
	xhttpPreset, ok := xrayconf.GetBuiltinPreset(xhttp)
	if !ok {
		t.Fatal("vless-xhttp-tls preset not found")
	}
	hyPreset, ok := xrayconf.GetBuiltinPreset(hysteria)
	if !ok {
		t.Fatal("hysteria2 preset not found")
	}
	wantIDs := []string{xhttp, hysteria}
	wantTitles := []string{xhttpPreset.Title, hyPreset.Title}

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *fixture, nodeID int64)
	}{
		{
			name: "templateIds",
			run: func(t *testing.T, f *fixture, nodeID int64) {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateIDs: []string{xhttp, hysteria}}))
			},
		},
		{
			name: "append",
			run: func(t *testing.T, f *fixture, nodeID int64) {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateID: xhttp}))
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateID: hysteria, Append: true}))
			},
		},
		{
			name: "legacy empty inbound templateId",
			run: func(t *testing.T, f *fixture, nodeID int64) {
				must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nodeID, NodeConfigApplyInput{TemplateIDs: []string{xhttp, hysteria}}))
				for _, ni := range must(f.s.NodeInbounds(f.ctx, nodeID)) {
					ni.TemplateID = ""
					ni.TemplateTag = ""
					must0(t, store.UpdateNodeInbound(f.ctx, f.s.st.DB, ni))
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
			tc.run(t, f, n.ID)

			// XrayTemplates must show the node in both templates.
			all := must(f.s.XrayTemplates(f.ctx))
			for _, tplID := range wantIDs {
				var info *XrayTemplateInfo
				for _, item := range all {
					if item.ID == tplID {
						info = item
						break
					}
				}
				if info == nil || info.NodesTotal != 1 || len(info.Nodes) != 1 || info.Nodes[0].NodeID != n.ID || !info.Nodes[0].Combined {
					t.Fatalf("XrayTemplates(%s) mismatch: %+v", tplID, info)
				}
			}

			// NodeConfigSummaries and GetNodeXrayConfig must return both TemplateIDs and TemplateTitles.
			summaries := must(f.s.NodeConfigSummaries(f.ctx))
			cs := summaries[n.ID]
			if !cs.HasConfig || cs.TemplateID != "" || !slices.Equal(cs.TemplateIDs, wantIDs) || !slices.Equal(cs.TemplateTitles, wantTitles) {
				t.Fatalf("NodeConfigSummaries mismatch: %+v", cs)
			}

			detail := must(f.s.GetNodeXrayConfig(f.ctx, n.ID, false))
			if detail.TemplateID != "" || !slices.Equal(detail.TemplateIDs, wantIDs) || !slices.Equal(detail.TemplateTitles, wantTitles) {
				t.Fatalf("GetNodeXrayConfig mismatch: ids=%v titles=%v", detail.TemplateIDs, detail.TemplateTitles)
			}

			// A wrong-protocol inbound sharing a built-in tag must not be matched by the fallback.
			wrongProto, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))
			must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, wrongProto.ID, NodeConfigApplyInput{
				ConfigJSON: `{"inbounds":[{"tag":"hysteria2","listen":"0.0.0.0","port":8443,"protocol":"vless","settings":{"clients":[],"decryption":"none"}}]}`,
			}))
			wrongSum := must(f.s.NodeConfigSummaries(f.ctx))[wrongProto.ID]
			if len(wrongSum.TemplateIDs) != 0 || len(wrongSum.TemplateTitles) != 0 {
				t.Fatalf("wrong-protocol inbound should not match hysteria2 template: %+v", wrongSum)
			}
			hyInfo := must(f.s.GetXrayTemplate(f.ctx, hysteria))
			if hyInfo.NodesTotal != 1 || hyInfo.Nodes[0].NodeID != n.ID {
				t.Fatalf("wrong-protocol node leaked into hysteria2 template: %+v", hyInfo.Nodes)
			}
		})
	}
}

func TestAccessEverythingGrantsAllIncludingExternals(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Code: "NL", Country: "nl", Domain: "nl.example.com", Manual: true}))
	de, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Code: "DE", Country: "de", Domain: "de.example.com", Manual: true}))

	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{TemplateID: "hysteria2"}))

	nlNI := must(f.s.NodeInbounds(f.ctx, nl.ID))[0]
	deNI := must(f.s.NodeInbounds(f.ctx, de.ID))[0]

	casc := must(f.s.CreateCascade(f.ctx, ActorCLI, CascadeInput{
		Name: "NL-DE", EntryInboundID: nlNI.ID, ExitInboundID: deNI.ID, Enabled: true,
	}))
	bal := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{
		Name: "EU Bal", Remark: "EU Bal", Strategy: BalancerLeastPing, Enabled: true,
		Members: []BalancerMemberInput{
			{Kind: "node_inbound", RefID: nlNI.ID, Weight: 1},
			{Kind: "node_inbound", RefID: deNI.ID, Weight: 1},
		},
	}))
	ext := must(f.s.CreateExternalSub(f.ctx, ActorCLI, ExternalSubInput{
		Name:    "External",
		URL:     "vless://11111111-1111-4111-8111-111111111111@ext.example.com:443?type=tcp&security=none#ExtServer",
		Enabled: true,
	}))

	grpAll := must(f.s.CreateGroup(f.ctx, ActorCLI, "AllStandard", ""))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, grpAll.ID, store.AccessAll, 0))

	grpEverything := must(f.s.CreateGroup(f.ctx, ActorCLI, "AllEverything", ""))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, grpEverything.ID, store.AccessEverything, 0))

	uAll := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "u_all", GroupIDs: []int64{grpAll.ID}}))
	uEverything := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "u_everything", GroupIDs: []int64{grpEverything.ID}}))

	hasGrant := func(grants []UserGrant, kind string, refID int64) bool {
		for _, g := range grants {
			if g.Kind == kind && g.RefID == refID && g.Active {
				return true
			}
		}
		return false
	}
	grantsAll := must(f.s.UserGrants(f.ctx, uAll.ID))
	if !hasGrant(grantsAll, store.GrantCascade, casc.ID) || !hasGrant(grantsAll, store.GrantBalancer, bal.ID) || hasGrant(grantsAll, store.GrantExternal, ext.ID) {
		t.Fatalf("AccessAll user grants mismatch: %+v", grantsAll)
	}
	grantsEverything := must(f.s.UserGrants(f.ctx, uEverything.ID))
	if !hasGrant(grantsEverything, store.GrantCascade, casc.ID) || !hasGrant(grantsEverything, store.GrantBalancer, bal.ID) || !hasGrant(grantsEverything, store.GrantExternal, ext.ID) {
		t.Fatalf("AccessEverything user grants mismatch: %+v", grantsEverything)
	}

	hasHostKey := func(hosts []Host, subKey string) bool {
		for _, h := range hosts {
			if h.SubKey == subKey {
				return true
			}
		}
		return false
	}
	hostsAll := must(f.s.CurrentHosts(f.ctx, uAll))
	if !hasHostKey(hostsAll, SubKeyNodeInbound(nlNI.ID)) ||
		!hasHostKey(hostsAll, SubKeyNodeInbound(deNI.ID)) ||
		!hasHostKey(hostsAll, SubKeyCascade(casc.ID)) ||
		!hasHostKey(hostsAll, SubKeyBalancer(bal.ID)) ||
		hasHostKey(hostsAll, SubKeyExternal(ext.ID)) {
		t.Fatalf("AccessAll CurrentHosts mismatch: %+v", hostsAll)
	}
	hostsEverything := must(f.s.CurrentHosts(f.ctx, uEverything))
	if !hasHostKey(hostsEverything, SubKeyNodeInbound(nlNI.ID)) ||
		!hasHostKey(hostsEverything, SubKeyNodeInbound(deNI.ID)) ||
		!hasHostKey(hostsEverything, SubKeyCascade(casc.ID)) ||
		!hasHostKey(hostsEverything, SubKeyBalancer(bal.ID)) ||
		!hasHostKey(hostsEverything, SubKeyExternal(ext.ID)) {
		t.Fatalf("AccessEverything CurrentHosts mismatch: %+v", hostsEverything)
	}

	// NodeAccess must mark both AccessAll and AccessEverything groups with ViaAll=true.
	accessView := must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	var sawAll, sawEverything bool
	for _, g := range accessView.Groups {
		if g.ID == grpAll.ID && g.ViaAll && g.HasAccess {
			sawAll = true
		}
		if g.ID == grpEverything.ID && g.ViaAll && g.HasAccess {
			sawEverything = true
		}
	}
	if !sawAll || !sawEverything {
		t.Fatalf("expected ViaAll=true for both groups in NodeAccess, got %+v", accessView.Groups)
	}

	// ensureDefaultGroupCoversNodeTx must treat AccessEverything as already covering new nodes.
	mainGrp := must(f.s.GroupByName(f.ctx, "Основная"))
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, mainGrp.ID, store.AccessAll, 0))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, mainGrp.ID, store.AccessEverything, 0))
	fi, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "FI", Code: "FI", Country: "fi", Domain: "fi.example.com", Manual: true}))
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, fi.ID, NodeConfigApplyInput{TemplateID: "hysteria2", GrantDefaultGroup: true}))
	mainRules := must(f.s.AccessRules(f.ctx, mainGrp.ID))
	if len(mainRules) != 1 || mainRules[0].Kind != store.AccessEverything {
		t.Fatalf("expected Основная to keep single AccessEverything rule, got %+v", mainRules)
	}
}

func TestSubBasicsGetDefaultTitle(t *testing.T) {
	f := newFixture(t)
	if got := f.s.SubBasicsGet(f.ctx).Title; got != "VPN" {
		t.Fatalf("fresh DB SubBasicsGet().Title = %q, want %q", got, "VPN")
	}
	for _, blank := range []string{"", "   "} {
		must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubTitle, blank))
		if got := f.s.SubBasicsGet(f.ctx).Title; got != "VPN" {
			t.Fatalf("blank setting %q: SubBasicsGet().Title = %q, want %q", blank, got, "VPN")
		}
	}
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubTitle, "Custom VPN"))
	if got := f.s.SubBasicsGet(f.ctx).Title; got != "Custom VPN" {
		t.Fatalf("explicit setting: SubBasicsGet().Title = %q, want %q", got, "Custom VPN")
	}
}
