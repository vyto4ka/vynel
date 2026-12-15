package service

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func TestMigrateLegacyPreservesUnrenderableSibling(t *testing.T) {
	for _, existingConfig := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy node", true: "existing config"}[existingConfig], func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
			reality := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
			hysteria := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Hysteria2", TemplateID: "hysteria2"}))
			good := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: reality.ID}))
			if existingConfig {
				if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			bad := &store.NodeInbound{
				NodeID: n.ID, ProfileID: hysteria.ID, Tag: "HY2_NL", Enabled: true,
				Override: map[string]any{"port": "invalid"},
			}
			if err := store.CreateNodeInbound(f.ctx, f.s.st.DB, bad); err != nil {
				t.Fatal(err)
			}
			_, renderErr := f.s.renderLegacyNodeInbound(f.ctx, f.s.st.DB, n, bad, hysteria)
			if renderErr == nil {
				t.Fatal("expected invalid legacy inbound to fail rendering")
			}

			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetNodeInbound(f.ctx, f.s.st.DB, bad.ID); err != nil {
				t.Fatalf("failed inbound %s was lost: %v", bad.Tag, err)
			}
			if !strings.Contains(logs.String(), bad.Tag) {
				t.Fatalf("migration did not report inbound %s: %s", bad.Tag, &logs)
			}
			if existingConfig {
				return
			}
			if _, err := store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("expected to defer migration of the whole node, got %v", err)
			}
			bad.Override = nil
			if err := store.UpdateNodeInbound(f.ctx, f.s.st.DB, bad); err != nil {
				t.Fatal(err)
			}
			if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
				t.Fatal(err)
			}
			doc := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			tags := validNodeConfigTags(must(xrayconf.ParseConfigJSON(doc.ConfigJSON)))
			if !tags[good.Tag] || !tags[bad.Tag] {
				t.Fatalf("migration after repair lost inbounds: %v", tags)
			}
		})
	}
}

func TestMigrateLegacyPreservesEachInboundClient(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	configs := map[string]string{
		"vless-reality-selfsteal": `{"dns":{"servers":["192.0.2.53"]}}`,
		"hysteria2":               `{"dns":{"servers":["198.51.100.53"]}}`,
	}
	byInbound := map[*store.NodeInbound]string{}
	for template, config := range configs {
		p := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: template, TemplateID: template}))
		must(f.s.UpdateProfile(f.ctx, ActorCLI, p.ID, ProfileInput{Client: &ProfileClient{Custom: true, Mode: "json", Config: config}}))
		ni := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: p.ID}))
		byInbound[ni] = config
	}
	must0(t, f.s.MigrateLegacyToNodeConfigs(f.ctx))
	for ni, want := range byInbound {
		host := must(f.s.HostFor(f.ctx, must(store.GetNodeInbound(f.ctx, f.s.st.DB, ni.ID))))
		if host.Client == nil || host.Client.Config != want {
			t.Fatalf("inbound %s: client=%+v, want %s", ni.Tag, host.Client, want)
		}
	}
}

