package service

import (
	"slices"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestNodeAccessIncludesBalancerAndCascadeGrants(t *testing.T) {
	f := newFixture(t)
	a, b, _, _ := f.setup(t)
	entry, exit := must(f.s.NodeInbounds(f.ctx, a.ID))[0], must(f.s.NodeInbounds(f.ctx, b.ID))[0]
	cascade := must(f.s.CreateCascade(f.ctx, ActorCLI, CascadeInput{Name: "Hop", EntryInboundID: entry.ID, ExitInboundID: exit.ID, Enabled: true}))
	balancer := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{Name: "Choice", Enabled: true,
		Members: []BalancerMemberInput{{Kind: "cascade", RefID: cascade.ID}, {Kind: "node_inbound", RefID: exit.ID}}}))
	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", GroupIDs: []int64{}}))
	bob := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "bob", GroupIDs: []int64{}}))
	must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: alice.ID, Kind: store.GrantBalancer, RefID: balancer.ID}))
	must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: bob.ID, Kind: store.GrantCascade, RefID: cascade.ID}))
	states := must(f.s.DesiredStates(f.ctx))
	for _, tc := range []struct {
		node    *store.Node
		inbound *store.NodeInbound
		names   []string
	}{
		{a, entry, []string{"alice", "bob"}},
		{b, exit, []string{"alice"}},
	} {
		view := must(f.s.NodeAccess(f.ctx, tc.node.ID, "", 50, 0))
		var names []string
		for _, user := range view.Users {
			names = append(names, user.Username)
			if len(user.Via) != 1 || user.DirectActive {
				t.Fatalf("missing source for %s on %s: %+v", user.Username, tc.node.Code, user)
			}
		}
		clients := states[tc.node.ID].Users[tc.inbound.Tag]
		if !slices.Equal(names, tc.names) || len(clients) != 2 {
			t.Fatalf("node %s: users=%v clients=%v", tc.node.Code, names, clients)
		}
	}
}

