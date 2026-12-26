package reconciler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestIPBlocksLatestEvaluationWins(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	r := New(svc, slog.New(slog.DiscardHandler))
	ips := svc.IPs()
	ips.Confirm = 0
	ips.SetLimits(1, nil)
	entered := make(chan struct{})
	resume := make(chan struct{})
	ips.OnBlock = func(_ int64, _ []string, _, _ int) {
		close(entered)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}

	s := &session{r: r, nodeID: 1, hello: &nodev1.Hello{Capabilities: []string{CapIPLimit}}, blocksVer: -1}
	msg := &nodev1.NodeMessage{Msg: &nodev1.NodeMessage_OnlineIps{OnlineIps: &nodev1.OnlineIPs{
		Users: []*nodev1.OnlineUser{{Email: "1", IpList: []string{"192.0.2.1", "192.0.2.2"}}},
	}}}
	done := make(chan error, 1)
	go func() { done <- s.handle(ctx, msg) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("expected first evaluation to block one address")
	}

	r.setBlocks()
	existing := &session{r: r, nodeID: 2, hello: s.hello, blocksVer: -1}
	if prev := existing.nextBlocks(alwaysPush); len(prev) != 1 || len(prev[0].GetIpBlocks().GetBlocks()) == 0 {
		t.Fatal("connected node did not receive initial block")
	}
	ips.SetLimits(2, nil)
	if _, changed := ips.Evaluate(); changed {
		r.setBlocks()
	}
	close(resume)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("report did not finish")
	}
	if len(ips.Blocks()) != 0 {
		t.Fatal("tracker unexpectedly blocks an address after raising the limit")
	}
	if cleared := existing.nextBlocks(alwaysPush); len(cleared) != 1 || len(cleared[0].GetIpBlocks().GetBlocks()) != 0 {
		t.Fatal("connected node retained stale block")
	}
	sent := s.nextBlocks(alwaysPush)
	if len(sent) != 1 {
		t.Fatalf("fresh session got %d block messages, want 1", len(sent))
	}
	if got := sent[0].GetIpBlocks().GetBlocks(); len(got) != 0 {
		t.Fatalf("fresh session got %v, want the current empty block list", got)
	}
}
