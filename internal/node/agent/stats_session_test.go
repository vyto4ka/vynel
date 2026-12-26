package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/panel/reconciler"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/update"
)

func TestStatsBacklogDrainsOverAIOPipe(t *testing.T) {
	for _, mode := range []string{"backlog", "paused without ACK"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				panel, node := reconciler.Pipe(ctx)
				a, err := New(Config{
					DataDir:      t.TempDir(),
					Manual:       true,
					Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
					Addresses:    func() []*nodev1.Address { return nil },
					Inventory:    func(context.Context) inventory.Snapshot { return inventory.Snapshot{} },
					CheckFacts:   func() []string { return nil },
					UpdateStatus: func() *update.Status { return nil },
					Dial:         func(context.Context) (Conn, error) { return node, nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				defer a.Close()
				const count = 150
				for i := 1; i <= count; i++ {
					if err := a.st.Enqueue(&nodev1.StatsBatch{NodeUp: int64(i)}); err != nil {
						t.Fatal(err)
					}
				}
				done := make(chan error, 1)
				go func() { done <- a.session(ctx) }()
				defer func() {
					cancel()
					if err := <-done; !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
						t.Errorf("agent session ended with %v", err)
					}
				}()
				recvBatch := func() *nodev1.StatsBatch {
					t.Helper()
					for {
						msg, err := panel.Recv()
						if err != nil {
							t.Fatal(err)
						}
						if batch := msg.GetStats(); batch != nil {
							return batch
						}
					}
				}
				batch := recvBatch()
				if mode == "paused without ACK" {
					start := time.Now()
					retry := recvBatch()
					if retry.Seq != batch.Seq || retry.Epoch != batch.Epoch || retry.NodeUp != batch.NodeUp ||
						time.Since(start) < time.Minute || a.st.QueueLen() != count {
						t.Fatal("lost ACK did not retry the same unacknowledged batch")
					}
					batch = retry
				}
				for i := 1; i <= count; i++ {
					if batch.Seq != uint64(i) || batch.NodeUp != int64(i) {
						t.Fatalf("batch %d has sequence %d and traffic %d", i, batch.Seq, batch.NodeUp)
					}
					ack := &nodev1.StatsAck{Epoch: batch.Epoch, Seq: batch.Seq}
					if err := panel.Send(&nodev1.PanelMessage{Msg: &nodev1.PanelMessage_StatsAck{StatsAck: ack}}); err != nil {
						t.Fatal(err)
					}
					if i < count {
						batch = recvBatch()
					}
				}
				synctest.Wait()
				if left := a.st.QueueLen(); left != 0 {
					t.Fatalf("%d acknowledged batches remain queued", left)
				}
			})
		})
	}
}
