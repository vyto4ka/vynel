package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// TestDuplicateInbound copies a node inbound: same node and profile, regenerated node
// keys, kept domain and override, suffixed tag.
func TestDuplicateInbound(t *testing.T) {
	f := newFixture(t)
	nl, _, prof, _ := f.setup(t)
	ni := must(f.s.NodeInbounds(f.ctx, nl.ID))[0] // VLESS_NL
	port := 8443
	if _, err := f.s.UpdateNodeInbound(f.ctx, ActorCLI, ni.ID, NodeInboundInput{PortOverride: &port}); err != nil {
		t.Fatal(err)
	}
	orig := must(f.s.NodeInbounds(f.ctx, nl.ID))[0]
	// Point at one of the node's values to compare keys later.
	oldKey := orig.Values["REALITY_PRIVATE_KEY"]
	if oldKey == nil || oldKey == "" {
		t.Fatalf("no generated key: %v", orig.Values)
	}

	dup := must(f.s.DuplicateInbound(f.ctx, ActorCLI, ni.ID))
	if dup.ID == ni.ID || dup.NodeID != nl.ID || dup.ProfileID != prof.ID {
		t.Fatalf("copy points elsewhere: %+v", dup)
	}
	if dup.PortOverride != 8443 || !dup.Enabled {
		t.Fatalf("port/enabled not kept: %+v", dup)
	}
	if newKey := dup.Values["REALITY_PRIVATE_KEY"]; newKey == oldKey {
		t.Fatalf("keys not regenerated: %v", newKey)
	}
	if dup.Values["NODE_DOMAIN"] != orig.Values["NODE_DOMAIN"] {
		t.Fatalf("domain not kept: %v", dup.Values["NODE_DOMAIN"])
	}
	if !strings.HasSuffix(dup.Tag, "_2") || strings.TrimSuffix(dup.Tag, "_2") != orig.Tag {
		t.Fatalf("tag %q is not %q_2", dup.Tag, orig.Tag)
	}
	// The copy renders, and a second copy takes _3 (copies count from the same base tag).
	dup2 := must(f.s.DuplicateInbound(f.ctx, ActorCLI, ni.ID))
	if !strings.HasSuffix(dup2.Tag, "_3") {
		t.Fatalf("second copy tag: %q", dup2.Tag)
	}
	inbounds := must(f.s.NodeInbounds(f.ctx, nl.ID))
	if len(inbounds) != 3 {
		t.Fatalf("want 3 inbounds on the node, got %d", len(inbounds))
	}
}

func (f *fixture) storeRealityInbound(t *testing.T, n *store.Node) (*store.NodeXrayConfig, *store.NodeInbound) {
	t.Helper()
	nc := &store.NodeXrayConfig{
		NodeID: n.ID,
		ConfigJSON: `{
		  "inbounds": [
		    {"tag":"reality","port":443,"protocol":"vless","settings":{"decryption":"none"},
		     "streamSettings":{"security":"reality","realitySettings":{"target":"127.0.0.1:8443",
		      "privateKey":"$REALITY_PRIVATE_KEY","shortIds":["$REALITY_SHORT_ID"],"serverNames":["$NODE_DOMAIN"]}}},
		    {"tag":"internal","port":8443,"listen":"127.0.0.1","protocol":"dokodemo-door"}
		  ],
		  "routing":{"rules":[
		    {"inboundTag":["reality","internal"],"outboundTag":"DIRECT"},
		    {"inboundTag":"reality","outboundTag":"DIRECT"},
		    {"inboundTag":"internal","outboundTag":"DIRECT"}
		  ]}
		}`,
		Ports: []xrayconf.PortRule{
			{Kind: xrayconf.RuleDirect, InboundTag: "reality"},
			{Kind: xrayconf.RuleRealityFallback, InboundTag: "reality"},
			{Kind: xrayconf.RuleOpenPort, Port: 443, Proto: "udp"},
		},
	}
	doc := must(xrayconf.ParseConfigJSON(nc.ConfigJSON))
	must0(t, syncNodeInboundsTx(f.ctx, f.s.st.DB, n.ID, doc, "", nil))
	must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))
	orig := must(store.GetNodeInboundByNodeAndTag(f.ctx, f.s.st.DB, n.ID, "reality"))
	return nc, orig
}

func TestAttachProfileAllocatesTagsPerNode(t *testing.T) {
	f := newFixture(t)
	nl, de, profile, _ := f.setup(t)
	const tag = "shared"
	for i, node := range []*store.Node{nl, de, de} {
		in := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: node.ID, ProfileID: profile.ID, Tag: tag}))
		want := []string{tag, tag, tag + "_2"}[i]
		if in.Tag != want {
			t.Errorf("node %s allocated tag %q, want %q", node.Code, in.Tag, want)
		}
	}
}

