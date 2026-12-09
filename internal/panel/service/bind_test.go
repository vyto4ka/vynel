package service

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// Wrong codes from a single stranger lock only that Telegram ID out after 3 tries and never burn
// the admin's active bind code.
func TestBindSingleStrangerDoesNotBurnCode(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	f.s.SetClock(func() time.Time { return now })

	code := must(f.s.NewBindCode(f.ctx, ActorCLI))
	for i := 0; i < 10; i++ {
		now = now.Add(2 * time.Second)
		ok, err := f.s.BindBotAdmin(f.ctx, "00000000", BotAdmin{ID: 99})
		if ok || err != nil {
			t.Fatalf("attempt %d from stranger: ok=%v err=%v", i+1, ok, err)
		}
	}
	// After 3 failures, ID 99 is ignored even if it somehow obtains the real code.
	now = now.Add(2 * time.Second)
	if ok, err := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: 99}); ok || err != nil {
		t.Fatalf("locked-out stranger bound: ok=%v err=%v", ok, err)
	}
	// Meanwhile the real admin (ID 42) binds with the same code without trouble.
	if ok, err := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: 42, Name: "Admin"}); !ok || err != nil {
		t.Fatalf("admin failed to bind live code: ok=%v err=%v", ok, err)
	}
	if !f.s.IsBotAdmin(f.ctx, 42) || f.s.IsBotAdmin(f.ctx, 99) {
		t.Fatal("unexpected admin state")
	}
}

func TestBindThrottlePerID(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	f.s.SetClock(func() time.Time { return now })

	code := must(f.s.NewBindCode(f.ctx, ActorCLI))
	if ok, _ := f.s.BindBotAdmin(f.ctx, "00000000", BotAdmin{ID: 77}); ok {
		t.Fatal("wrong code bound")
	}
	// Less than 1 second later: throttled.
	now = now.Add(500 * time.Millisecond)
	if ok, _ := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: 77}); ok {
		t.Fatal("second attempt within 1s was not throttled")
	}
	// After 1 second: allowed.
	now = now.Add(600 * time.Millisecond)
	if ok, err := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: 77}); !ok || err != nil {
		t.Fatalf("attempt after throttle window failed: %v %v", ok, err)
	}
}

// Distributed guessing across many distinct Telegram IDs still burns the code, and a fresh code recovers.
func TestBindCodeBurnsAndRecovers(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	f.s.SetClock(func() time.Time { return now })

	code := must(f.s.NewBindCode(f.ctx, ActorCLI))
	var err error
	for i := 0; i < MaxBindDistinctIDs; i++ {
		var ok bool
		ok, err = f.s.BindBotAdmin(f.ctx, "00000000", BotAdmin{ID: int64(1000 + i)})
		if ok {
			t.Fatal("a wrong code bound")
		}
	}
	if !errors.Is(err, ErrBindCodeBurned) {
		t.Fatalf("distributed guessing did not burn code: %v", err)
	}
	if ok, _ := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: 42}); ok {
		t.Fatal("a burnt code still binds")
	}
	fresh := must(f.s.NewBindCode(f.ctx, ActorCLI))
	if ok, err := f.s.BindBotAdmin(f.ctx, fresh, BotAdmin{ID: 42}); !ok || err != nil {
		t.Fatalf("a new code does not bind: %v %v", ok, err)
	}
}

