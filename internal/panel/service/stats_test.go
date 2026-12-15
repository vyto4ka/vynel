package service

import (
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestDelayedTrafficAfterUserDeletion(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	a := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	batch := &nodev1.StatsBatch{Epoch: "before", Seq: 1, Ts: f.now.Unix(),
		Users: []*nodev1.UserTraffic{{Email: UserEmail(a.ID), Down: 999}}}
	f.now = f.now.Add(time.Hour)
	must0(t, f.s.DeleteUser(f.ctx, ActorCLI, a.ID))
	limit := int64(100)
	b := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "bob", TrafficLimitBytes: &limit}))
	must0(t, f.s.IngestStats(f.ctx, node.ID, batch))
	got := must(f.s.User(f.ctx, b.ID))
	if got.LifetimeUsedBytes != 0 {
		t.Errorf("old/new id=%d/%d lifetime=%d usage=%d status=%s", a.ID, b.ID, got.LifetimeUsedBytes, got.TrafficUsedBytes, got.Status)
	}
}

func TestIngestStatsIdempotentAndLimits(t *testing.T) {
	f := newFixture(t)
	nl, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	limit := int64(1000)
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "u", TrafficLimitBytes: &limit}))
	changes := 0
	f.s.OnChange = func() { changes++ }

	batch := &nodev1.StatsBatch{Epoch: "e1", Seq: 1, Ts: f.now.Unix(),
		Users:  []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Up: 100, Down: 300}, {Email: "999", Down: 5}, {Email: "not-ours", Down: 5}},
		Online: []*nodev1.OnlineUser{{Email: UserEmail(u.ID), Ips: 2}},
		NodeUp: 100, NodeDown: 310,
		Metrics: &nodev1.Metrics{Cpu: 12.5, MemTotal: 1 << 30, MemUsed: 1 << 29},
	}
	for i := 0; i < 2; i++ { // the second delivery is a duplicate
		if err := f.s.IngestStats(f.ctx, nl.ID, batch); err != nil {
			t.Fatal(err)
		}
	}
	u = must(f.s.User(f.ctx, u.ID))
	if u.TrafficUsedBytes != 400 || u.LifetimeUsedBytes != 400 || u.OnlineAt == nil {
		t.Fatalf("used %d lifetime %d online %v", u.TrafficUsedBytes, u.LifetimeUsedBytes, u.OnlineAt)
	}
	if changes != 0 {
		t.Fatal("no status change yet")
	}

	// Crossing the limit makes the user limited and notifies the reconciler.
	batch2 := &nodev1.StatsBatch{Epoch: "e1", Seq: 2, Ts: f.now.Unix(), Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: 700}}}
	if err := f.s.IngestStats(f.ctx, nl.ID, batch2); err != nil {
		t.Fatal(err)
	}
	if u = must(f.s.User(f.ctx, u.ID)); u.Status != store.StatusLimited {
		t.Fatalf("want limited, got %s (%d)", u.Status, u.TrafficUsedBytes)
	}
	if changes != 1 {
		t.Fatalf("OnChange calls %d", changes)
	}

	// A new epoch (node state reset) starts over at seq 1 and is accepted.
	batch3 := &nodev1.StatsBatch{Epoch: "e2", Seq: 1, Ts: f.now.Unix(), Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: 1}}}
	if err := f.s.IngestStats(f.ctx, nl.ID, batch3); err != nil {
		t.Fatal(err)
	}
	if u = must(f.s.User(f.ctx, u.ID)); u.TrafficUsedBytes != 1101 {
		t.Fatalf("new epoch not ingested: %d", u.TrafficUsedBytes)
	}

	o := must(f.s.Overview(f.ctx))
	if o.TodayBytes != 1101 || o.OnlineNow != 1 || len(o.TopUsers) != 1 {
		t.Fatalf("overview %+v", o)
	}
	ns := must(f.s.NodeStatuses(f.ctx, nil))
	if ns[0].TodayBytes != 410 || ns[0].Metrics == nil || ns[0].Metrics.CPU != 12.5 {
		t.Fatalf("node status %+v %+v", ns[0], ns[0].Metrics)
	}
	byNode := must(f.s.UserTrafficByNode(f.ctx, u.ID, 30))
	if len(byNode) != 1 || byNode[0].Code != "NL" || byNode[0].Bytes != 1101 {
		t.Fatalf("by node %+v", byNode)
	}
}