func TestMigrateLegacyNodesByteIdentical(t *testing.T) {
	f := newFixture(t)

	// Set up multiple nodes with different legacy profiles, custom overrides, nginx, Caddy, and users.
	nl, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f.nginxNode(t, nl)

	de, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Германия", Country: "de", Domain: "de.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f.nginxNode(t, de)

	fi, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Финляндия", Country: "fi", Domain: "fi.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f.oldAgent(t, fi.ID) // fi stays on Caddy (legacy agent without CapNginx) to test Caddy byte-identity too

	pReality := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
	pHy2 := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Hysteria2", TemplateID: "hysteria2"}))
	pXHTTPTLS := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "XHTTP TLS", TemplateID: "vless-xhttp-tls"}))

	niNL1 := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: nl.ID, ProfileID: pReality.ID}))
	niNL2 := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: nl.ID, ProfileID: pHy2.ID}))
	niDE := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: de.ID, ProfileID: pXHTTPTLS.ID}))
	niFI := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: fi.ID, ProfileID: pReality.ID}))

	// Create an active user + cascade so DesiredState includes real user maps and cascade outbounds/rules.
	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	casc := must(f.s.CreateCascade(f.ctx, ActorCLI, CascadeInput{
		Name:           "NL -> DE",
		EntryInboundID: niNL1.ID,
		ExitInboundID:  niDE.ID,
		Enabled:        true,
	}))
	_ = casc

	beforeStates := must(f.s.DesiredStates(f.ctx))
	beforeHosts := must(f.s.UserHosts(f.ctx, alice.ID))

	// Run one-time migration into node_configs.
	if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
		t.Fatalf("MigrateLegacyToNodeConfigs: %v", err)
	}

	// Verify node_configs exist for all 3 nodes and node_inbounds IDs are untouched.
	for _, n := range []*store.Node{nl, de, fi} {
		if _, err := store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID); err != nil {
			t.Fatalf("node %s missing node_configs after migration: %v", n.Code, err)
		}
	}
	afterNL := must(f.s.NodeInbounds(f.ctx, nl.ID))
	if len(afterNL) != 2 || afterNL[0].ID != niNL1.ID || afterNL[1].ID != niNL2.ID {
		t.Fatalf("node_inbounds IDs changed on NL: got %+v", afterNL)
	}
	afterFI := must(f.s.NodeInbounds(f.ctx, fi.ID))
	if len(afterFI) != 1 || afterFI[0].ID != niFI.ID {
		t.Fatalf("node_inbounds ID changed on FI: got %+v", afterFI)
	}

	afterStates := must(f.s.DesiredStates(f.ctx))
	for _, n := range []*store.Node{nl, de, fi} {
		b := beforeStates[n.ID]
		a := afterStates[n.ID]
		if len(a.Problems) > 0 {
			t.Fatalf("node %s problems after migration: %v", n.Code, a.Problems)
		}
		if !bytes.Equal(b.Config, a.Config) {
			t.Fatalf("node %s Config differs!\nbefore:\n%s\nafter:\n%s", n.Code, b.Config, a.Config)
		}
		if b.Nginx != a.Nginx {
			t.Fatalf("node %s Nginx differs!\nbefore:\n%s\nafter:\n%s", n.Code, b.Nginx, a.Nginx)
		}
		if n.ID == fi.ID && len(a.Caddy) == 0 {
			t.Fatalf("node %s lost its Caddy config", n.Code)
		}
		if !bytes.Equal(b.Caddy, a.Caddy) {
			t.Fatalf("node %s Caddy differs!\nbefore:\n%s\nafter:\n%s", n.Code, b.Caddy, a.Caddy)
		}
		if b.Hash != a.Hash {
			t.Fatalf("node %s DesiredState Hash changed: %s -> %s", n.Code, b.Hash, a.Hash)
		}
	}

	afterHosts := must(f.s.UserHosts(f.ctx, alice.ID))
	if len(beforeHosts) != len(afterHosts) {
		t.Fatalf("UserHosts count changed: %d -> %d", len(beforeHosts), len(afterHosts))
	}
	for i := range beforeHosts {
		bh := HostLink(beforeHosts[i], alice.UUID)
		ah := HostLink(afterHosts[i], alice.UUID)
		if bh != ah {
			t.Fatalf("subscription link[%d] changed!\nbefore: %s\nafter:  %s", i, bh, ah)
		}
	}
}

