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