func TestResetDueTraffic(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 10, 14, 12, 0, 0, 0, time.Local) // Wednesday
	limit := int64(100)
	mk := func(name, strategy string) *store.User {
		u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: name, TrafficLimitBytes: &limit}))
		u.ResetStrategy, u.TrafficUsedBytes = strategy, 500
		if err := store.UpdateUser(f.ctx, f.s.Store().DB, u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	day, week, month, never := mk("d", "day"), mk("w", "week"), mk("m", "month"), mk("n", "no")
	used := func(u *store.User) int64 { return must(f.s.User(f.ctx, u.ID)).TrafficUsedBytes }

	// Same day as creation: nothing is due.
	if n := must(f.s.ResetDueTraffic(f.ctx)); n != 0 {
		t.Fatalf("reset %d on creation day", n)
	}
	f.now = f.now.AddDate(0, 0, 1) // Thursday
	must(f.s.ResetDueTraffic(f.ctx))
	if used(day) != 0 || used(week) != 500 || used(month) != 500 || used(never) != 500 {
		t.Fatal("only the daily user resets on the next day")
	}
	if st := must(f.s.User(f.ctx, day.ID)).Status; st != store.StatusActive {
		t.Fatalf("reset must lift the limit, status %s", st)
	}
	f.now = time.Date(2026, 10, 19, 0, 30, 0, 0, time.Local) // next Monday
	must(f.s.ResetDueTraffic(f.ctx))
	if used(week) != 0 || used(month) != 500 {
		t.Fatal("weekly resets on Monday")
	}
	f.now = time.Date(2026, 11, 1, 0, 30, 0, 0, time.Local)
	must(f.s.ResetDueTraffic(f.ctx))
	if used(month) != 0 || used(never) != 500 {
		t.Fatal("monthly resets on the 1st, 'no' never")
	}
	// Running again in the same period does nothing.
	if n := must(f.s.ResetDueTraffic(f.ctx)); n != 0 {
		t.Fatalf("double reset %d", n)
	}
}

func TestBufferedStatsPreserveLatestOnlineTime(t *testing.T) {
	f := newFixture(t)
	live, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Live", Country: "nl"}))
	buffered, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Buffered", Country: "de"}))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	batch := &nodev1.StatsBatch{Epoch: "e", Seq: 1, Ts: f.now.Unix(),
		Online: []*nodev1.OnlineUser{{Email: UserEmail(u.ID)}},
	}
	must0(t, f.s.IngestStats(f.ctx, live.ID, batch))
	batch.Ts = f.now.Add(-time.Hour).Unix()
	must0(t, f.s.IngestStats(f.ctx, buffered.ID, batch))
	if online := must(f.s.Overview(f.ctx)).OnlineNow; online != 1 {
		t.Fatalf("online users after a buffered report: got %d, want 1", online)
	}
}

func TestOnlineTimeIsBoundedByPanelClock(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	report := func(seq uint64, reported, expected time.Time) {
		t.Helper()
		must0(t, f.s.IngestStats(f.ctx, node.ID, &nodev1.StatsBatch{Epoch: "e", Seq: seq, Ts: reported.Unix(),
			Online: []*nodev1.OnlineUser{{Email: UserEmail(u.ID)}}}))
		last := must(f.s.User(f.ctx, u.ID)).OnlineAt
		if last == nil || *last != expected.Unix() {
			t.Fatalf("report %d: last online %v, want %d", seq, last, expected.Unix())
		}
	}
	future := f.now.Add(6 * time.Hour)
	report(1, future, f.now)
	// Older panels could already have stored the future value.
	must(f.s.st.DB.ExecContext(f.ctx, "UPDATE users SET online_at=? WHERE id=?", future.Unix(), u.ID))
	queued := f.now.Add(-time.Hour)
	report(2, queued, queued)
	report(3, f.now, f.now)
	report(4, queued, f.now)
	f.now = f.now.Add(OnlineWindow + time.Second)
	if count := must(f.s.Overview(f.ctx)).OnlineNow; count != 0 {
		t.Fatalf("%d users still online after the window expired", count)
	}
}