func TestAttachProfileReservesDocumentOnlyTags(t *testing.T) {
	f := newFixture(t)
	n, _, profile, _ := f.setup(t)
	f.storeRealityInbound(t, n)
	in := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: profile.ID, Tag: "internal"}))
	if in.Tag != "internal_2" {
		t.Fatalf("allocated tag %q over existing internal inbound, want internal_2", in.Tag)
	}
	stored := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	byTag := xrayconf.InboundByTagMap(must(xrayconf.ParseConfigJSON(stored.ConfigJSON)))
	if byTag["internal"]["protocol"] != "dokodemo-door" || byTag[in.Tag]["protocol"] != "vless" {
		t.Fatalf("config did not preserve both inbounds: %v", byTag)
	}
}

func TestDuplicateInboundInStoredConfig(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	nc, orig := f.storeRealityInbound(t, n)
	before := must(f.s.RenderNodeInbound(f.ctx, orig.ID))

	dup := must(f.s.DuplicateInbound(f.ctx, ActorCLI, orig.ID))
	if dup.TemplateID != "" || dup.TemplateTag != "" {
		t.Fatalf("duplicate has unexpected template provenance: %+v", dup)
	}
	if dup.Tag != "reality_2" || must(f.s.RenderNodeInbound(f.ctx, dup.ID)).Tag != dup.Tag {
		t.Fatalf("duplicate did not render with its own tag: %+v", dup)
	}
	for _, key := range []string{xrayconf.TokRealityPrivateKey, xrayconf.TokRealityShortID} {
		if dup.Values[key] == nil || dup.Values[key] == orig.Values[key] {
			t.Fatalf("duplicate did not regenerate %s", key)
		}
	}
	if got := must(f.s.RenderNodeInbound(f.ctx, orig.ID)); !equalJSON(got.Inbound, before.Inbound) {
		t.Fatal("original inbound changed during duplication")
	}
	stored := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	wantRules := append([]xrayconf.PortRule(nil), nc.Ports...)
	for _, r := range nc.Ports[:2] {
		r.InboundTag = dup.Tag
		wantRules = append(wantRules, r)
	}
	if !equalJSON(stored.Ports, wantRules) {
		t.Fatalf("rules after duplicate: %+v", stored.Ports)
	}
}

func TestDuplicateAndDetachInboundClients(t *testing.T) {
	for _, client := range []string{`{"config":"inbound"}`, ""} {
		t.Run(firstNonEmpty(client, "empty override"), func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
			nc, orig := f.storeRealityInbound(t, n)
			nc.ClientJSON = `{"config":"node"}`
			nc.InboundClients = map[string]string{orig.Tag: client}
			must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))

			dup := must(f.s.DuplicateInbound(f.ctx, ActorCLI, orig.ID))
			nc = must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			if got := nc.ClientForInbound(dup.Tag); got != client {
				t.Errorf("duplicate client = %q, want %q", got, client)
			}
			must0(t, f.s.DetachInbound(f.ctx, ActorCLI, orig.ID))
			nc = must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			if _, ok := nc.InboundClients[orig.Tag]; ok {
				t.Errorf("detached tag %q still has a client override", orig.Tag)
			}
			if got := nc.ClientForInbound(dup.Tag); got != client {
				t.Errorf("remaining client = %q, want %q", got, client)
			}
		})
	}
}

func TestDuplicateMigratedInboundPreservesRoutingAndAccess(t *testing.T) {
	for _, templateTag := range []string{"original-template-tag", ""} {
		t.Run(firstNonEmpty(templateTag, "fallback to source tag"), func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
			_, orig := f.storeRealityInbound(t, n)
			profile := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Legacy", TemplateID: "vless-reality-selfsteal"}))
			profile.TemplateID = "missing-legacy-template"
			must0(t, store.UpdateProfile(f.ctx, f.s.st.DB, profile))
			orig.ProfileID, orig.TemplateID, orig.TemplateTag = profile.ID, "vless-reality-selfsteal", templateTag
			must0(t, store.UpdateNodeInbound(f.ctx, f.s.st.DB, orig))

			dup := must(f.s.DuplicateInbound(f.ctx, ActorCLI, orig.ID))
			wantTag := firstNonEmpty(templateTag, orig.Tag)
			if dup.TemplateID != orig.TemplateID || dup.TemplateTag != wantTag {
				t.Fatalf("duplicate provenance = %q:%q, want %q:%q", dup.TemplateID, dup.TemplateTag, orig.TemplateID, wantTag)
			}
			access := ResolveAccess([]*store.AccessRule{
				{GroupID: 1, Kind: store.AccessTemplateInbound, RefKey: orig.TemplateID + ":" + wantTag},
			}, []*store.NodeInbound{orig, dup})
			if !access[1][orig.ID] || !access[1][dup.ID] {
				t.Fatalf("template grant did not cover both inbounds: %v", access)
			}

			stored := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
			doc := must(xrayconf.ParseConfigJSON(stored.ConfigJSON))
			rules := doc["routing"].(map[string]any)["rules"].([]any)
			for i, want := range []any{[]string{orig.Tag, dup.Tag, "internal"}, []string{orig.Tag, dup.Tag}, "internal"} {
				if got := rules[i].(map[string]any)["inboundTag"]; !equalJSON(got, want) {
					t.Errorf("routing rule %d inboundTag = %v, want %v", i, got, want)
				}
			}
		})
	}
}