func TestDirectNodeGrantAndNodeAccessView(t *testing.T) {
	f := newFixture(t)
	nl, de, prof, mainGroup := f.setup(t)
	// Remove default AccessAll from mainGroup so we control access precisely.
	if err := f.s.RevokeAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessAll, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessProfile, prof.ID); err != nil {
		t.Fatal(err)
	}

	vipGroup := must(f.s.CreateGroup(f.ctx, ActorCLI, "VIP", ""))
	if err := f.s.GrantAccess(f.ctx, ActorCLI, vipGroup.ID, store.AccessNode, nl.ID); err != nil {
		t.Fatal(err)
	}

	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", GroupIDs: []int64{vipGroup.ID}}))
	bob := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "bob", GroupIDs: []int64{mainGroup.ID}}))
	charlie := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "charlie", GroupIDs: []int64{mainGroup.ID}}))

	// Initially bob has no hosts on nl.
	hostsBob := must(f.s.UserHosts(f.ctx, bob.ID))
	if len(hostsBob) != 0 {
		t.Fatalf("bob should have 0 hosts initially, got %d", len(hostsBob))
	}

	// Grant bob direct access to nl for 2 days, and charlie already expired 1h ago.
	expFuture := f.now.Add(48 * time.Hour)
	expPast := f.now.Add(-time.Hour)
	gBob := must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: bob.ID, Kind: store.GrantNode, RefID: nl.ID, ExpireAt: &expFuture}))
	_ = must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: charlie.ID, Kind: store.GrantNode, RefID: nl.ID, ExpireAt: &expPast}))

	// Group target for GrantNode must be rejected.
	if _, err := f.s.PutGrant(f.ctx, ActorCLI, GrantInput{GroupID: mainGroup.ID, Kind: store.GrantNode, RefID: nl.ID}); err == nil {
		t.Fatal("expected error granting kind=node to a group")
	}

	// Verify bob appears in DesiredStates and UserHosts/CurrentHosts for nl, charlie does not.
	states := must(f.s.DesiredStates(f.ctx))
	nlState := states[nl.ID]
	if nlState == nil || len(nlState.Inbounds) == 0 {
		t.Fatalf("expected nl desired state with inbounds")
	}
	inbTag := nlState.Inbounds[0].Tag
	hasUser := func(uid int64) bool {
		want := InboundEmail(uid, must(f.s.NodeInbounds(f.ctx, nl.ID))[0].ID)
		for _, c := range nlState.Users[inbTag] {
			if c.Email == want {
				return true
			}
		}
		return false
	}
	if !hasUser(alice.ID) || !hasUser(bob.ID) || hasUser(charlie.ID) {
		t.Fatalf("unexpected desired users on nl: alice=%v bob=%v charlie=%v", hasUser(alice.ID), hasUser(bob.ID), hasUser(charlie.ID))
	}

	hostsBob = must(f.s.CurrentHosts(f.ctx, bob))
	if len(hostsBob) != 1 || hostsBob[0].NodeCode != nl.Code {
		t.Fatalf("bob should see nl host via direct grant, got %+v", hostsBob)
	}
	hostsCharlie := must(f.s.CurrentHosts(f.ctx, charlie))
	if len(hostsCharlie) != 0 {
		t.Fatalf("charlie has expired grant and should see 0 hosts, got %+v", hostsCharlie)
	}

	// NodeAccess view on nl: vipGroup has direct access, directUsers has bob (active) & charlie (expired),
	// effective users has alice and bob (2 total), search filters properly.
	view := must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	if view.TotalUsers != 2 || view.ActiveUsers != 2 || len(view.DirectUsers) != 2 {
		t.Fatalf("unexpected NodeAccess summary: total=%d active=%d direct=%d", view.TotalUsers, view.ActiveUsers, len(view.DirectUsers))
	}
	var foundVIP bool
	for _, g := range view.Groups {
		if g.ID == vipGroup.ID && g.Direct && g.HasAccess && g.UsersCount == 1 {
			foundVIP = true
		}
	}
	if !foundVIP {
		t.Fatalf("expected VIP group with Direct=true in NodeAccess.Groups: %+v", view.Groups)
	}

	searchView := must(f.s.NodeAccess(f.ctx, nl.ID, "bo", 50, 0))
	if searchView.FilteredUsers != 1 || len(searchView.Users) != 1 || searchView.Users[0].Username != "bob" || searchView.Users[0].DirectGrantID != gBob.ID {
		t.Fatalf("unexpected search NodeAccess result: %+v", searchView)
	}

	// Advance clock past bob's grant expiry -> bob loses access.
	f.now = f.now.Add(72 * time.Hour)
	hostsBobAfter := must(f.s.CurrentHosts(f.ctx, bob))
	if len(hostsBobAfter) != 0 {
		t.Fatalf("bob's direct node grant should have expired, got %+v", hostsBobAfter)
	}

	// Deleting a node cleans up its GrantNode rows.
	_ = must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: bob.ID, Kind: store.GrantNode, RefID: de.ID}))
	if err := f.s.DeleteNode(f.ctx, ActorCLI, de.ID); err != nil {
		t.Fatal(err)
	}
	allGrants := must(f.s.Grants(f.ctx))
	for _, g := range allGrants {
		if g.Kind == store.GrantNode && g.RefID == de.ID {
			t.Fatalf("direct node grant survived DeleteNode: %+v", g)
		}
	}
}

