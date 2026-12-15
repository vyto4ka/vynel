package service

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestExternalAdminPasswordChange(t *testing.T) {
	f := newFixture(t)
	cli := New(f.s.Store())
	must0(t, f.s.EnsureWebDefaults(f.ctx))
	must0(t, cli.SetAdminPassword(f.ctx, ActorCLI, "admin", "initial-pass"))
	must0(t, f.s.CheckAdmin(f.ctx, "admin", "initial-pass"))
	old := must(f.s.SessionKey(f.ctx))
	must0(t, cli.SetAdminPassword(f.ctx, ActorCLI, "admin", "updated-pass"))
	if err := f.s.CheckAdmin(f.ctx, "admin", "initial-pass"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("previous password still accepted: %v", err)
	}
	if string(old) == string(must(f.s.SessionKey(f.ctx))) {
		t.Fatal("previous session key still accepted")
	}
	must0(t, f.s.CheckAdmin(f.ctx, "admin", "updated-pass"))
}

func TestAdminPasswordLengthBounds(t *testing.T) {
	f := newFixture(t)

	// Legacy bcrypt hash stored directly in settings keeps signing in.
	legacyHash, err := bcrypt.GenerateFromPassword([]byte("legacy-secret-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(f.ctx, f.s.st.DB, SettingWebLogin, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(f.ctx, f.s.st.DB, settingWebPassword, string(legacyHash)); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CheckAdmin(f.ctx, "admin", "legacy-secret-123"); err != nil {
		t.Fatalf("legacy hash rejected: %v", err)
	}

	// 73 bytes -> localized ErrInvalid (400 Bad Request in webapi, not 500).
	pw73 := strings.Repeat("a", 73)
	err = f.s.SetAdminPassword(f.ctx, ActorCLI, "admin", pw73)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("73-byte password: got %v, want ErrInvalid", err)
	}
	var loc i18n.Localizer
	if !errors.As(err, &loc) || !strings.Contains(loc.Localize("en"), "72 bytes") {
		t.Fatalf("73-byte error did not localize to English: %v", err)
	}

	// Multi-byte password under 8 runes (7 Cyrillic chars = 14 bytes) -> ErrInvalid.
	if err := f.s.SetAdminPassword(f.ctx, ActorCLI, "admin", "пароль1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("7-rune Cyrillic password accepted: %v", err)
	}

	// 72 bytes -> accepted and signs in cleanly.
	pw72 := strings.Repeat("b", 72)
	if err := f.s.SetAdminPassword(f.ctx, ActorCLI, "admin", pw72); err != nil {
		t.Fatalf("72-byte password rejected: %v", err)
	}
	if err := f.s.CheckAdmin(f.ctx, "admin", pw72); err != nil {
		t.Fatalf("72-byte password sign-in failed: %v", err)
	}
}