func TestRefreshStatusesPreservesRenewalDuringScan(t *testing.T) {
	f := newFixture(t)
	expires := f.now.Add(time.Hour)
	for _, name := range []string{"first", "second"} {
		must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: name, ExpireAt: &expires}))
	}
	second := must(f.s.UserByUsername(f.ctx, "second"))
	f.now = f.now.AddDate(0, 0, 1)

	f.s.OnChange = func() {
		f.s.OnChange = nil
		must(f.s.ExtendUser(f.ctx, ActorCLI, second.ID, 0, 30))
	}
	if n := must(f.s.RefreshStatuses(f.ctx)); n != 1 {
		t.Fatalf("refreshed %d users, want only the first", n)
	}
	if got := must(f.s.User(f.ctx, second.ID)).Status; got != store.StatusActive {
		t.Fatalf("renewed user has status %s", got)
	}
}

func TestResetDueTrafficPreservesManualResetDuringScan(t *testing.T) {
	f := newFixture(t)
	first := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "first", ResetStrategy: "day"}))
	second := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "second", ResetStrategy: "day"}))
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	f.now = f.now.AddDate(0, 0, 1)
	var pending int64
	f.s.OnChange = func() {
		f.s.OnChange = nil
		pending = second.ID
		if must(store.ListAudit(f.ctx, f.s.st.DB, 1))[0].EntityID == second.ID {
			pending = first.ID
		}
		must(f.s.ResetUserTraffic(f.ctx, ActorCLI, pending))
		must0(t, f.s.IngestStats(f.ctx, node.ID, &nodev1.StatsBatch{Epoch: "e", Seq: 1, Ts: f.now.Unix(),
			Users: []*nodev1.UserTraffic{{Email: UserEmail(pending), Down: 10}}}))
	}
	if n := must(f.s.ResetDueTraffic(f.ctx)); n != 1 {
		t.Fatalf("reset %d users, want only the first", n)
	}
	if got := must(f.s.User(f.ctx, pending)).TrafficUsedBytes; got != 10 {
		t.Fatalf("traffic after manual reset: %d, want 10", got)
	}
}

func TestQuotaBoundaryWithBufferedStats(t *testing.T) {
	// Monday, the first of the month, in a zone whose midnight is not a UTC hour.
	boundary := time.Date(2026, 6, 1, 0, 0, 0, 0, time.FixedZone("UTC+5:30", 19800))
	for _, strategy := range []string{"day", "week", "month"} {
		for _, order := range []string{"new-first", "old-first", "maintenance-first"} {
			t.Run(strategy+"/"+order, func(t *testing.T) {
				f := newFixture(t)
				f.now = boundary.Add(-time.Hour)
				live, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Live", Country: "nl"}))
				buffered, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "Buffered", Country: "de"}))
				limit := int64(50)
				u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", ResetStrategy: strategy, TrafficLimitBytes: &limit}))
				ingest := func(nodeID int64, seq uint64, at time.Time, down int64) {
					t.Helper()
					b := &nodev1.StatsBatch{Epoch: "e", Seq: seq, Ts: at.Unix(), Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: down}}}
					must0(t, f.s.IngestStats(f.ctx, nodeID, b))
					must0(t, f.s.IngestStats(f.ctx, nodeID, b)) // retry after a lost acknowledgement
				}
				ingest(live.ID, 1, f.now, 55)
				f.now = boundary.Add(time.Minute)
				if order == "maintenance-first" {
					if n := must(f.s.ResetDueTraffic(f.ctx)); n != 1 {
						t.Fatalf("maintenance reset %d users", n)
					}
				}
				if order == "old-first" {
					ingest(buffered.ID, 1, boundary.Add(-time.Second), 60)
				}
				ingest(live.ID, 2, boundary, 10)
				if order != "old-first" {
					ingest(buffered.ID, 1, boundary.Add(-time.Second), 60)
				}
				if n := must(f.s.ResetDueTraffic(f.ctx)); n != 0 {
					t.Fatalf("repeated maintenance reset %d users", n)
				}
				got := must(f.s.User(f.ctx, u.ID))
				if got.LastResetAt == nil || *got.LastResetAt != boundary.Unix() || got.TrafficUsedBytes != 10 ||
					got.LifetimeUsedBytes != 125 || got.Status != store.StatusActive {
					t.Fatalf("period/lifetime %d/%d, status %s, reset %v", got.TrafficUsedBytes, got.LifetimeUsedBytes, got.Status, got.LastResetAt)
				}
				_, history := must2(store.TrafficSince(f.ctx, f.s.st.DB, boundary.Add(-24*time.Hour).Unix()))
				if history != 125 {
					t.Fatalf("traffic history: %d, want 125", history)
				}
				var audits int
				must0(t, f.s.st.DB.QueryRowContext(f.ctx, "SELECT count(*) FROM audit_log WHERE entity_id=? AND action='user.auto_reset'", u.ID).Scan(&audits))
				if audits != 1 {
					t.Fatalf("automatic reset audit entries: %d, want 1", audits)
				}
			})
		}
	}
}