func TestSetNodeGroupAccessExcludesFromBroadRules(t *testing.T) {
	f := newFixture(t)
	nl, de, _, mainGroup := f.setup(t)

	vipGroup := must(f.s.CreateGroup(f.ctx, ActorCLI, "VIP", ""))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, vipGroup.ID, store.AccessNode, nl.ID))

	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", GroupIDs: []int64{mainGroup.ID}}))
	bob := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "bob", GroupIDs: []int64{mainGroup.ID, vipGroup.ID}}))

	findGroup := func(view *NodeAccessView, gid int64) NodeAccessGroup {
		t.Helper()
		for _, g := range view.Groups {
			if g.ID == gid {
				return g
			}
		}
		t.Fatalf("group %d not found in view %+v", gid, view.Groups)
		return NodeAccessGroup{}
	}
	nodeClientEmails := func(nodeID int64) []string {
		states := must(f.s.DesiredStates(f.ctx))
		ns := states[nodeID]
		if ns == nil || len(ns.Inbounds) == 0 {
			return nil
		}
		var out []string
		for _, c := range ns.Users[ns.Inbounds[0].Tag] {
			out = append(out, c.Email)
		}
		return out
	}

	// Initially Основная has AccessAll, so both alice and bob have access to nl and de.
	viewNL := must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	mg := findGroup(viewNL, mainGroup.ID)
	if !mg.ViaAll || mg.Excluded || !mg.HasAccess {
		t.Fatalf("expected Основная to have ViaAll access to nl initially, got %+v", mg)
	}
	if viewNL.TotalUsers != 2 {
		t.Fatalf("expected 2 users on nl initially, got %d", viewNL.TotalUsers)
	}

	// Turn OFF Основная on nl: must keep AccessAll and add AccessNodeExclude(nl).
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, mainGroup.ID, false))

	rules := must(f.s.AccessRules(f.ctx, mainGroup.ID))
	hasAll, hasExcludeNL := false, false
	for _, r := range rules {
		if r.Kind == store.AccessAll {
			hasAll = true
		}
		if r.Kind == store.AccessNodeExclude && r.RefID == nl.ID {
			hasExcludeNL = true
		}
	}
	if !hasAll || !hasExcludeNL {
		t.Fatalf("expected Основная to keep AccessAll and add AccessNodeExclude(nl), got %+v", rules)
	}

	// NodeAccess(nl): Основная is excluded (HasAccess=false), only bob (via VIP) keeps access.
	viewNL = must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	mg = findGroup(viewNL, mainGroup.ID)
	if !mg.ViaAll || !mg.Excluded || mg.HasAccess {
		t.Fatalf("expected Основная to be excluded on nl, got %+v", mg)
	}
	if viewNL.TotalUsers != 1 || len(viewNL.Users) != 1 || viewNL.Users[0].Username != "bob" || !slices.Equal(viewNL.Users[0].Groups, []int64{vipGroup.ID}) {
		t.Fatalf("expected only bob via VIP on nl, got total=%d users=%+v", viewNL.TotalUsers, viewNL.Users)
	}

	// NodeAccess(de): Основная still has access to de.
	viewDE := must(f.s.NodeAccess(f.ctx, de.ID, "", 50, 0))
	mgDE := findGroup(viewDE, mainGroup.ID)
	if !mgDE.ViaAll || mgDE.Excluded || !mgDE.HasAccess || viewDE.TotalUsers != 2 {
		t.Fatalf("expected Основная to still have access to de, got %+v total=%d", mgDE, viewDE.TotalUsers)
	}

	// DesiredStates and CurrentHosts agree: alice is gone from nl, kept on de; bob stays on both.
	nlInboundID := must(f.s.NodeInbounds(f.ctx, nl.ID))[0].ID
	deInboundID := must(f.s.NodeInbounds(f.ctx, de.ID))[0].ID
	nlEmails := nodeClientEmails(nl.ID)
	if slices.Contains(nlEmails, InboundEmail(alice.ID, nlInboundID)) {
		t.Fatalf("alice must not be in nl DesiredStates after exclusion: %v", nlEmails)
	}
	if !slices.Contains(nlEmails, InboundEmail(bob.ID, nlInboundID)) {
		t.Fatalf("bob must stay in nl DesiredStates via VIP: %v", nlEmails)
	}
	deEmails := nodeClientEmails(de.ID)
	if !slices.Contains(deEmails, InboundEmail(alice.ID, deInboundID)) {
		t.Fatalf("alice must stay in de DesiredStates: %v", deEmails)
	}
	aliceHosts := must(f.s.CurrentHosts(f.ctx, alice))
	if len(aliceHosts) != 1 || aliceHosts[0].NodeCode != de.Code {
		t.Fatalf("alice should only see de in CurrentHosts, got %+v", aliceHosts)
	}
	bobHosts := must(f.s.CurrentHosts(f.ctx, bob))
	if len(bobHosts) != 2 {
		t.Fatalf("bob should still see both nl and de via VIP, got %+v", bobHosts)
	}

	// Direct personal grant to alice overrides group exclusion for alice only.
	grantAlice := must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{UserID: alice.ID, Kind: store.GrantNode, RefID: nl.ID}))
	aliceHosts = must(f.s.CurrentHosts(f.ctx, alice))
	if len(aliceHosts) != 2 {
		t.Fatalf("alice with personal GrantNode should see both hosts, got %+v", aliceHosts)
	}
	must0(t, f.s.DeleteGrant(f.ctx, ActorCLI, grantAlice.ID))

	// Turn ON Основная on nl: removes node_exclude without adding a redundant AccessNode rule.
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, mainGroup.ID, true))
	rules = must(f.s.AccessRules(f.ctx, mainGroup.ID))
	for _, r := range rules {
		if (r.Kind == store.AccessNodeExclude || r.Kind == store.AccessNode) && r.RefID == nl.ID {
			t.Fatalf("expected neither node_exclude nor redundant node rule after re-enable, got %+v", rules)
		}
	}
	viewNL = must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	mg = findGroup(viewNL, mainGroup.ID)
	if mg.Excluded || !mg.HasAccess || viewNL.TotalUsers != 2 {
		t.Fatalf("expected Основная access restored on nl, got %+v total=%d", mg, viewNL.TotalUsers)
	}

	// Plain group without broad rules: toggling OFF removes AccessNode and does NOT leave node_exclude.
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, vipGroup.ID, false))
	vipRules := must(f.s.AccessRules(f.ctx, vipGroup.ID))
	if len(vipRules) != 0 {
		t.Fatalf("expected no rules left on VIP after disabling direct node access, got %+v", vipRules)
	}
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, vipGroup.ID, true))
	vipRules = must(f.s.AccessRules(f.ctx, vipGroup.ID))
	if len(vipRules) != 1 || vipRules[0].Kind != store.AccessNode || vipRules[0].RefID != nl.ID {
		t.Fatalf("expected direct AccessNode on VIP after enabling, got %+v", vipRules)
	}

	// GrantAccess(AccessNodeExclude) clears conflicting AccessNode and vice versa.
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, vipGroup.ID, store.AccessNodeExclude, nl.ID))
	vipRules = must(f.s.AccessRules(f.ctx, vipGroup.ID))
	if len(vipRules) != 1 || vipRules[0].Kind != store.AccessNodeExclude {
		t.Fatalf("expected AccessNodeExclude to replace AccessNode, got %+v", vipRules)
	}
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, vipGroup.ID, store.AccessNode, nl.ID))
	vipRules = must(f.s.AccessRules(f.ctx, vipGroup.ID))
	if len(vipRules) != 1 || vipRules[0].Kind != store.AccessNode {
		t.Fatalf("expected AccessNode to replace AccessNodeExclude, got %+v", vipRules)
	}

	// Deleting a node cleans up its AccessNodeExclude rules too.
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, de.ID, mainGroup.ID, false))
	must0(t, f.s.DeleteNode(f.ctx, ActorCLI, de.ID))
	for _, r := range must(f.s.AccessRules(f.ctx, 0)) {
		if r.Kind == store.AccessNodeExclude && r.RefID == de.ID {
			t.Fatalf("node_exclude rule survived DeleteNode: %+v", r)
		}
	}
}

