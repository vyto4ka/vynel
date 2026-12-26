package service

import (
	"errors"
	"testing"
	"time"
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
	// A repeated pull before commit is allowed while the token is still active.
	now = now.Add(10 * time.Second)
	pulled2, err := f.s.VerifyMigrationPull(f.ctx, secret)
	if err != nil {
		t.Fatalf("repeated pull before commit: %v", err)
	}
	if !pulled2.Active || pulled2.PulledAt != now.Unix() {
		t.Fatalf("unexpected repeated pull status: %+v", pulled2)
	}

	// Commit consumes the token and pauses both the Telegram bot and webhooks.
	now = now.Add(time.Minute)
	target := MigrationTarget{NewIP: "203.0.113.50", GatewayAddr: "203.0.113.50:9443"}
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
	if !f.s.WebhooksPaused(f.ctx) {
		t.Fatal("WebhooksPaused returned false after commit")
	}

	// Pull after commit is rejected.
	if _, err := f.s.VerifyMigrationPull(f.ctx, secret); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("pull after commit returned %v", err)
	}
	// Idempotent retry for the exact same target succeeds until the token expires.
	retryOutcome, err := f.s.CommitMigration(f.ctx, secret, target)
	if err != nil {
		t.Fatalf("idempotent commit retry: %v", err)
	}
	if !retryOutcome.BotPaused || !retryOutcome.KeepRemoteNodes {
		t.Fatalf("unexpected retry outcome: %+v", retryOutcome)
	}
	// Changing target address on retry is rejected.
	if _, err := f.s.CommitMigration(f.ctx, secret, MigrationTarget{NewIP: "203.0.113.51", GatewayAddr: target.GatewayAddr}); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("commit with different NewIP returned %v", err)
	}
	if _, err := f.s.CommitMigration(f.ctx, secret, MigrationTarget{NewIP: target.NewIP, GatewayAddr: "203.0.113.51:9443"}); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("commit with different GatewayAddr returned %v", err)
	}

	after, err := f.s.MigrationTokenStatus(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Active || after.CommittedAt != now.Unix() || after.NewIP != "203.0.113.50" {
		t.Fatalf("unexpected status after commit: %+v", after)
	}

	// Once TTL expires, even an identical commit retry is rejected.
	now = now.Add(MigrationTokenTTL)
	if _, err := f.s.CommitMigration(f.ctx, secret, target); !errors.Is(err, ErrMigrationTokenInvalid) {
		t.Fatalf("expired commit retry returned %v, want ErrMigrationTokenInvalid", err)
	}

	// Resuming bot and webhooks works normally.
	if err := f.s.SetBotPaused(f.ctx, ActorCLI, false); err != nil || f.s.BotPaused(f.ctx) {
		t.Fatalf("SetBotPaused(false): %v paused=%v", err, f.s.BotPaused(f.ctx))
	}
	if err := f.s.SetWebhooksPaused(f.ctx, ActorCLI, false); err != nil || f.s.WebhooksPaused(f.ctx) {
		t.Fatalf("SetWebhooksPaused(false): %v paused=%v", err, f.s.WebhooksPaused(f.ctx))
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