func TestApplyTemplateFleetUpdateAndPasteConfig(t *testing.T) {
	f := newFixture(t)

	nl, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	de, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Германия", Country: "de", Domain: "de.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f.nginxNode(t, nl)
	f.nginxNode(t, de)

	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))

	// 1. Create a custom 2-inbound combo template (Reality + Hysteria2) and apply it to both NL and DE.
	comboCfg := `{
		"log": { "loglevel": "warning" },
		"inbounds": [
			{
				"tag": "vless-reality",
				"port": 443,
				"listen": "0.0.0.0",
				"protocol": "vless",
				"settings": { "clients": [], "decryption": "none" },
				"sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls", "quic"] },
				"streamSettings": {
					"network": "raw",
					"security": "reality",
					"realitySettings": {
						"xver": 0,
						"target": "127.0.0.1:8443",
						"shortIds": ["$REALITY_SHORT_ID"],
						"privateKey": "$REALITY_PRIVATE_KEY",
						"serverNames": ["$NODE_DOMAIN"]
					}
				}
			},
			{
				"tag": "hysteria2",
				"port": 443,
				"listen": "0.0.0.0",
				"protocol": "hysteria",
				"settings": { "version": 2, "clients": [] },
				"sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls", "quic"] },
				"streamSettings": {
					"network": "hysteria",
					"security": "tls",
					"tlsSettings": {
						"alpn": ["h3"],
						"certificates": [{ "certificateFile": "vynel:cert:$NODE_DOMAIN", "keyFile": "vynel:key:$NODE_DOMAIN" }]
					},
					"hysteriaSettings": { "version": 2, "udpIdleTimeout": 60, "masquerade": { "type": "file", "dir": "vynel:decoy:cloud" } }
				}
			}
		]
	}`
	comboPorts := []xrayconf.PortRule{
		{Kind: xrayconf.RuleDirect, InboundTag: "vless-reality"},
		{Kind: xrayconf.RuleRealityFallback, InboundTag: "vless-reality"},
		{Kind: xrayconf.RuleDirect, InboundTag: "hysteria2"},
		{Kind: xrayconf.RuleCert, Domain: "$NODE_DOMAIN"},
	}
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "combo-reality-hy2", XrayTemplateInput{
		ID:         "combo-reality-hy2",
		Title:      "Combo Reality + Hysteria2",
		ConfigJSON: comboCfg,
		Ports:      comboPorts,
	}, true))

	detNL := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, nl.ID, NodeConfigApplyInput{TemplateID: "combo-reality-hy2"}))
	detDE := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{TemplateID: "combo-reality-hy2"}))
	if len(detNL.Inbounds) != 2 || len(detDE.Inbounds) != 2 {
		t.Fatalf("expected 2 inbounds per node, got NL=%d DE=%d", len(detNL.Inbounds), len(detDE.Inbounds))
	}

	nisNLBefore := must(f.s.NodeInbounds(f.ctx, nl.ID))
	origPrivKey := nisNLBefore[0].Values[xrayconf.TokRealityPrivateKey].(string)
	origInboundID := nisNLBefore[0].ID

	// Subscription should contain 4 endpoints (2 on NL + 2 on DE).
	hosts := must(f.s.UserHosts(f.ctx, alice.ID))
	if len(hosts) != 4 {
		t.Fatalf("expected 4 hosts in subscription, got %d", len(hosts))
	}

	// 2. Manually edit DE's node config so DE becomes "modified", while NL stays "clean".
	customDE := strings.Replace(detDE.ConfigJSON, `"loglevel": "warning"`, `"loglevel": "info"`, 1)
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, de.ID, NodeConfigApplyInput{
		TemplateID: "combo-reality-hy2",
		ConfigJSON: customDE,
		Ports:      detDE.Ports,
	}))
	// Wait: ApplyNodeConfig from template sets AppliedHash to template's hash, so DE's curHash != AppliedHash -> Modified == true!
	deCheck := must(f.s.GetNodeXrayConfig(f.ctx, de.ID, false))
	if !deCheck.Modified {
		t.Fatalf("expected DE to be marked Modified after custom ConfigJSON")
	}

	// 3. Edit the template -> NL is clean outdated, DE is modified outdated.
	tpl := must(f.s.GetXrayTemplate(f.ctx, "combo-reality-hy2"))
	updatedTplCfg := strings.Replace(tpl.ConfigJSON, `"udpIdleTimeout": 60`, `"udpIdleTimeout": 120`, 1)
	must(f.s.SaveXrayTemplate(f.ctx, ActorCLI, "combo-reality-hy2", XrayTemplateInput{
		Title:      tpl.Title,
		Summary:    tpl.Summary,
		ConfigJSON: updatedTplCfg,
		Ports:      tpl.Ports,
	}, false))

	fleetPrev := must(f.s.PreviewTemplateFleetUpdate(f.ctx, "combo-reality-hy2"))
	if len(fleetPrev.Nodes) != 2 {
		t.Fatalf("expected 2 nodes in fleet preview, got %d", len(fleetPrev.Nodes))
	}

	// Run fleet update WITHOUT overwriting modified nodes -> NL updates, DE skipped!
	updRes := must(f.s.UpdateNodesFromTemplate(f.ctx, ActorCLI, "combo-reality-hy2", nil, nil))
	if strings.Join(updRes.Updated, ",") != "NL" || len(updRes.Skipped) != 1 {
		t.Fatalf("fleet update result = %+v", updRes)
	}

	// Verify NL kept its exact node_inbounds.id and Reality private key!
	nisNLAfter := must(f.s.NodeInbounds(f.ctx, nl.ID))
	if nisNLAfter[0].ID != origInboundID || nisNLAfter[0].Values[xrayconf.TokRealityPrivateKey] != origPrivKey {
		t.Fatalf("NL lost inbound ID or Reality private key across template update!")
	}
	nlAfterCfg := must(f.s.GetNodeXrayConfig(f.ctx, nl.ID, false))
	if !strings.Contains(nlAfterCfg.ConfigJSON, `"udpIdleTimeout": 120`) {
		t.Fatalf("NL did not receive updated udpIdleTimeout")
	}

	// 4. Paste raw config.json onto a 3rd node with SaveAsTemplate + ImportClients!
	fr, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Франция", Country: "fr"})
	if err != nil {
		t.Fatal(err)
	}
	frDom := "fr.example.com"
	pastedRaw := `{
		"inbounds": [
			{
				"tag": "custom-hy2",
				"port": 8443,
				"protocol": "hysteria",
				"settings": {
					"version": 2,
					"clients": [
						{ "auth": "99999999-8888-4777-8666-555555555555", "email": "imported_bob" }
					]
				},
				"streamSettings": {
					"network": "hysteria",
					"security": "tls",
					"tlsSettings": {
						"alpn": ["h3"],
						"certificates": [
							{
								"certificateFile": "/etc/letsencrypt/live/fr.example.com/fullchain.pem",
								"keyFile": "/etc/letsencrypt/live/fr.example.com/privkey.pem"
							}
						]
					}
				}
			}
		],
		"outbounds": [{ "tag": "direct", "protocol": "freedom" }]
	}`
	frDet := must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, fr.ID, NodeConfigApplyInput{
		ConfigJSON:    pastedRaw,
		Domain:        &frDom,
		ImportClients: true,
		SaveAsTemplate: &SaveAsTemplateSpec{
			Title: "Мой Hysteria 8443",
		},
	}))
	if frDet.TemplateID == "" || frDet.NodeDomain != "fr.example.com" {
		t.Fatalf("expected SaveAsTemplate and inline Domain to apply, got %+v", frDet)
	}
	bob, err := store.GetUserByUsername(f.ctx, f.s.st.DB, "imported_bob")
	if err != nil || bob.UUID != "99999999-8888-4777-8666-555555555555" {
		t.Fatalf("expected imported_bob with preserved UUID, got %+v err=%v", bob, err)
	}
}

