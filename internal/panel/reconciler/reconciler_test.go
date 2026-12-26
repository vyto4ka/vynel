package reconciler

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func alwaysPush() bool { return true }

func TestHandoffHoldsRemoteConfigUntilActive(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := New(service.New(st), nil)
	r.desired[1] = bigDesired(1, "pending")
	r.blocks = &nodev1.IPBlocks{}
	hello := &nodev1.Hello{Capabilities: []string{CapIPLimit}}
	remote := &session{r: r, nodeID: 1, hello: hello, blocksVer: -1}
	push := func(s *session) []*nodev1.PanelMessage {
		allowed := func() bool { return s.mayPushConfig(ctx) }
		return append(s.next(allowed), s.nextBlocks(allowed)...)
	}
	setPhase := func(phase string) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO migration_handoff(id,snapshot,phase) VALUES(1,'test',?)
			ON CONFLICT(id) DO UPDATE SET phase=excluded.phase`, phase); err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range []string{"standby", "committed"} {
		setPhase(phase)
		if msgs := push(remote); len(msgs) != 0 || remote.pending != nil || remote.blocksVer != -1 {
			t.Fatalf("%s advanced remote delivery: %v", phase, msgs)
		}
		local := &session{r: r, nodeID: 1, local: true, hello: hello, blocksVer: -1}
		if msgs := push(local); len(msgs) != 2 || msgs[0].GetSnapshot() == nil || msgs[1].GetIpBlocks() == nil {
			t.Fatalf("%s blocked local bootstrap: %v", phase, msgs)
		}
	}
	setPhase("active")
	if msgs := push(remote); len(msgs) != 2 || msgs[0].GetSnapshot() == nil || msgs[1].GetIpBlocks() == nil {
		t.Fatalf("active did not send retained updates: %v", msgs)
	}
}

func TestStatsFailureStopsCumulativeAcknowledgments(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	n, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "FI", Country: "fi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec("CREATE TEMP TRIGGER fail_cursor BEFORE UPDATE OF stats_seq ON nodes WHEN NEW.stats_seq=1 BEGIN SELECT RAISE(ABORT,'write failure'); END"); err != nil {
		t.Fatal(err)
	}
	r := New(svc, slog.New(slog.DiscardHandler))
	close(r.ready)
	p, a := Pipe(ctx)
	defer a.Close()
	for _, seq := range []uint64{1, 2} {
		if err := a.Send(&nodev1.NodeMessage{Msg: &nodev1.NodeMessage_Stats{Stats: &nodev1.StatsBatch{Epoch: "before", Seq: seq, Ts: time.Now().Unix()}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Serve(n.ID, p); err == nil || ctx.Err() != nil {
		t.Fatalf("expected session to stop on write error, got %v", err)
	}
	got, err := store.GetNode(ctx, st.DB, n.ID)
	if err != nil || got.StatsSeq != 0 {
		t.Fatalf("advanced cursor after failed write: %v", err)
	}
}

func TestDelta(t *testing.T) {
	in := []service.DesiredInbound{{Tag: "VLESS_NL", Protocol: "vless", Flow: "xtls-rprx-vision"}}
	from := &service.DesiredState{Hash: "a", Inbounds: in, Users: map[string][]xrayconf.Client{
		"VLESS_NL": {{Email: "1", ID: "u1"}, {Email: "2", ID: "u2"}, {Email: "3", ID: "u3"}},
	}}
	to := &service.DesiredState{Hash: "b", Inbounds: in, Users: map[string][]xrayconf.Client{
		"VLESS_NL": {{Email: "1", ID: "u1"}, {Email: "2", ID: "u2-new"}, {Email: "4", ID: "u4"}},
	}}
	d := Delta(from, to, 7)
	if d.BaseHash != "a" || d.Hash != "b" || d.Revision != 7 {
		t.Fatalf("header %+v", d)
	}
	got := map[string]nodev1.UserOp_Kind{}
	for _, op := range d.Ops {
		got[op.User.Email] = op.Kind
		if op.Kind == nodev1.UserOp_KIND_UPSERT && op.Flow != "xtls-rprx-vision" {
			t.Fatalf("upsert without flow: %+v", op)
		}
	}
	want := map[string]nodev1.UserOp_Kind{"2": nodev1.UserOp_KIND_UPSERT, "4": nodev1.UserOp_KIND_UPSERT, "3": nodev1.UserOp_KIND_REMOVE}
	if len(got) != len(want) {
		t.Fatalf("ops %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("op for %s: got %v want %v", k, got[k], v)
		}
	}
}

func TestAckTimeoutAfterDesiredStateReverts(t *testing.T) {
	r := New(nil, nil)
	r.AckTimeout = 0
	original, change := bigDesired(1, "original"), bigDesired(2, "change")
	s := &session{r: r, nodeID: 1, applied: original, appliedH: original.Hash, hello: &nodev1.Hello{}}
	r.desired[1] = change
	if msgs := s.next(alwaysPush); len(msgs) != 1 || msgs[0].GetDelta().GetHash() != change.Hash {
		t.Fatal("expected a delta for the change")
	}

	r.desired[1] = original
	if msgs := s.next(alwaysPush); len(msgs) != 1 || msgs[0].GetSnapshot().GetHash() != original.Hash {
		t.Fatal("did not resend the original config after the missing acknowledgement")
	}
}

func TestFlowChangeSendsSnapshot(t *testing.T) {
	r := New(nil, nil)
	from, to := bigDesired(1, "from"), bigDesired(1, "to")
	to.Inbounds[0].Flow = "xtls-rprx-vision"
	s := &session{r: r, nodeID: 1, applied: from, appliedH: from.Hash, hello: &nodev1.Hello{}}
	r.desired[1] = to
	msgs := s.next(alwaysPush)
	if len(msgs) != 1 || msgs[0].GetSnapshot() == nil {
		t.Fatal("inbound flow change requires a snapshot for existing users")
	}
	if got := msgs[0].GetSnapshot().GetInbounds()[0].GetFlow(); got != to.Inbounds[0].Flow {
		t.Fatalf("snapshot flow = %q", got)
	}
}

type failedSendStream struct{ Stream }

func (failedSendStream) Send(*nodev1.PanelMessage) error { return io.ErrClosedPipe }

func TestSendFailureCancelsSession(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{r: New(nil, nil), stream: failedSendStream{}, cancel: cancel, out: make(chan *nodev1.PanelMessage, 1)}
	s.out <- &nodev1.PanelMessage{}
	s.pushLoop(ctx)
	if ctx.Err() == nil {
		t.Fatal("session still active after the sender exited")
	}
}

func TestSnapshotKeepsInboundOrder(t *testing.T) {
	ds := &service.DesiredState{Hash: "h", Config: []byte("{}"),
		Inbounds: []service.DesiredInbound{{Tag: "B"}, {Tag: "A"}},
		Users:    map[string][]xrayconf.Client{"A": {{Email: "1", ID: "x"}}},
	}
	s := Snapshot(ds, 3)
	if s.Inbounds[0].Tag != "B" || len(s.Inbounds[1].Users) != 1 || s.Revision != 3 {
		t.Fatalf("snapshot %+v", s)
	}
}

func bigDesired(users int, hash string) *service.DesiredState {
	ds := &service.DesiredState{Config: []byte(`{}`), Hash: hash, Users: map[string][]xrayconf.Client{},
		Inbounds: []service.DesiredInbound{{Tag: "VLESS_NL", Protocol: "vless"}}}
	for i := 0; i < users; i++ {
		ds.Users["VLESS_NL"] = append(ds.Users["VLESS_NL"], xrayconf.Client{Email: strconv.Itoa(1000000 + i), ID: "00000000-0000-4000-8000-" + strconv.Itoa(100000000000+i)})
	}
	return ds
}

// Agents with "chunks" get a big snapshot in parts, older ones whole; a delta that grew as big
// as a snapshot (a bulk change) goes in parts too.
func TestNextSendsParts(t *testing.T) {
	r := New(nil, nil)
	s := &session{r: r, nodeID: 1}
	ds := bigDesired(100000, "big")
	r.desired[1], r.revision[1] = ds, 3

	s.hello = &nodev1.Hello{}
	if msgs := s.next(alwaysPush); len(msgs) != 1 || msgs[0].GetSnapshot().GetParts() != 0 {
		t.Fatalf("old agent: %d messages", len(msgs))
	}
	s.pending, s.hello = nil, &nodev1.Hello{Capabilities: []string{CapChunks}}
	msgs := s.next(alwaysPush)
	if len(msgs) < 4 {
		t.Fatalf("agent with chunks: %d messages", len(msgs))
	}
	for i, m := range msgs {
		if sn := m.GetSnapshot(); sn == nil || sn.Part != int32(i) || sn.Parts != int32(len(msgs)) || sn.Hash != "big" {
			t.Fatalf("part %d: %+v", i, m)
		}
	}
	if s.pending != ds {
		t.Fatal("the snapshot is not pending as a whole")
	}
	// The node acknowledged the small state; now almost every user changes.
	s.pending, s.applied, s.appliedH = nil, bigDesired(10, "small"), "small"
	if msgs := s.next(alwaysPush); len(msgs) < 4 || msgs[0].GetSnapshot() == nil {
		t.Fatalf("huge delta: %d messages, first %T", len(msgs), msgs[0].Msg)
	}
	// A small change stays a delta.
	r.desired[1] = bigDesired(11, "small+1")
	s.pending = nil
	if msgs := s.next(alwaysPush); len(msgs) != 1 || msgs[0].GetDelta() == nil {
		t.Fatalf("small delta: %d messages", len(msgs))
	}
}

func TestFirstHelloOfOldAgentPlansCaddy(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := svc.EnsureLocalNode(ctx, service.NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	prof, err := svc.CreateProfile(ctx, service.ActorCLI, service.ProfileInput{Name: "XHTTP", TemplateID: "vless-xhttp-tls"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AttachProfile(ctx, service.ActorCLI, service.AttachInput{NodeID: n.ID, ProfileID: prof.ID}); err != nil {
		t.Fatal(err)
	}
	r := New(svc, slog.New(slog.DiscardHandler))
	if err := r.recompute(ctx); err != nil {
		t.Fatal(err)
	}
	if ds := r.desiredFor(n.ID); ds == nil || ds.Nginx == "" || len(ds.Caddy) != 0 {
		t.Fatal("a node that never reported should be planned for nginx")
	}

	// An agent without the nginx capability: its first snapshot must already be the Caddy one.
	s := &session{r: r, nodeID: n.ID}
	hello := &nodev1.Hello{AgentVersion: "1.0.0", XrayVersion: "25.1.1", CaddyVersion: "2.8.4"}
	if err := s.handle(ctx, &nodev1.NodeMessage{Msg: &nodev1.NodeMessage_Hello{Hello: hello}}); err != nil {
		t.Fatal(err)
	}
	if ds := r.desiredFor(n.ID); ds == nil || ds.Nginx != "" || len(ds.Caddy) == 0 {
		t.Fatalf("old agent got nginx %q / caddy %d bytes", ds.Nginx, len(ds.Caddy))
	}
}