func TestManualQuotaResetDiscardsOnlyEarlierUsage(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	f.now = f.now.Add(time.Hour)
	must(f.s.ResetUserTraffic(f.ctx, ActorCLI, u.ID))
	for i, sample := range []struct{ ts, bytes int64 }{{f.now.Unix(), 2}, {f.now.Unix() - 1, 9}} {
		must0(t, f.s.IngestStats(f.ctx, node.ID, &nodev1.StatsBatch{Epoch: "e", Seq: uint64(i + 1), Ts: sample.ts,
			Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: sample.bytes}}}))
	}
	got := must(f.s.User(f.ctx, u.ID))
	if got.TrafficUsedBytes != 2 || got.LifetimeUsedBytes != 11 {
		t.Fatalf("period/lifetime %d/%d, want 2/11", got.TrafficUsedBytes, got.LifetimeUsedBytes)
	}
}

func TestFailedBatchRollsBackQuotaReset(t *testing.T) {
	f := newFixture(t)
	node, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl"}))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice", ResetStrategy: "day"}))
	before := must(store.LastEventID(f.ctx, f.s.st.DB))
	beforeAudit := must(store.ListAudit(f.ctx, f.s.st.DB, 1))[0].ID
	f.now = f.now.AddDate(0, 0, 1)
	b := &nodev1.StatsBatch{Epoch: "e", Seq: 1, Ts: f.now.Unix(), Users: []*nodev1.UserTraffic{{Email: UserEmail(u.ID), Down: 10}}}
	must(f.s.st.DB.ExecContext(f.ctx, `CREATE TRIGGER reject_batch BEFORE UPDATE OF stats_seq ON nodes BEGIN SELECT RAISE(ABORT, 'reject batch'); END`))
	changes := 0
	f.s.OnChange = func() { changes++ }
	if err := f.s.IngestStats(f.ctx, node.ID, b); err == nil {
		t.Fatal("expected batch failure")
	}
	got := must(f.s.User(f.ctx, u.ID))
	if changes != 0 || got.LastResetAt != nil || got.TrafficUsedBytes != 0 || got.LifetimeUsedBytes != 0 ||
		must(store.LastEventID(f.ctx, f.s.st.DB)) != before || must(store.ListAudit(f.ctx, f.s.st.DB, 1))[0].ID != beforeAudit {
		t.Fatal("failed batch changed quota, audit, or events")
	}
	must(f.s.st.DB.ExecContext(f.ctx, "DROP TRIGGER reject_batch"))
	must0(t, f.s.IngestStats(f.ctx, node.ID, b))
	must0(t, f.s.IngestStats(f.ctx, node.ID, b))
	got = must(f.s.User(f.ctx, u.ID))
	if changes != 1 || got.LastResetAt == nil || got.TrafficUsedBytes != 10 || got.LifetimeUsedBytes != 10 ||
		must(store.LastEventID(f.ctx, f.s.st.DB)) != before+1 {
		t.Fatal("retry did not commit exactly one reset and one traffic batch")
	}
}