func TestFlowOverrideChangesDesiredHash(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	f.nginxNode(t, node)
	must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, node.ID, NodeConfigApplyInput{TemplateID: "vless-reality-selfsteal"}))
	before := must(f.s.DesiredState(f.ctx, node.ID))
	if len(before.Inbounds) != 1 || before.Inbounds[0].Flow != "xtls-rprx-vision" {
		t.Fatalf("expected one VLESS Vision inbound: %+v", before.Inbounds)
	}
	bound := must(store.GetNodeInboundByNodeAndTag(f.ctx, f.s.st.DB, node.ID, before.Inbounds[0].Tag))
	must0(t, f.s.SetHostOverride(f.ctx, ActorCLI, bound.ID, map[string]any{"flow": ""}))
	after := must(f.s.DesiredState(f.ctx, node.ID))
	if len(after.Inbounds) != 1 || after.Inbounds[0].Flow != "" || !bytes.Equal(before.Config, after.Config) {
		t.Fatal("expected only the client flow to change")
	}
	if before.Hash == after.Hash {
		t.Fatal("changed client flow retained the old desired hash")
	}
}

func TestMigrateLegacyTwoInboundsWithDisabledAndDetach(t *testing.T) {
	f := newFixture(t)

	ee, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Эстония", Country: "ee", Domain: "duck.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f.nginxNode(t, ee)

	pReality := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
	pXHTTP := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "VLESS XHTTP + REALITY", TemplateID: "vless-xhttp-reality-std"}))

	niVLESS := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: ee.ID, ProfileID: pReality.ID}))
	niXH := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: ee.ID, ProfileID: pXHTTP.ID}))

	// Disable the old Reality inbound while keeping XHTTP Reality active (exact legacy 2-inbound setup).
	off := false
	must(f.s.UpdateNodeInbound(f.ctx, ActorCLI, niVLESS.ID, NodeInboundInput{Enabled: &off}))

	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))

	if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
		t.Fatalf("MigrateLegacyToNodeConfigs: %v", err)
	}

	// Both inbounds must render and produce valid Host info for the admin card without "not found in node config".
	rDisabled, err := f.s.RenderNodeInbound(f.ctx, niVLESS.ID)
	if err != nil {
		t.Fatalf("RenderNodeInbound on disabled legacy inbound failed: %v", err)
	}
	if rDisabled.Inbound["port"] != 443 {
		t.Fatalf("expected port 443 on disabled inbound, got %v", rDisabled.Inbound["port"])
	}
	hDisabled, err := f.s.HostFor(f.ctx, niVLESS)
	if err != nil {
		t.Fatalf("HostFor on disabled legacy inbound failed: %v", err)
	}
	if hDisabled.Address == "" || hDisabled.Port != 443 {
		t.Fatalf("unexpected HostFor on disabled inbound: %+v", hDisabled)
	}

	// User subscriptions must still contain ONLY the enabled inbound (XH_EE).
	hosts := must(f.s.UserHosts(f.ctx, alice.ID))
	if len(hosts) != 1 || hosts[0].Tag != niXH.Tag {
		t.Fatalf("expected only enabled inbound %s in subscription, got %+v", niXH.Tag, hosts)
	}

	// Simulate an orphaned node_inbounds row left behind on an already-migrated node:
	// re-running MigrateLegacyToNodeConfigs (called by EnsureDefaults on startup) must clean it up.
	orphan := &store.NodeInbound{
		NodeID:   ee.ID,
		Tag:      "ORPHAN_EE",
		Enabled:  false,
		Values:   map[string]any{},
		Override: map[string]any{},
		Host:     map[string]any{},
	}
	if err := store.CreateNodeInbound(f.ctx, f.s.st.DB, orphan); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MigrateLegacyToNodeConfigs(f.ctx); err != nil {
		t.Fatalf("second MigrateLegacyToNodeConfigs: %v", err)
	}
	nisAfterClean := must(f.s.NodeInbounds(f.ctx, ee.ID))
	if len(nisAfterClean) != 2 {
		t.Fatalf("expected orphan inbound to be cleaned up, got %d inbounds: %+v", len(nisAfterClean), nisAfterClean)
	}

	// Detaching the old disabled inbound must also remove it from node_configs without breaking XH_EE.
	if err := f.s.DetachInbound(f.ctx, ActorCLI, niVLESS.ID); err != nil {
		t.Fatalf("DetachInbound on migrated node_configs inbound: %v", err)
	}
	nisRemaining := must(f.s.NodeInbounds(f.ctx, ee.ID))
	if len(nisRemaining) != 1 || nisRemaining[0].Tag != niXH.Tag {
		t.Fatalf("expected only %s remaining, got %+v", niXH.Tag, nisRemaining)
	}
	ds := must(f.s.DesiredState(f.ctx, ee.ID))
	if len(ds.Problems) > 0 {
		t.Fatalf("DesiredState problems after detaching old inbound: %v", ds.Problems)
	}
	if strings.Contains(string(ds.Config), niVLESS.Tag) {
		t.Fatalf("detached inbound %s still present in compiled Xray config:\n%s", niVLESS.Tag, ds.Config)
	}
}