func TestNodeExcludeBlocksBroadCascadeAndBalancerGrants(t *testing.T) {
	f := newFixture(t)
	a, b, _, mainGroup := f.setup(t)
	entry, exit := must(f.s.NodeInbounds(f.ctx, a.ID))[0], must(f.s.NodeInbounds(f.ctx, b.ID))[0]

	cascade := must(f.s.CreateCascade(f.ctx, ActorCLI, CascadeInput{Name: "Hop", EntryInboundID: entry.ID, ExitInboundID: exit.ID, Enabled: true}))
	balancer := must(f.s.CreateBalancer(f.ctx, ActorCLI, BalancerInput{Name: "Choice", Enabled: true,
		Members: []BalancerMemberInput{{Kind: "node_inbound", RefID: entry.ID}, {Kind: "node_inbound", RefID: exit.ID}}}))
	alice := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", GroupIDs: []int64{mainGroup.ID}}))

	// Exclude node a from Основная (which has AccessAll).
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, a.ID, mainGroup.ID, false))

	// Auto-granted cascade and balancer touching node a must NOT leak node a to alice.
	states := must(f.s.DesiredStates(f.ctx))
	if clients := states[a.ID].Users[entry.Tag]; len(clients) != 0 {
		t.Fatalf("excluded node a must have no clients via broad cascade/balancer, got %+v", clients)
	}
	hosts := must(f.s.CurrentHosts(f.ctx, alice))
	if len(hosts) != 1 || hosts[0].NodeCode != b.Code || hosts[0].Balancer != nil {
		t.Fatalf("alice should only get node b (not excluded node a, cascade, or balancer), got %+v", hosts)
	}
	viewA := must(f.s.NodeAccess(f.ctx, a.ID, "", 50, 0))
	if viewA.TotalUsers != 0 {
		t.Fatalf("expected 0 effective users on excluded node a, got %+v", viewA.Users)
	}

	// Explicit cascade grant still works and is reflected in both DesiredStates and NodeAccess.
	_ = balancer
	must(f.s.PutGrant(f.ctx, ActorCLI, GrantInput{GroupID: mainGroup.ID, Kind: store.GrantCascade, RefID: cascade.ID}))
	states = must(f.s.DesiredStates(f.ctx))
	if clients := states[a.ID].Users[entry.Tag]; len(clients) != 1 || clients[0].Email != CascadeEmail(alice.ID, cascade.ID) {
		t.Fatalf("expected only explicit cascade client on node a, got %+v", clients)
	}
	viewA = must(f.s.NodeAccess(f.ctx, a.ID, "", 50, 0))
	if viewA.TotalUsers != 1 || len(viewA.Users) != 1 || len(viewA.Users[0].Via) != 1 || viewA.Users[0].Via[0].Kind != store.GrantCascade {
		t.Fatalf("expected explicit cascade source in NodeAccess, got %+v", viewA.Users)
	}
}