func TestRenameInboundInStoredConfig(t *testing.T) {
	f := newFixture(t)
	n, other, _, _ := f.setup(t)
	otherTag := must(f.s.NodeInbounds(f.ctx, other.ID))[0].Tag
	nc, orig := f.storeRealityInbound(t, n)
	if _, err := f.s.UpdateNodeInbound(f.ctx, ActorCLI, orig.ID, NodeInboundInput{Tag: "internal"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename to document-only tag: want conflict, got %v", err)
	}
	if _, err := f.s.UpdateNodeInbound(f.ctx, ActorCLI, orig.ID, NodeInboundInput{Tag: " Api "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rename to reserved API tag: want ErrInvalid, got %v", err)
	}
	for _, input := range []NodeInboundInput{{Values: map[string]any{}}, {RegenerateKeys: true}} {
		if _, err := f.s.UpdateNodeInbound(f.ctx, ActorCLI, orig.ID, input); !errors.Is(err, ErrInvalid) {
			t.Fatalf("edit legacy values on document inbound: want ErrInvalid, got %v", err)
		}
	}
	updated := must(f.s.UpdateNodeInbound(f.ctx, ActorCLI, orig.ID, NodeInboundInput{Tag: " " + otherTag + " "}))
	if updated.Tag != otherTag || must(f.s.RenderNodeInbound(f.ctx, orig.ID)).Tag != otherTag {
		t.Fatalf("renamed inbound did not render: %+v", updated)
	}
	stored := must(store.GetNodeConfig(f.ctx, f.s.st.DB, n.ID))
	wantRules := nc.Ports
	for i := range wantRules[:2] {
		wantRules[i].InboundTag = otherTag
	}
	if !equalJSON(stored.Ports, wantRules) {
		t.Fatalf("rules after rename: %+v", stored.Ports)
	}
	doc := must(xrayconf.ParseConfigJSON(stored.ConfigJSON))
	byTag := xrayconf.InboundByTagMap(doc)
	if byTag[orig.Tag] != nil || len(byTag) != 2 {
		t.Fatalf("inbound tags after rename: %v", byTag)
	}
	rules := doc["routing"].(map[string]any)["rules"].([]any)
	if tags := rules[0].(map[string]any)["inboundTag"]; !equalJSON(tags, []string{otherTag, "internal"}) {
		t.Fatalf("routing inbound tags after rename: %v", tags)
	}
	if tag := rules[1].(map[string]any)["inboundTag"]; tag != otherTag {
		t.Fatalf("scalar inboundTag after rename = %v, want %q", tag, otherTag)
	}
}

func TestRenameInboundPreservesTemplateInboundAccess(t *testing.T) {
	for _, tt := range []struct {
		name        string
		templateTag string
	}{
		{name: "original template tag", templateTag: "template-reality"},
		{name: "empty template tag"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
			_, orig := f.storeRealityInbound(t, n)
			orig.TemplateID = "vless-reality-selfsteal"
			orig.TemplateTag = tt.templateTag
			must0(t, store.UpdateNodeInbound(f.ctx, f.s.st.DB, orig))

			grantTag := orig.TemplateTag
			if grantTag == "" {
				grantTag = orig.Tag
			}
			group := must(f.s.CreateGroup(f.ctx, ActorCLI, "template-only", ""))
			must0(t, f.s.GrantAccessFull(f.ctx, ActorCLI, group.ID, store.AccessTemplateInbound, 0, orig.TemplateID+":"+grantTag))
			user := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "template-user", GroupIDs: []int64{group.ID}}))
			before := must(f.s.DesiredState(f.ctx, n.ID))
			if clients := before.Users[orig.Tag]; len(clients) != 1 || clients[0].ID != user.UUID {
				t.Fatalf("template grant did not give access before rename: %+v", clients)
			}

			const renamed = "renamed-reality"
			must(f.s.UpdateNodeInbound(f.ctx, ActorCLI, orig.ID, NodeInboundInput{Tag: renamed}))
			after := must(f.s.DesiredState(f.ctx, n.ID))
			inboundByTag(t, after.Config, renamed)
			if clients := after.Users[renamed]; len(clients) != 1 || clients[0].ID != user.UUID {
				t.Fatalf("template grant did not preserve access after rename: %+v", clients)
			}
		})
	}
}

