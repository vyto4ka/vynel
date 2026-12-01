package service

import (
	"errors"
	"testing"
	"time"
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
