package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestMigrationTokenLifecycle(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	f.s.SetClock(func() time.Time { return now })

	if err := f.s.SetBotToken(f.ctx, ActorCLI, "123456789:AABBCCDDEEFFGGHHIIJJKKLL"); err != nil {
		t.Fatal(err)
	}

	secret, st, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{
		KeepRemoteNodes: true,
		IncludeCerts:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" || !st.Active || !st.KeepRemoteNodes || !st.IncludeCerts {
		t.Fatalf("unexpected token status: secret=%q st=%+v", secret, st)
	}

	// Wrong secret is rejected.
	if _, err := f.s.VerifyMigrationPull(f.ctx, "wrong-secret-value-123456"); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("wrong secret returned %v, want ErrMigrationTokenInvalid", err)
	}

	// Valid pull succeeds and records PulledAt without consuming the token before commit.
	now = now.Add(time.Minute)
	pulled, err := f.s.VerifyMigrationPull(f.ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	if !pulled.Active || pulled.PulledAt != now.Unix() || !pulled.KeepRemoteNodes || !pulled.IncludeCerts {
		t.Fatalf("unexpected pulled status: %+v", pulled)
	}
	// A second pull cannot replace the snapshot already being restored.
	if _, err := f.s.VerifyMigrationPull(f.ctx, secret); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("duplicate pull: %v", err)
	}

	// Commit consumes the token and pauses the bot.
	now = now.Add(time.Minute)
	snapshot, _, _, err := store.Handoff(f.ctx, f.s.st.DB)
	if err != nil {
		t.Fatal(err)
	}
	target := MigrationTarget{Snapshot: snapshot, Recipient: "0123456789abcdef0123456789abcdef", NewIP: "203.0.113.50"}
	outcome, err := f.s.CommitMigration(f.ctx, secret, target)
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.BotPaused || !outcome.KeepRemoteNodes {
		t.Fatalf("unexpected commit outcome: %+v", outcome)
	}
	if !f.s.BotPaused(f.ctx) {
		t.Fatal("BotPaused returned false after commit")
	}

	// Replay after commit is rejected.
	if _, err := f.s.VerifyMigrationPull(f.ctx, secret); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("pull after commit returned %v", err)
	}
	if _, err := f.s.CommitMigration(f.ctx, secret, target); err != nil {
		t.Fatal(err)
	}
	target.NewIP = "203.0.113.51"
	if _, err := f.s.CommitMigration(f.ctx, secret, target); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("second commit returned %v", err)
	}

	after, err := f.s.MigrationTokenStatus(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Active || after.CommittedAt != now.Unix() || after.NewIP != "203.0.113.50" {
		t.Fatalf("unexpected status after commit: %+v", after)
	}

	if err := f.s.SetBotPaused(f.ctx, ActorCLI, false); err == nil || !f.s.BotPaused(f.ctx) {
		t.Fatal("retired bot resumed")
	}
	if err := f.s.RevokeMigrationToken(f.ctx, ActorCLI); err == nil {
		t.Fatal("reopened retired panel")
	}
}

func TestMigrationTokenExpiryAndRevoke(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	f.s.SetClock(func() time.Time { return now })

	secret, _, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(MigrationTokenTTL + time.Second)
	if _, err := f.s.VerifyMigrationPull(f.ctx, secret); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("expired token returned %v", err)
	}

	secret2, _, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeMigrationToken(f.ctx, ActorCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.VerifyMigrationPull(f.ctx, secret2); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("revoked token returned %v", err)
	}
}

