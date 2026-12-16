package webapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/vycheck"
)

func TestNodesVycheckAPI(t *testing.T) {
	c, svc, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}

	ctx := context.Background()
	n, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Code: "de1", Name: "DE 1", Country: "DE"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeFacts(ctx, svc.Store().DB, n.ID, store.NodeFacts{Capabilities: []string{vycheck.CapVycheck}}); err != nil {
		t.Fatal(err)
	}
	svc.NodeConnected = func(id int64) bool { return id == n.ID }

	started := make(chan vycheck.Request, 1)
	svc.NodeVycheckStart = func(_ context.Context, nodeID int64, req vycheck.Request) error {
		if nodeID == n.ID {
			started <- req
		}
		return nil
	}
	svc.NodeVycheckCancel = func(_ context.Context, _ int64, _ string) error { return nil }

	// Initial GET returns node list with supported=true.
	w := c.do("GET", "/api/nodes/vycheck", "", false)
	if w.Code != 200 {
		t.Fatalf("GET vycheck: %d %s", w.Code, w.Body.String())
	}
	var initial service.VycheckBatchView
	if err := json.Unmarshal(w.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if len(initial.Nodes) != 1 || !initial.Nodes[0].Supported || !initial.Nodes[0].Online {
		t.Fatalf("unexpected initial vycheck view: %+v", initial)
	}

	// Start batch run.
	w = c.do("POST", "/api/nodes/vycheck", `{"mode":"min","family":"both"}`, true)
	if w.Code != 200 {
		t.Fatalf("POST vycheck: %d %s", w.Code, w.Body.String())
	}
	var startedView service.VycheckBatchView
	if err := json.Unmarshal(w.Body.Bytes(), &startedView); err != nil {
		t.Fatal(err)
	}
	if !startedView.Running || startedView.RunID == "" {
		t.Fatalf("expected running batch, got %+v", startedView)
	}

	select {
	case req := <-started:
		if req.RunID != startedView.RunID || req.ExpectCountry != "DE" {
			t.Fatalf("unexpected dispatched request: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for NodeVycheckStart")
	}

	// Cancel batch run.
	w = c.do("POST", "/api/nodes/vycheck/cancel", `{}`, true)
	if w.Code != 200 {
		t.Fatalf("POST vycheck cancel: %d %s", w.Code, w.Body.String())
	}
	var canceledView service.VycheckBatchView
	if err := json.Unmarshal(w.Body.Bytes(), &canceledView); err != nil {
		t.Fatal(err)
	}
	if canceledView.Running {
		t.Fatalf("expected canceled batch not running: %+v", canceledView)
	}
}
