package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	counters "github.com/xtls/xray-core/app/stats"
	rpc "github.com/xtls/xray-core/app/stats/command"
	bolterrors "go.etcd.io/bbolt/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/vyto4ka/vynel/internal/node/state"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/xray"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
)

func TestTrafficAbove4MiBAndQueueRetry(t *testing.T) {
	m, err := counters.NewManager(t.Context(), &counters.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	const users = 60000
	for n := range users {
		for _, direction := range []string{"uplink", "downlink"} {
			c, err := m.RegisterCounter(fmt.Sprintf("user>>>%d.synthetic>>>traffic>>>%s", n, direction))
			if err != nil {
				t.Fatal(err)
			}
			c.Set(1)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	rpc.RegisterStatsServiceServer(srv, rpc.NewStatsServer(m))
	go func() { _ = srv.Serve(l) }()
	defer srv.Stop()
	api, err := xray.DialAPI(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	disconnected, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := api.QueryStats(disconnected, "user>>>", false); err == nil {
		t.Fatal("canceled read unexpectedly succeeded")
	}
	read := func() []xray.Stat {
		t.Helper()
		stats, err := api.QueryStats(t.Context(), "user>>>", false)
		if err != nil || len(stats) != 2*users {
			t.Fatalf("read %d counters: %v", len(stats), err)
		}
		return stats
	}
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := &Agent{st: st}
	rejected := &nodev1.StatsBatch{Online: []*nodev1.OnlineUser{{Email: "\xff"}}}
	if err := a.enqueueStats(rejected, read()); err == nil || len(a.traffic) != 0 || st.QueueLen() != 0 {
		t.Fatalf("failed transaction advanced cursor or queue: %v", err)
	}
	first := &nodev1.StatsBatch{}
	if err := a.enqueueStats(first, read()); err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, u := range first.Users {
		sum += u.Up + u.Down
	}
	if sum != 2*users {
		t.Fatalf("first batch counted %d, want %d", sum, 2*users)
	}
	name := "user>>>0.synthetic>>>traffic>>>uplink"
	m.GetCounter(name).Add(3)
	inbound := xray.Stat{Name: "inbound>>>test>>>traffic>>>downlink", Value: 7}
	next := &nodev1.StatsBatch{}
	if err := a.enqueueStats(next, append(read(), inbound)); err != nil {
		t.Fatal(err)
	}
	if len(next.Users) != 1 || next.Users[0].Up != 3 || next.NodeDown != 7 {
		t.Fatalf("next batch counted %+v, node down %d", next.Users, next.NodeDown)
	}
	if err := a.enqueueStats(&nodev1.StatsBatch{}, []xray.Stat{inbound}); err != nil {
		t.Fatal(err)
	}
	recovered := &nodev1.StatsBatch{}
	if err := a.enqueueStats(recovered, []xray.Stat{{Name: name, Value: 5}}); err != nil || len(recovered.Users) != 1 || recovered.Users[0].Up != 1 {
		t.Fatalf("partial retry: %v %v", recovered, err)
	}
	// A new process starts its counters from scratch, including values higher than
	// the former cursor. Already queued batches remain available after reopening bbolt.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restarted := &Agent{st: reopened}
	b := &nodev1.StatsBatch{}
	if err := restarted.enqueueStats(b, []xray.Stat{{Name: name, Value: 9}}); err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.Pending(0, 5)
	if err != nil || len(pending) != 5 || pending[4].Users[0].Up != 9 || pending[4].Seq != 5 {
		t.Fatalf("reopened queue: %d batches, %v", len(pending), err)
	}
}

func TestXrayRestartFlushesUnqueuedTraffic(t *testing.T) {
	bin := xraytest.Binary(t)
	dir := t.TempDir()
	a, err := New(Config{DataDir: dir, Manual: true, Xray: bin})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	socks, apiPort := xraytest.FreePort(t), xraytest.FreePort(t)
	s := &state.State{Config: fmt.Appendf(nil, `{"inbounds":[{"listen":"127.0.0.1","port":%d,"tag":"test","protocol":"socks"}],
		"outbounds":[%s],"stats":{},"policy":{"system":{"statsInboundDownlink":true}},
		"api":{"tag":"api","listen":"127.0.0.1:%d","services":["StatsService"]}}`, socks, xraytest.DirectJSON, apiPort)}
	ctx := t.Context()
	if err := a.restartLocked(ctx, s); err != nil {
		t.Fatal(err)
	}
	origin := xraytest.Origin(t)
	sendTraffic := func(after int64) int64 {
		t.Helper()
		if _, err := xraytest.Fetch(ctx, socks, origin); err != nil {
			t.Fatal(err)
		}
		var absolute int64
		xraytest.Eventually(t, 3*time.Second, "inbound counter updated", func() error {
			stats, err := a.api.QueryStats(ctx, "inbound>>>test>>>traffic>>>downlink", false)
			if err != nil {
				return err
			}
			if len(stats) == 1 && stats[0].Value >= after+xraytest.OriginSize {
				absolute = stats[0].Value
				return nil
			}
			return fmt.Errorf("inbound counters: %v", stats)
		})
		return absolute
	}
	first := sendTraffic(0)
	if err := a.collectLocked(ctx); err != nil {
		t.Fatal(err)
	}
	beforeRestart := sendTraffic(first)
	if err := a.st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.restartLocked(ctx, s); !errors.Is(err, bolterrors.ErrDatabaseNotOpen) || !a.proc.Running() || a.xrayStarts != 1 {
		t.Fatalf("failed queue attempt replaced Xray: starts=%d, err=%v", a.xrayStarts, err)
	}
	st, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	a.st = st
	if err := a.restartLocked(ctx, s); err != nil {
		t.Fatal(err)
	}
	afterRestart := sendTraffic(0)
	if err := a.collectLocked(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := a.st.Pending(0, 3)
	if err != nil || len(pending) != 3 || pending[0].NodeDown != first ||
		pending[1].NodeDown != beforeRestart-first || pending[2].NodeDown != afterRestart {
		t.Fatalf("wrong traffic across restart: first=%d before=%d after=%d, queue=%v, err=%v",
			first, beforeRestart, afterRestart, pending, err)
	}
	last := sendTraffic(afterRestart)
	a.Close()
	saved, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	tail, err := saved.Pending(3, 2)
	if err != nil || len(tail) != 1 || tail[0].NodeDown != last-afterRestart {
		t.Fatalf("shutdown flush: %v, %v", tail, err)
	}
}

func TestForcedRestartWithUnavailableAPIAndFullQueue(t *testing.T) {
	a, err := New(Config{DataDir: t.TempDir(), Manual: true, Xray: xraytest.Binary(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := t.Context()
	snap := userSnapshot(t)
	if err := a.ApplySnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for range state.MaxQueuedBatches {
		if err := a.st.Enqueue(&nodev1.StatsBatch{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.restartLocked(ctx, a.cur); !errors.Is(err, state.ErrStatsQueueFull) || a.xrayStarts != 1 {
		t.Fatalf("planned restart with full queue: starts=%d, err=%v", a.xrayStarts, err)
	}
	res, _ := a.command(ctx, &nodev1.Command{Action: nodev1.Command_ACTION_RESTART_XRAY})
	if res.Error != "" || a.xrayStarts != 2 || !a.Healthy(ctx) || a.st.QueueLen() != state.MaxQueuedBatches {
		t.Fatalf("forced restart: starts=%d, queued=%d, result=%+v", a.xrayStarts, a.st.QueueLen(), res)
	}
	if err := a.api.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.restartLocked(ctx, a.cur); err != nil || a.xrayStarts != 3 || !a.Healthy(ctx) {
		t.Fatalf("liveness recovery: starts=%d, err=%v", a.xrayStarts, err)
	}
	if err := a.api.Close(); err != nil {
		t.Fatal(err)
	}
	snap.Hash, snap.Revision = "new", 2
	snap.Inbounds[0].Users[0].Email = "replacement"
	if err := a.ApplySnapshot(ctx, snap); err != nil || a.xrayStarts != 4 || !a.Healthy(ctx) || a.AppliedHash() != snap.Hash {
		t.Fatalf("hot user sync recovery: starts=%d, err=%v", a.xrayStarts, err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	rpc.RegisterStatsServiceServer(srv, exhaustedStats{})
	go func() { _ = srv.Serve(l) }()
	defer srv.Stop()
	a.api.Close()
	a.api, err = xray.DialAPI(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.restartLocked(ctx, a.cur); err != nil || a.xrayStarts != 5 || !a.Healthy(ctx) {
		t.Fatalf("oversized stats recovery: starts=%d, err=%v", a.xrayStarts, err)
	}
}

type exhaustedStats struct {
	rpc.UnimplementedStatsServiceServer
}

func (exhaustedStats) GetSysStats(context.Context, *rpc.SysStatsRequest) (*rpc.SysStatsResponse, error) {
	return &rpc.SysStatsResponse{}, nil
}

func (exhaustedStats) QueryStats(context.Context, *rpc.QueryStatsRequest) (*rpc.QueryStatsResponse, error) {
	return nil, status.Error(codes.ResourceExhausted, "synthetic message size limit")
}
