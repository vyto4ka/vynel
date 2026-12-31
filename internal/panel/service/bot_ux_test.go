package service

import (
	"errors"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

const testBotTok = "123456789:AAtesttokentesttokentesttoken"

func bindTestBotAdmin(t *testing.T, f *fixture, id int64, name, username string) {
	t.Helper()
	code, err := f.s.NewBindCode(f.ctx, ActorCLI)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := f.s.BindBotAdmin(f.ctx, code, BotAdmin{ID: id, Name: name, Username: username})
	if err != nil || !ok {
		t.Fatalf("bind admin %d: ok=%v err=%v", id, ok, err)
	}
}

func TestLoginModeAndBotLockoutProtection(t *testing.T) {
	f := newFixture(t)
	webActor := Actor{Kind: "admin", ID: "boss"}
	botActor := Actor{Kind: "bot", ID: "101"}

	// ModeMiniApp requires token, unpaused bot, and at least one bound admin.
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeMiniApp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("miniapp without token: got %v, want ErrInvalid", err)
	}
	if err := f.s.SetBotToken(f.ctx, webActor, testBotTok); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeMiniApp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("miniapp without bound admin: got %v, want ErrInvalid", err)
	}
	bindTestBotAdmin(t, f, 101, "Alice", "alice")
	if err := f.s.SetBotPaused(f.ctx, webActor, true); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeMiniApp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("miniapp while bot paused: got %v, want ErrInvalid", err)
	}
	if err := f.s.SetBotPaused(f.ctx, webActor, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeMiniApp); err != nil {
		t.Fatalf("miniapp with token, unpaused, bound admin: %v", err)
	}

	// In ModeMiniApp, web/bot actors cannot remove the last admin, clear token, or pause bot.
	if err := f.s.RemoveBotAdmin(f.ctx, webActor, 101); !errors.Is(err, ErrInvalid) {
		t.Fatalf("remove last admin in miniapp: got %v, want ErrInvalid", err)
	}
	if err := f.s.SetBotToken(f.ctx, webActor, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("clear token in miniapp: got %v, want ErrInvalid", err)
	}
	if err := f.s.SetBotPaused(f.ctx, botActor, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pause bot in miniapp: got %v, want ErrInvalid", err)
	}

	// Binding a second admin allows removing one of them.
	bindTestBotAdmin(t, f, 202, "Bob", "bob")
	if err := f.s.RemoveBotAdmin(f.ctx, webActor, 202); err != nil {
		t.Fatalf("remove non-last admin: %v", err)
	}

	// In ModeLink, removing the last admin is also blocked for non-CLI actors.
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeLink); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RemoveBotAdmin(f.ctx, webActor, 101); !errors.Is(err, ErrInvalid) {
		t.Fatalf("remove last admin in link mode: got %v, want ErrInvalid", err)
	}

	// CLI and migrate/system bypass guards in ModeMiniApp.
	if err := f.s.SetLoginMode(f.ctx, webActor, ModeMiniApp); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetBotPaused(f.ctx, Actor{Kind: "migrate"}, true); err != nil {
		t.Fatalf("migrate pause bypass: %v", err)
	}
	if err := f.s.SetBotPaused(f.ctx, ActorCLI, false); err != nil {
		t.Fatalf("cli resume: %v", err)
	}
	if err := f.s.RemoveBotAdmin(f.ctx, ActorCLI, 101); err != nil {
		t.Fatalf("cli remove last admin bypass: %v", err)
	}
	if err := f.s.SetBotToken(f.ctx, ActorCLI, ""); err != nil {
		t.Fatalf("cli clear token bypass: %v", err)
	}

	// Even in inconsistent state (miniapp + no token + no admins), reading LoginMode works cleanly.
	if got := f.s.LoginMode(f.ctx); got != ModeMiniApp {
		t.Fatalf("LoginMode after CLI reset: got %q, want %q", got, ModeMiniApp)
	}
}

func TestBotNotificationSettingsDefaultsAndValidation(t *testing.T) {
	f := newFixture(t)

	// Fresh DB without new settings keys keeps full backward-compatible defaults.
	if got := f.s.BotQuietHours(f.ctx); got != "" {
		t.Fatalf("default quietHours = %q, want empty", got)
	}
	if !f.s.BotQuietCritical(f.ctx) {
		t.Fatal("default quietCritical must be true")
	}
	if !f.s.BotNotifyApply(f.ctx) || !f.s.BotNotifyLogin(f.ctx) || !f.s.BotNotifyIPLimit(f.ctx) || !f.s.BotNotifyBilling(f.ctx) || !f.s.BotNotifyIntegrations(f.ctx) {
		t.Fatal("all default alert categories must be true for upgrade compatibility")
	}
	if f.s.BotNotifyLoginSelf(f.ctx) {
		t.Fatal("default notifyLoginSelf must be false")
	}
	if got := f.s.BotLang(f.ctx); got != "ru" {
		t.Fatalf("default botLang = %q, want ru", got)
	}

	// Validation of quiet hours and bot language.
	if v, err := ValidateQuietHours("23:00-08:00"); err != nil || v != "23:00-08:00" {
		t.Fatalf("valid quiet hours: %q %v", v, err)
	}
	if v, err := ValidateQuietHours("off"); err != nil || v != "" {
		t.Fatalf("off quiet hours: %q %v", v, err)
	}
	for _, bad := range []string{"25:00-08:00", "23:00", "10:00-10:00", "abc-def"} {
		if _, err := ValidateQuietHours(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected invalid quiet hours for %q, got %v", bad, err)
		}
	}
	if v, err := ValidateBotLang("EN"); err != nil || v != "en" {
		t.Fatalf("valid botLang: %q %v", v, err)
	}
	if _, err := ValidateBotLang("de"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected invalid botLang for de, got %v", err)
	}
}