// TestDuplicateProfile copies a profile with its values, sources and name, unattached.
func TestDuplicateProfile(t *testing.T) {
	f := newFixture(t)
	_, _, prof, _ := f.setup(t)
	prof = must(f.s.UpdateProfile(f.ctx, ActorCLI, prof.ID, ProfileInput{Name: prof.Name}))

	// The copy copies values, own sources and the name gets «(копия)».
	if len(prof.Inbound) != 0 { // the base profile follows the template
		t.Fatalf("unexpected own source: %v", prof.Inbound)
	}
	copy := must(f.s.DuplicateProfile(f.ctx, ActorCLI, prof.ID))
	if copy.ID == prof.ID {
		t.Fatal("copy is the original")
	}
	if copy.Name != prof.Name+" (копия)" {
		t.Fatalf("copy name: %q", copy.Name)
	}
	if copy.TemplateID != prof.TemplateID || copy.TagPattern != prof.TagPattern {
		t.Fatalf("template/pattern not kept: %+v", copy)
	}
	if len(copy.Values) != len(prof.Values) {
		t.Fatalf("values not copied: %v vs %v", copy.Values, prof.Values)
	}
	if len(copy.Inbound) != len(prof.Inbound) {
		t.Fatalf("own source not copied: %v", copy.Inbound)
	}
	if copy.Client != prof.Client {
		t.Fatalf("client config not copied: %q", copy.Client)
	}
	// No node bindings.
	n := 0
	for _, ni := range must(f.s.NodeInbounds(f.ctx, 0)) {
		if ni.ProfileID == copy.ID {
			n++
		}
	}
	if n != 0 {
		t.Fatalf("copy is attached to %d inbound(s)", n)
	}
	// A second copy of the same profile gets «(копия 2)».
	copy2 := must(f.s.DuplicateProfile(f.ctx, ActorCLI, prof.ID))
	if copy2.Name != prof.Name+" (копия 2)" {
		t.Fatalf("second copy name: %q", copy2.Name)
	}
}

// TestApplyProfileToNodes attaches a profile to many nodes at once; nodes without a
// domain fail (reported per node), already-attached nodes are skipped.
func TestApplyProfileToNodes(t *testing.T) {
	f := newFixture(t)
	nl, _, prof, _ := f.setup(t)
	fi, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Финляндия", Country: "fi", Domain: "fi.example.com"}))
	bare, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Без домена", Country: "ee"}))

	res := must(f.s.ApplyProfileToNodes(f.ctx, ActorCLI, prof.ID, []int64{nl.ID, fi.ID, bare.ID, 9999}))
	if len(res) != 4 {
		t.Fatalf("want 4 results, got %d", len(res))
	}
	// nl already has the profile: skipped, not an error.
	if !res[0].Skipped || res[0].Err != nil {
		t.Fatalf("attached node: %+v", res[0])
	}
	// fi gets an inbound with generated node keys and the node's domain.
	if res[1].Err != nil || res[1].Tag == "" {
		t.Fatalf("fi: %+v", res[1])
	}
	if !strings.Contains(res[1].Tag, "FI") {
		t.Fatalf("tag not rendered for the node: %q", res[1].Tag)
	}
	fiIn := must(f.s.NodeInbounds(f.ctx, fi.ID))
	if len(fiIn) != 1 || fiIn[0].Tag != res[1].Tag {
		t.Fatalf("fi inbounds: %+v", fiIn)
	}
	r := must(f.s.RenderNodeInbound(f.ctx, fiIn[0].ID))
	ss, _ := r.Inbound["streamSettings"].(map[string]any)
	rs, _ := ss["realitySettings"].(map[string]any)
	if rs["privateKey"] == "" || rs["privateKey"] == nil {
		t.Fatalf("no generated key: %v", rs)
	}
	// The node without a domain is an error in the result, the rest still applied.
	if res[2].Err == nil || !strings.Contains(res[2].Err.Error(), "NODE_DOMAIN") {
		t.Fatalf("node without domain: %+v", res[2])
	}
	if !errors.Is(res[3].Err, store.ErrNotFound) {
		t.Fatalf("missing node: %+v", res[3])
	}
}
