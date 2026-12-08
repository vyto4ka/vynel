package agent

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestHelloAgentRuntimeInfo(t *testing.T) {
	newAgent := func(dir string) *Agent {
		t.Helper()
		a, err := New(Config{
			DataDir:    dir,
			Manual:     true,
			CheckFacts: func() []string { return nil },
			Inventory:  func(context.Context) inventory.Snapshot { return inventory.Snapshot{CollectedAt: time.Now().Unix()} },
			Addresses:  func() []*nodev1.Address { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { a.Close() })
		return a
	}

	dir := t.TempDir()
	a := newAgent(dir)
	a.mu.Lock()
	a.invSnap = &inventory.Snapshot{CollectedAt: time.Now().Unix()}
	a.mu.Unlock()

	h1 := a.buildHello()
	if !slices.Contains(h1.Capabilities, CapOutageReport) {
		t.Fatalf("missing capability %q in %v", CapOutageReport, h1.Capabilities)
	}
	var s1 inventory.Snapshot
	if err := json.Unmarshal(h1.InventoryJson, &s1); err != nil {
		t.Fatalf("unmarshal initial inventory: %v", err)
	}
	if s1.Agent == nil || s1.Agent.InstanceID == "" {
		t.Fatalf("expected non-empty AgentRuntimeInfo.InstanceID, got %+v", s1.Agent)
	}
	if s1.Agent.AliveDuringOutage || s1.Agent.PanelLostAt != 0 || s1.Agent.PanelLostSec != 0 {
		t.Fatalf("first connect must not report AliveDuringOutage, got %+v", s1.Agent)
	}

	// Simulate unexpected disconnect while agent stays alive.
	lost := time.Now().Add(-15 * time.Second)
	a.mu.Lock()
	a.lostAt = lost
	a.mu.Unlock()

	h2 := a.buildHello()
	var s2 inventory.Snapshot
	if err := json.Unmarshal(h2.InventoryJson, &s2); err != nil {
		t.Fatalf("unmarshal reconnect inventory: %v", err)
	}
	if s2.Agent == nil || !s2.Agent.AliveDuringOutage {
		t.Fatalf("reconnect must set AliveDuringOutage=true, got %+v", s2.Agent)
	}
	if s2.Agent.InstanceID != s1.Agent.InstanceID {
		t.Fatalf("instance id changed across network reconnect: %q -> %q", s1.Agent.InstanceID, s2.Agent.InstanceID)
	}
	if s2.Agent.PanelLostSec < 14 || s2.Agent.PanelLostAt != lost.Unix() {
		t.Fatalf("unexpected lost timing: %+v", s2.Agent)
	}

	// Mid-session facts refresh must not advertise an outage.
	hRefresh := a.buildHelloWith(true)
	var sRefresh inventory.Snapshot
	if err := json.Unmarshal(hRefresh.InventoryJson, &sRefresh); err != nil {
		t.Fatalf("unmarshal refresh inventory: %v", err)
	}
	if sRefresh.Agent == nil || sRefresh.Agent.AliveDuringOutage || sRefresh.Agent.PanelLostSec != 0 {
		t.Fatalf("mid-session refresh must not set AliveDuringOutage, got %+v", sRefresh.Agent)
	}

	// Simulated agent restart gets a fresh instance ID and AliveDuringOutage=false.
	aRestarted := newAgent(t.TempDir())
	aRestarted.mu.Lock()
	aRestarted.invSnap = &inventory.Snapshot{CollectedAt: time.Now().Unix()}
	aRestarted.mu.Unlock()

	h3 := aRestarted.buildHello()
	var s3 inventory.Snapshot
	if err := json.Unmarshal(h3.InventoryJson, &s3); err != nil {
		t.Fatalf("unmarshal restarted inventory: %v", err)
	}
	if s3.Agent == nil || s3.Agent.InstanceID == "" || s3.Agent.InstanceID == s1.Agent.InstanceID {
		t.Fatalf("restarted agent should have new InstanceID: old=%q new=%+v", s1.Agent.InstanceID, s3.Agent)
	}
	if s3.Agent.AliveDuringOutage {
		t.Fatalf("restarted agent must not report AliveDuringOutage, got %+v", s3.Agent)
	}
}
