package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/vycheck"
)

func TestVycheckBatchLifecycleAndPersistence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st)
	now := time.Unix(1_700_000_000, 0)
	svc.SetClock(func() time.Time { return now })

	nOnline, _, err := svc.CreateNode(ctx, ActorSystem, NodeInput{Code: "de1", Name: "Germany 1", Country: "DE"})
	if err != nil {
		t.Fatal(err)
	}
	nOld, _, err := svc.CreateNode(ctx, ActorSystem, NodeInput{Code: "nl1", Name: "Netherlands Old", Country: "NL"})
	if err != nil {
		t.Fatal(err)
	}
	nOffline, _, err := svc.CreateNode(ctx, ActorSystem, NodeInput{Code: "fi1", Name: "Finland Off", Country: "FI"})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.SetNodeFacts(ctx, st.DB, nOnline.ID, store.NodeFacts{Capabilities: []string{vycheck.CapVycheck}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeFacts(ctx, st.DB, nOld.ID, store.NodeFacts{Capabilities: []string{"inventory"}}); err != nil {
		t.Fatal(err)
	}

	svc.NodeConnected = func(id int64) bool {
		return id == nOnline.ID || id == nOld.ID
	}

	var mu sync.Mutex
	started := make(chan vycheck.Request, 4)
	canceled := make(chan int64, 4)
	svc.NodeVycheckStart = func(_ context.Context, nodeID int64, req vycheck.Request) error {
		mu.Lock()
		defer mu.Unlock()
		if nodeID != nOnline.ID {
			t.Errorf("unexpected NodeVycheckStart for node %d", nodeID)
		}
		started <- req
		return nil
	}
	svc.NodeVycheckCancel = func(_ context.Context, nodeID int64, _ string) error {
		canceled <- nodeID
		return nil
	}

	view, err := svc.StartVycheck(ctx, ActorSystem, VycheckStartInput{Mode: vycheck.ModeMed, Family: vycheck.FamilyV4, Lang: "ru"})
	if err != nil {
		t.Fatalf("StartVycheck: %v", err)
	}
	if !view.Running {
		t.Fatalf("expected Running=true")
	}
	if view.TimeoutSec != int64((40 * time.Minute).Seconds()) {
		t.Fatalf("TimeoutSec = %d, want 2400 (40m)", view.TimeoutSec)
	}

	// Parallel batch must be rejected while active.
	if _, err := svc.StartVycheck(ctx, ActorSystem, VycheckStartInput{Mode: vycheck.ModeMin}); err == nil {
		t.Fatal("expected error when starting a second batch concurrently")
	}

	var req vycheck.Request
	select {
	case req = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("NodeVycheckStart was not called")
	}
	if req.ExpectCountry != "DE" || req.Mode != vycheck.ModeMed || req.Family != vycheck.FamilyV4 {
		t.Fatalf("unexpected dispatched request: %+v", req)
	}

	rowState := map[int64]string{}
	for _, r := range view.Nodes {
		rowState[r.NodeID] = r.State
	}
	if rowState[nOnline.ID] != vycheck.StateQueued {
		t.Fatalf("online node state = %q, want queued", rowState[nOnline.ID])
	}
	if rowState[nOld.ID] != vycheck.StateUnsupported {
		t.Fatalf("old node state = %q, want unsupported", rowState[nOld.ID])
	}
	if rowState[nOffline.ID] != vycheck.StateOffline {
		t.Fatalf("offline node state = %q, want offline", rowState[nOffline.ID])
	}

	// Record progress and final JSON report.
	sampleReport := json.RawMessage(`{"schema_version":"1.0","version":"v0.1.4","mode":"med","lang":"ru","duration_ms":3500,"ipv4":{"family":"ipv4","online":true}}`)
	svc.RecordVycheckStatus(ctx, nOnline.ID, &vycheck.Status{
		RunID:          req.RunID,
		State:          vycheck.StateDone,
		Stage:          vycheck.ModeMed,
		StartedAt:      now.Unix(),
		FinishedAt:     now.Unix() + 4,
		VycheckVersion: "v0.1.4",
		Report:         sampleReport,
	})

	stateView, err := svc.VycheckState(ctx)
	if err != nil {
		t.Fatalf("VycheckState: %v", err)
	}
	if stateView.Running {
		t.Fatal("expected batch Running=false after all nodes finished")
	}
	var gotOnline *VycheckNodeRow
	for i := range stateView.Nodes {
		if stateView.Nodes[i].NodeID == nOnline.ID {
			gotOnline = &stateView.Nodes[i]
		}
	}
	if gotOnline == nil || gotOnline.State != vycheck.StateDone || gotOnline.VycheckVersion != "v0.1.4" || len(gotOnline.Report) == 0 {
		t.Fatalf("unexpected online node view: %+v", gotOnline)
	}

	// Simulate panel restart: a fresh Service over the same DB restores the saved batch and report.
	svc2 := New(st)
	svc2.SetClock(func() time.Time { return now.Add(time.Minute) })
	restored, err := svc2.VycheckState(ctx)
	if err != nil {
		t.Fatalf("restored VycheckState: %v", err)
	}
	if restored.RunID != req.RunID || restored.Running {
		t.Fatalf("unexpected restored batch: runId=%q running=%v", restored.RunID, restored.Running)
	}
	var restoredOnline *VycheckNodeRow
	for i := range restored.Nodes {
		if restored.Nodes[i].NodeID == nOnline.ID {
			restoredOnline = &restored.Nodes[i]
		}
	}
	if restoredOnline == nil || string(restoredOnline.Report) != string(sampleReport) {
		t.Fatalf("restored report mismatch: %+v", restoredOnline)
	}

	// Start another run and test watchdog 10x timeout expiration.
	view2, err := svc.StartVycheck(ctx, ActorSystem, VycheckStartInput{Mode: vycheck.ModeMin, NodeIDs: []int64{nOnline.ID}})
	if err != nil {
		t.Fatalf("second StartVycheck: %v", err)
	}
	if !view2.Running {
		t.Fatal("expected second batch running")
	}
	now = now.Add(16 * time.Minute)
	expired, err := svc.VycheckState(ctx)
	if err != nil {
		t.Fatalf("expired VycheckState: %v", err)
	}
	if expired.Running {
		t.Fatal("expected batch to finish on watchdog timeout")
	}
	for _, r := range expired.Nodes {
		if r.NodeID == nOnline.ID {
			if r.State != vycheck.StateError || !strings.Contains(r.Error, "таймаут") {
				t.Fatalf("expected timeout error on node, got state=%q err=%q", r.State, r.Error)
			}
		}
	}

	// Start a third run and cancel it explicitly.
	if _, err := svc.StartVycheck(ctx, ActorSystem, VycheckStartInput{Mode: vycheck.ModeFull, NodeIDs: []int64{nOnline.ID}}); err != nil {
		t.Fatalf("third StartVycheck: %v", err)
	}
	cancelView, err := svc.CancelVycheck(ctx, ActorSystem)
	if err != nil {
		t.Fatalf("CancelVycheck: %v", err)
	}
	if cancelView.Running {
		t.Fatal("expected Running=false after CancelVycheck")
	}
	select {
	case id := <-canceled:
		if id != nOnline.ID {
			t.Fatalf("canceled node %d, want %d", id, nOnline.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("NodeVycheckCancel was not called")
	}
}