func TestSetNodeGroupAccessTemplateRuleAndAutoAccessRespectExclude(t *testing.T) {
	f := newFixture(t)
	nl, _, prof, mainGroup := f.setup(t)
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessAll, 0))
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessProfile, prof.ID))

	// Profile rule covers nl; turning OFF adds node_exclude without removing the profile rule.
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessProfile, prof.ID))
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, mainGroup.ID, false))
	view := must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	if len(view.Groups) != 1 || !view.Groups[0].Excluded || view.Groups[0].HasAccess {
		t.Fatalf("expected profile-covered group to be excluded on nl, got %+v", view.Groups)
	}

	// ensureDefaultGroupCoversNodeTx must not add a direct/template rule when node_exclude is present.
	if err := f.s.st.Tx(f.ctx, func(q store.DBTX) error {
		return ensureDefaultGroupCoversNodeTx(f.ctx, q, nl.ID, []string{"vless-reality-selfsteal"})
	}); err != nil {
		t.Fatal(err)
	}
	for _, r := range must(f.s.AccessRules(f.ctx, mainGroup.ID)) {
		if r.Kind == store.AccessXrayTemplate || (r.Kind == store.AccessNode && r.RefID == nl.ID) {
			t.Fatalf("ensureDefaultGroupCoversNodeTx overrode node_exclude: %+v", r)
		}
	}

	// AccessEverything + node_exclude must also exclude nl while keeping AccessEverything intact.
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, mainGroup.ID, store.AccessEverything, 0))
	must0(t, f.s.SetNodeGroupAccess(f.ctx, ActorCLI, nl.ID, mainGroup.ID, false))
	view = must(f.s.NodeAccess(f.ctx, nl.ID, "", 50, 0))
	if len(view.Groups) != 1 || !view.Groups[0].ViaAll || !view.Groups[0].Excluded || view.Groups[0].HasAccess {
		t.Fatalf("expected AccessEverything group to be excluded on nl, got %+v", view.Groups)
	}
}

func TestApplyNodeConfigGrantsAllSelectedTemplates(t *testing.T) {
	f := newFixture(t)
	g := must(f.s.GroupByName(f.ctx, "Основная"))
	must0(t, f.s.RevokeAccess(f.ctx, ActorCLI, g.ID, store.AccessAll, 0))
	ids := []string{"vless-reality-selfsteal", "hysteria2"}
	for i, id := range ids {
		must0(t, store.AddAccessRule(f.ctx, f.s.st.DB, &store.AccessRule{GroupID: g.ID, Kind: store.AccessXrayTemplate, RefKey: id}))
		n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: id, Domain: "host.example.test"}))
		must(f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateIDs: ids, GrantDefaultGroup: true}))
		direct := slices.ContainsFunc(must(f.s.AccessRules(f.ctx, g.ID)), func(r *store.AccessRule) bool { return r.Kind == store.AccessNode && r.RefID == n.ID })
		if direct != (i == 0) {
			t.Fatalf("covered templates %d, direct rule %v", i+1, direct)
		}
	}
}