func TestWebhookAutoDisableNotifiesRespectingToggle(t *testing.T) {
	f := newFixture(t)
	w, err := f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{
		Name:    "billing-hook",
		URL:     "https://example.com/hook",
		Events:  []string{"*"},
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Fails = webhookOffAfter
	if err := store.UpdateWebhook(f.ctx, f.s.st.DB, w); err != nil {
		t.Fatal(err)
	}

	// With notify_integrations enabled (default), switchOffWebhook emits a notice.
	f.s.switchOffWebhook(f.ctx, w.ID)
	select {
	case n := <-f.s.Notices():
		if n.Kind != "integrations" || n.Text == "" {
			t.Fatalf("unexpected notice: %+v", n)
		}
	default:
		t.Fatal("expected integrations notice on webhook auto-disable")
	}

	// Re-enable webhook, disable notify_integrations -> no notice emitted.
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingBotNotifyIntegrations, "false"); err != nil {
		t.Fatal(err)
	}
	w.Enabled, w.OffReason, w.Fails = true, "", webhookOffAfter
	if err := store.UpdateWebhook(f.ctx, f.s.st.DB, w); err != nil {
		t.Fatal(err)
	}
	f.s.switchOffWebhook(f.ctx, w.ID)
	select {
	case n := <-f.s.Notices():
		t.Fatalf("unexpected notice when notify_integrations=false: %+v", n)
	default:
	}
}

func TestRotateAPITokenAndRetryFailedDeliveries(t *testing.T) {
	f := newFixture(t)
	exp := f.now.Add(10 * 24 * time.Hour)
	tok, oldSecret, err := f.s.CreateAPIToken(f.ctx, ActorCLI, APITokenInput{
		Name:      "crm",
		Scopes:    []string{ScopeUsersRead},
		CIDRs:     []string{"10.0.0.1"},
		RateLimit: 120,
		ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatal(err)
	}

	rotated, newSecret, err := f.s.RotateAPIToken(f.ctx, ActorCLI, tok.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newSecret == oldSecret || rotated.Prefix != newSecret[:len(TokenPrefix)+4] {
		t.Fatalf("rotation did not change secret/prefix: old=%q new=%q prefix=%q", oldSecret, newSecret, rotated.Prefix)
	}
	if rotated.Name != "crm" || rotated.RateLimit != 120 || len(rotated.CIDRs) != 1 {
		t.Fatalf("rotation lost token metadata: %+v", rotated)
	}
	if _, err := f.s.AuthenticateAPIToken(f.ctx, oldSecret, "10.0.0.1"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("old secret must stop working: %v", err)
	}
	if _, err := f.s.AuthenticateAPIToken(f.ctx, newSecret, "10.0.0.1"); err != nil {
		t.Fatalf("new secret must work: %v", err)
	}

	// Revoked token cannot be rotated.
	if err := f.s.RevokeAPIToken(f.ctx, ActorCLI, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.RotateAPIToken(f.ctx, ActorCLI, tok.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rotate revoked token: got %v, want ErrInvalid", err)
	}

	// RetryFailedDeliveries requeues failed non-ping deliveries.
	w, err := f.s.CreateWebhook(f.ctx, ActorCLI, WebhookInput{Name: "h", URL: "https://example.com/h", Events: []string{"*"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		d := &store.Delivery{WebhookID: w.ID, Type: "user.created", Body: `{}`}
		if err := store.AddDelivery(f.ctx, f.s.st.DB, d); err != nil {
			t.Fatal(err)
		}
		d.State, d.Attempts, d.Error = "failed", 8, "boom"
		if err := store.SaveDelivery(f.ctx, f.s.st.DB, d); err != nil {
			t.Fatal(err)
		}
	}
	n, err := f.s.RetryFailedDeliveries(f.ctx, ActorCLI, w.ID, 2)
	if err != nil || n != 2 {
		t.Fatalf("RetryFailedDeliveries(limit=2): n=%d err=%v", n, err)
	}
	ds, err := f.s.WebhookDeliveries(f.ctx, w.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	pending, failed := 0, 0
	for _, d := range ds {
		switch d.State {
		case "pending":
			pending++
		case "failed":
			failed++
		}
	}
	if pending != 2 || failed != 1 {
		t.Fatalf("after requeue: pending=%d failed=%d", pending, failed)
	}
}
