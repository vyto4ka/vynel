package service

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/vycheck"
)

func TestDeleteNodeMaintenance(t *testing.T) {
	f := newFixture(t)
	a, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Code: "FI", Name: "alpha", Country: "fi"}))
	b, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Code: "DE", Name: "beta", Country: "de"}))
	for _, n := range []*store.Node{a, b} {
		must0(t, f.s.IngestStats(f.ctx, n.ID, &nodev1.StatsBatch{Epoch: "a", Seq: 1, Ts: f.now.Add(-10 * time.Minute).Unix(), Metrics: &nodev1.Metrics{Cpu: 65}}))
	}
	must0(t, f.s.DeleteNode(f.ctx, ActorCLI, a.ID))
	if err := f.s.Maintenance(f.ctx, true); err != nil {
		t.Errorf("after deletion: %v", err)
	}
	must0(t, f.s.Maintenance(f.ctx, false))
	load := must(f.s.ServerLoad(f.ctx, "24h"))
	if len(load.Nodes) != 1 || len(load.Nodes[0].Points) == 0 {
		t.Errorf("remaining node has no rollup: %+v", load.Nodes)
	}
}

func TestNodeReuse(t *testing.T) {
	f := newFixture(t)
	a, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Code: "FI", Name: "first", Country: "fi"}))
	must0(t, f.s.IngestStats(f.ctx, a.ID, &nodev1.StatsBatch{Epoch: "a", Seq: 1, Ts: f.now.Add(-10 * time.Minute).Unix(), NodeUp: 111, Metrics: &nodev1.Metrics{Cpu: 65, RxBps: 100}}))
	must0(t, store.SetNodeFacts(f.ctx, f.s.st.DB, a.ID, store.NodeFacts{Capabilities: []string{vycheck.CapVycheck}}))
	started := make(chan bool, 1)
	f.s.NodeConnected = func(int64) bool { return true }
	f.s.NodeVycheckStart = func(context.Context, int64, vycheck.Request) error { started <- true; return nil }
	v := must(f.s.StartVycheck(f.ctx, ActorCLI, VycheckStartInput{NodeIDs: []int64{a.ID}}))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("missing dispatch")
	}
	f.s.RecordVycheckStatus(f.ctx, a.ID, &vycheck.Status{RunID: v.RunID, State: vycheck.StateDone, Report: json.RawMessage(`{"label":"first"}`)})
	must0(t, f.s.DeleteNode(f.ctx, ActorCLI, a.ID))
	b, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Code: "DE", Name: "second", Country: "de"}))
	fresh := New(f.s.st)
	rows := must(fresh.VycheckState(f.ctx))
	rx, _, err := store.IfaceTraffic(f.ctx, f.s.st.DB, b.ID, 0)
	must0(t, err)
	status := must(f.s.NodeStatuses(f.ctx, nil))[0]
	if rows.Nodes[0].Included || status.Metrics != nil || status.TodayBytes != 0 || rx != 0 {
		t.Errorf("IDs %d/%d, new node %s: today=%d rx=%d previousMetrics=%v report=%s", a.ID, b.ID, b.Code, status.TodayBytes, rx, status.Metrics != nil, rows.Nodes[0].Report)
	}
}

func TestDelayedLoad(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "FI", Country: "fi"}))
	for i, delay := range []time.Duration{2 * time.Hour, 10 * time.Minute} {
		must0(t, f.s.IngestStats(f.ctx, n.ID, &nodev1.StatsBatch{Epoch: "a", Seq: uint64(i + 1), Ts: f.now.Add(-delay).Unix(), Metrics: &nodev1.Metrics{Cpu: 65}}))
	}
	must0(t, f.s.Maintenance(f.ctx, false))
	must0(t, f.s.Maintenance(f.ctx, false))
	load := must(f.s.ServerLoad(f.ctx, "24h"))
	if len(load.Nodes[0].Points) != 2 {
		t.Errorf("two samples 110 min apart, got %d buckets", len(load.Nodes[0].Points))
	}
}

func TestDelayedAfterRawPrune(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "FI", Country: "fi"}))
	bucket := f.now.Unix()/300*300 - 8*86400
	for i, cpu := range []float64{25, 75} {
		b := &nodev1.StatsBatch{Epoch: "a", Seq: uint64(i + 1), Ts: bucket + int64(i*10), Metrics: &nodev1.Metrics{Cpu: cpu}}
		must0(t, f.s.IngestStats(f.ctx, n.ID, b))
		must0(t, f.s.IngestStats(f.ctx, n.ID, b))
		must0(t, f.s.Maintenance(f.ctx, true))
	}
	points := must(store.LoadSeries(f.ctx, f.s.st.DB, bucket, bucket+300, 300))
	if len(points) != 1 || points[0].CPU != 50 || points[0].CPUMax != 75 {
		t.Fatalf("after prune: %+v", points)
	}
}

func TestOccupiedUpstream(t *testing.T) {
	f := newFixture(t)
	l, err := net.Listen("tcp", "127.0.0.1:12096")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
	res := f.s.CheckPublicPort(f.ctx, SettingSubPort, "2096", "")
	if res.Available || !strings.HasPrefix(i18n.T("en", res.Reason), "could not bind internal address 127.0.0.1:12096") {
		t.Fatalf("occupied upstream: %+v", res)
	}
	// Another nginx socket is not the public port being released.
	f.s.PortProbe = func(context.Context, string, int) PortProbeResult {
		return PortProbeResult{Owners: []PortOwner{{Proc: "nginx", PID: 123}}}
	}
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, "2096"); err == nil {
		t.Fatal("saved an occupied upstream")
	}
	if got := f.s.EffectiveSubListen(f.ctx); got != DefaultSubListen {
		t.Fatalf("listener moved to %s", got)
	}
}

func TestLateBucketAtMaintenanceBoundary(t *testing.T) {
	f := newFixture(t)
	n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "FI", Country: "fi"}))
	f.now = f.now.Add(299 * time.Second)
	bucket := f.now.Unix()/300*300 - 3600
	b := &nodev1.StatsBatch{Epoch: "a", Seq: 1, Ts: bucket + 10, Metrics: &nodev1.Metrics{Cpu: 42}}
	must0(t, f.s.IngestStats(f.ctx, n.ID, b))
	f.now = f.now.Add(time.Minute)
	must0(t, f.s.Maintenance(f.ctx, false))
	points := must(store.LoadSeries(f.ctx, f.s.st.DB, bucket, bucket+300, 300))
	if len(points) != 1 || points[0].CPU != 42 {
		t.Fatalf("hour boundary: %+v", points)
	}
}