// A bind code or bot token written by a separate CLI process (vynel admin bot code / token) must
// be visible to the running panel immediately without waiting for the 10s settings cache TTL, and
// setSecret must record an outbox event so the reconciler invalidates other caches too.
func TestBindCrossProcessFreshReadAndEvent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "panel.db")

	panelStore, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer panelStore.Close()
	cliStore, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cliStore.Close()

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	panelSvc := New(panelStore)
	cliSvc := New(cliStore)
	panelSvc.SetClock(func() time.Time { return now })
	cliSvc.SetClock(func() time.Time { return now })

	// Seed an initial token and an expired bind code, then warm panelSvc's 10s settings cache.
	oldTok := "111111111:AAoldtokentokentokentokentokentoken"
	newTok := "222222222:AAnewtokentokentokentokentokentoken"
	if err := panelSvc.SetBotToken(ctx, ActorCLI, oldTok); err != nil {
		t.Fatal(err)
	}
	oldCode := must(panelSvc.NewBindCode(ctx, ActorCLI))
	now = now.Add(BindCodeTTL + time.Minute)

	// Warm panelSvc's cache (both Setting and BotToken/BindBotAdminReason).
	if got, _ := panelSvc.Setting(ctx, SettingBotToken, ""); got != oldTok {
		t.Fatalf("warm token = %q, want %q", got, oldTok)
	}
	if ok, reason, err := panelSvc.BindBotAdminReason(ctx, oldCode, BotAdmin{ID: 42}); ok || reason != "expired" || err != nil {
		t.Fatalf("expired code: ok=%v reason=%q err=%v", ok, reason, err)
	}

	evBefore, err := store.LastEventID(ctx, panelStore.DB)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate separate CLI process writing a new token and generating a fresh bind code.
	if err := cliSvc.SetBotToken(ctx, ActorCLI, newTok); err != nil {
		t.Fatal(err)
	}
	freshCode, err := cliSvc.NewBindCode(ctx, ActorCLI)
	if err != nil {
		t.Fatal(err)
	}

	evAfter, err := store.LastEventID(ctx, panelStore.DB)
	if err != nil {
		t.Fatal(err)
	}
	if evAfter <= evBefore {
		t.Fatalf("setSecret did not emit an outbox event: before=%d after=%d", evBefore, evAfter)
	}

	// Zero time elapsed: panelSvc must read the fresh token and accept the fresh code immediately.
	if got := panelSvc.BotToken(ctx); got != newTok {
		t.Fatalf("panelSvc.BotToken = %q, want %q", got, newTok)
	}
	ok, reason, err := panelSvc.BindBotAdminReason(ctx, freshCode, BotAdmin{ID: 42, Name: "Admin"})
	if !ok || reason != "" || err != nil {
		t.Fatalf("panelSvc did not accept fresh CLI bind code immediately: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if !panelSvc.IsBotAdmin(ctx, 42) || !cliSvc.IsBotAdmin(ctx, 42) {
		t.Fatal("bound admin not visible across both processes")
	}
}

// Generating a brand-new bind code clears prior per-ID lockouts so an admin who mistyped the old
// code is not stuck waiting 15 minutes after running `vynel admin bot code`.
func TestBindNewCodeClearsPriorLockout(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	f.s.SetClock(func() time.Time { return now })

	first := must(f.s.NewBindCode(f.ctx, ActorCLI))
	for i := 0; i < MaxBindFailuresPerID; i++ {
		now = now.Add(2 * time.Second)
		ok, reason, err := f.s.BindBotAdminReason(f.ctx, "00000000", BotAdmin{ID: 42})
		if ok || reason != "mismatch" || err != nil {
			t.Fatalf("wrong attempt %d: ok=%v reason=%q err=%v", i+1, ok, reason, err)
		}
	}
	now = now.Add(2 * time.Second)
	if ok, reason, err := f.s.BindBotAdminReason(f.ctx, first, BotAdmin{ID: 42}); ok || reason != "locked_out" || err != nil {
		t.Fatalf("expected locked_out on first code: ok=%v reason=%q err=%v", ok, reason, err)
	}

	second := must(f.s.NewBindCode(f.ctx, ActorCLI))
	now = now.Add(2 * time.Second)
	if ok, reason, err := f.s.BindBotAdminReason(f.ctx, second, BotAdmin{ID: 42, Name: "Admin"}); !ok || reason != "" || err != nil {
		t.Fatalf("expected fresh code to clear prior lockout: ok=%v reason=%q err=%v", ok, reason, err)
	}
}
