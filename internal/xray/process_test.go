package xray

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingRecoveryStopsOnCloseOrNewProcess(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("requires a command that exits immediately with success")
	}
	for _, action := range []string{"close", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p := NewProcess(Binary{Path: bin}, filepath.Join(t.TempDir(), "config.json"), nil)
			defer p.Close()
			attempted := make(chan (<-chan struct{}), 1)
			p.RestartAfterCrash = func(superseded <-chan struct{}) error {
				attempted <- superseded
				return errors.New("temporary launch failure")
			}
			if err := p.Apply(context.Background(), []byte("{}")); err != nil {
				t.Fatal(err)
			}
			var pending <-chan struct{}
			select {
			case pending = <-attempted:
			case <-time.After(5 * time.Second):
				t.Fatal("supervisor did not attempt recovery")
			}
			if action == "close" {
				p.Close()
			} else if err := p.Apply(context.Background(), []byte("{}")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-pending:
			default:
				t.Fatalf("previous recovery still pending after %s", action)
			}
		})
	}
}
