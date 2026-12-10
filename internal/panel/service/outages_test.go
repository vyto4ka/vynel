package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestNodeOutagesClassificationAndAvailability(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com", Local: true}))
	de, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Германия", Country: "de", Domain: "de.example.com"}))
	// Give de a cert serial so it is watched (not pending).
	if err := store.SetNodeCert(f.ctx, f.s.Store().DB, de.ID, "serial-de-1"); err != nil {
		t.Fatal(err)
	}

	saveInv := func(nodeID int64, inst string, started int64) {
		t.Helper()
		b, err := json.Marshal(inventory.Snapshot{
			CollectedAt: f.now.Unix(),
			Agent:       &inventory.AgentRuntimeInfo{InstanceID: inst, StartedAt: started, UptimeSec: f.now.Unix() - started},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.SaveNodeInventory(f.ctx, nodeID, b); err != nil {
			t.Fatal(err)
		}
	}

	// Move past startup grace period.
	f.now = f.now.Add(2 * time.Minute)
	instNL := "inst-nl-1"
	instDE := "inst-de-1"
	saveInv(nl.ID, instNL, f.now.Add(-time.Hour).Unix())
	saveInv(de.ID, instDE, f.now.Add(-time.Hour).Unix())

	// 1. Network outage on nl: agent stayed alive with same InstanceID.
	t0 := f.now
	if err := f.s.RecordNodeDisconnect(f.ctx, nl.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(120 * time.Second)
	if err := f.s.RecordNodeReconnect(f.ctx, nl.ID, &inventory.AgentRuntimeInfo{
		InstanceID:        instNL,
		StartedAt:         t0.Add(-time.Hour).Unix(),
		UptimeSec:         3720,
		PanelLostAt:       t0.Unix(),
		PanelLostSec:      120,
		AliveDuringOutage: true,
	}); err != nil {
		t.Fatal(err)
	}
	latest, err := f.s.LatestNodeOutage(f.ctx, nl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Kind != store.OutageNetwork || latest.EndedAt == nil || *latest.EndedAt-latest.StartedAt != 120 {
		t.Fatalf("expected closed 120s network outage, got %+v", latest)
	}

	// 2. Full outage on nl: agent restarted with a new InstanceID (even if AliveDuringOutage were forged).
	f.now = f.now.Add(5 * time.Minute)
	if err := f.s.RecordNodeDisconnect(f.ctx, nl.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(300 * time.Second)
	if err := f.s.RecordNodeReconnect(f.ctx, nl.ID, &inventory.AgentRuntimeInfo{
		InstanceID:        "inst-nl-2",
		StartedAt:         f.now.Add(-5 * time.Second).Unix(),
		UptimeSec:         5,
		PanelLostSec:      300,
		AliveDuringOutage: true,
	}); err != nil {
		t.Fatal(err)
	}
	latest, err = f.s.LatestNodeOutage(f.ctx, nl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Kind != store.OutageFull {
		t.Fatalf("instance ID change must classify as full outage, got %+v", latest)
	}
	saveInv(nl.ID, "inst-nl-2", f.now.Add(-5*time.Second).Unix())

	// 3. Full outage on de with old agent (nil AgentRuntimeInfo).
	if err := f.s.RecordNodeDisconnect(f.ctx, de.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(180 * time.Second)
	if err := f.s.RecordNodeReconnect(f.ctx, de.ID, nil); err != nil {
		t.Fatal(err)
	}
	latestDE, err := f.s.LatestNodeOutage(f.ctx, de.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latestDE.Kind != store.OutageFull {
		t.Fatalf("nil agent info must classify as full outage, got %+v", latestDE)
	}

	// 4. Retroactive network outage on nl when half-open stream was replaced without RecordNodeDisconnect.
	f.now = f.now.Add(10 * time.Minute)
	retroLost := f.now.Add(-45 * time.Second).Unix()
	if err := f.s.RecordNodeReconnect(f.ctx, nl.ID, &inventory.AgentRuntimeInfo{
		InstanceID:        "inst-nl-2",
		StartedAt:         f.now.Add(-20 * time.Minute).Unix(),
		UptimeSec:         1200,
		PanelLostAt:       retroLost,
		PanelLostSec:      45,
		AliveDuringOutage: true,
	}); err != nil {
		t.Fatal(err)
	}
	latest, err = f.s.LatestNodeOutage(f.ctx, nl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Kind != store.OutageNetwork || latest.EndedAt == nil || *latest.EndedAt-latest.StartedAt != 45 {
		t.Fatalf("expected retroactive 45s network outage, got %+v", latest)
	}

	// 5. Ongoing outage on de -> verify ServerAvailability reflects it, then disabling de closes it.
	f.now = f.now.Add(2 * time.Minute)
	if err := f.s.RecordNodeDisconnect(f.ctx, de.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(60 * time.Second)

	f.s.NodeConnected = func(id int64) bool { return id == nl.ID }
	rep, err := f.s.ServerAvailability(f.ctx, "24h", 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Summary.TotalOutages != 5 || rep.Summary.NetworkOutages != 2 || rep.Summary.FullOutages != 2 || rep.Summary.OngoingOutages != 1 {
		t.Fatalf("unexpected summary counts: %+v", rep.Summary)
	}
	if rep.Summary.TotalDowntimeSec != 120+300+180+45+60 {
		t.Fatalf("unexpected total downtime %d", rep.Summary.TotalDowntimeSec)
	}
	if rep.Summary.MaxDurationSec != 300 || rep.Summary.AffectedNodes != 2 || rep.Summary.WatchedNodes != 2 {
		t.Fatalf("unexpected summary stats: %+v", rep.Summary)
	}
	if rep.Summary.UptimePct >= 100 || rep.Summary.UptimePct <= 0 {
		t.Fatalf("unexpected uptimePct %.2f", rep.Summary.UptimePct)
	}

	// Scoped to a single node.
	repNL, err := f.s.ServerAvailability(f.ctx, "7d", nl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(repNL.Nodes) != 1 || repNL.Nodes[0].TotalOutages != 3 || repNL.Nodes[0].NetworkOutages != 2 || repNL.Nodes[0].FullOutages != 1 {
		t.Fatalf("unexpected single-node availability: %+v", repNL.Nodes)
	}

	// Disabling de closes its ongoing outage.
	if _, err := f.s.UpdateNode(f.ctx, ActorCLI, de.ID, NodeInput{Name: de.Name, Country: de.Country, Domain: de.Domain}, false); err != nil {
		t.Fatal(err)
	}
	latestDE, err = f.s.LatestNodeOutage(f.ctx, de.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latestDE.EndedAt == nil {
		t.Fatalf("disabling a node should close its ongoing outage: %+v", latestDE)
	}
}

func TestAvailabilityWatchedDowntime(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Remote", Domain: "remote.example.com"}))
	db := f.s.Store().DB
	if err := store.SetNodeCert(f.ctx, db, node.ID, "serial-remote"); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(6 * 24 * time.Hour)
	check := func(watched, ongoing int, downtime int64) *AvailabilityReport {
		t.Helper()
		rep := must(f.s.ServerAvailability(f.ctx, "7d", 0))
		sum := rep.Summary
		if sum.WatchedNodes != watched || sum.WatchedOngoingOutages != ongoing || sum.WatchedDowntimeSec != downtime || sum.UptimePct != 100 {
			t.Fatalf("unexpected watched availability: %+v", sum)
		}
		return rep
	}

	if err := f.s.RecordNodeDisconnect(f.ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	check(1, 1, 0)
	if err := f.s.RecordNodeReconnect(f.ctx, node.ID, nil); err != nil {
		t.Fatal(err)
	}
	rep := check(1, 0, 0)
	if n := rep.Nodes[0]; n.TotalOutages != 1 || n.TotalDowntimeSec != 0 || n.Ongoing {
		t.Fatalf("expected a closed zero-duration outage: %+v", n)
	}

	f.now = f.now.Add(time.Second)
	if err := f.s.RecordNodeDisconnect(f.ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(20 * time.Second)
	check(1, 1, 20)
	if err := f.s.RevokeNode(f.ctx, ActorCLI, node.ID, false); err != nil {
		t.Fatal(err)
	}
	rep = check(0, 0, 0)
	if n := rep.Nodes[0]; !n.Enabled || !n.Ongoing || n.TotalDowntimeSec != 20 || rep.Summary.TotalDowntimeSec != 20 {
		t.Fatalf("expected downtime to remain in incident statistics: node=%+v summary=%+v", n, rep.Summary)
	}
}
