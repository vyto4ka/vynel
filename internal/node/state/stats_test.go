package state

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/protobuf/proto"

	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

func TestFullStatsQueueRetainsPendingBatches(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Fill the offline backlog in one transaction, as if the agent had been disconnected.
	err = s.db.Update(func(tx *bolt.Tx) error {
		st, meta, err := s.ensureStats(tx)
		if err != nil {
			return err
		}
		epoch := string(meta.Get(keyEpoch))
		for seq := uint64(1); seq <= MaxQueuedBatches; seq++ {
			raw, err := proto.Marshal(&nodev1.StatsBatch{Epoch: epoch, Seq: seq})
			if err != nil {
				return err
			}
			if err := st.Put(binary.BigEndian.AppendUint64(nil, seq), raw); err != nil {
				return err
			}
		}
		return meta.Put(keySeq, binary.BigEndian.AppendUint64(nil, MaxQueuedBatches))
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := &nodev1.StatsBatch{}
	if err := s.Enqueue(latest); !errors.Is(err, ErrStatsQueueFull) {
		t.Fatalf("overflow: %v", err)
	}
	if n := s.QueueLen(); n != MaxQueuedBatches {
		t.Fatalf("overflow left %d batches, want %d", n, MaxQueuedBatches)
	}
	pending, err := s.Pending(0, 1)
	if err != nil || len(pending) != 1 || pending[0].Seq != 1 {
		t.Fatalf("oldest pending batch: %v, %v", pending, err)
	}
	if err := s.AckStats(pending[0].Epoch, MaxQueuedBatches); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(latest); err != nil || latest.Seq != MaxQueuedBatches+1 {
		t.Fatalf("enqueue after ack: %v, %v", latest, err)
	}
	pending, err = s.Pending(0, 2)
	if err != nil || len(pending) != 1 || !proto.Equal(pending[0], latest) {
		t.Fatalf("pending after ack: %v, %v", pending, err)
	}
}