func TestMigrationFreezeRejectsRenewalAndBackgroundWritesUntilRevoke(t *testing.T) {
	f := newFixture(t)
	f.s.SetClock(time.Now)
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "before"}))
	secret, _, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{})
	must0(t, err)
	must(f.s.VerifyMigrationPull(f.ctx, secret))
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "after.example.test"); err == nil {
		t.Fatal("accepted a change after pull")
	}
	if _, err := f.s.ExtendUser(f.ctx, ActorCLI, u.ID, 1, 0); err == nil {
		t.Fatal("renewal escaped snapshot")
	}
	if _, err := f.s.st.DB.ExecContext(f.ctx, "UPDATE users SET traffic_used_bytes=10 WHERE id=?", u.ID); err == nil {
		t.Fatal("background write escaped snapshot")
	}
	must0(t, f.s.RevokeMigrationToken(f.ctx, ActorCLI))
	must(f.s.ExtendUser(f.ctx, ActorCLI, u.ID, 1, 0))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "after.example.test"))
}

func TestMigrationFreezeOwnershipAndExpiry(t *testing.T) {
	f := newFixture(t)
	now := time.Now().Add(-30 * time.Second)
	f.s.SetClock(func() time.Time { return now })
	secret, st, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{})
	must0(t, err)
	old := must(f.s.VerifyMigrationPull(f.ctx, secret))
	var deadline int64
	must0(t, f.s.st.DB.QueryRowContext(f.ctx, "SELECT deadline FROM migration_handoff").Scan(&deadline))
	if deadline != st.ExpiresAt {
		t.Fatalf("deadline %d, want %d", deadline, st.ExpiresAt)
	}
	must0(t, f.s.AbortMigrationPull(f.ctx, old.Snapshot))
	if must(f.s.MigrationTokenStatus(f.ctx)).PulledAt != 0 {
		t.Fatal("failed pull still recorded")
	}
	next := must(f.s.VerifyMigrationPull(f.ctx, secret))
	must0(t, f.s.AbortMigrationPull(f.ctx, old.Snapshot))
	got, _, phase, err := store.Handoff(f.ctx, f.s.st.DB)
	if err != nil || phase != "frozen" || got != next.Snapshot || got == old.Snapshot {
		t.Fatalf("losing rollback: %q %q %v", got, phase, err)
	}
	_, _, err = f.s.IdempotentRequest(f.ctx, 1, "mutation", func(context.Context) store.Idempotent { t.Fatal("called paused mutation"); return store.Idempotent{} })
	if !errors.Is(err, store.ErrWritesPaused) {
		t.Fatalf("idempotent mutation: %v", err)
	}
	must(f.s.st.DB.ExecContext(f.ctx, "UPDATE migration_handoff SET deadline=unixepoch()-1"))
	must0(t, f.s.Maintenance(f.ctx, false))
	var triggers int
	must0(t, f.s.st.DB.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE name GLOB 'handoff_*'").Scan(&triggers))
	if triggers != 0 {
		t.Fatalf("left %d triggers", triggers)
	}
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "new.example.test"))
}

func TestMigrationHWIDReadOnly(t *testing.T) {
	f := newFixture(t)
	f.s.SetClock(time.Now)
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingHWIDEnabled, "true"))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingHWIDLimit, "1"))
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "hwid"}))
	device := DeviceInfo{HWID: "first"}
	if !must(f.s.CheckDevice(f.ctx, u, device)).OK {
		t.Fatal("registration failed")
	}
	secret, _, err := f.s.CreateMigrationToken(f.ctx, ActorCLI, MigrationTokenInput{})
	must0(t, err)
	st := must(f.s.VerifyMigrationPull(f.ctx, secret))
	for _, phase := range []string{"frozen", "committed"} {
		if phase == "committed" {
			must(f.s.CommitMigration(f.ctx, secret, MigrationTarget{Snapshot: st.Snapshot, Recipient: "0123456789abcdef0123456789abcdef", NewIP: "203.0.113.1"}))
		}
		if !must(f.s.CheckDevice(f.ctx, u, device)).OK || !must(f.s.CheckDevice(f.ctx, u, DeviceInfo{HWID: "second"})).Full {
			t.Fatalf("lost device policy during %s", phase)
		}
		if len(must(f.s.Devices(f.ctx, u.ID))) != 1 {
			t.Fatal("modified devices")
		}
	}
}
