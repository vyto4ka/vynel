package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vyto4ka/vynel/internal/migratetoken"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := newRootCommand()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func bootstrapTestPanel(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := runCLI(t, "admin", "--data-dir", dir, "setting", "sub.domain", "sub.example.com"); err != nil {
		t.Fatalf("bootstrap setting: %v (%s)", err, out)
	}
	return dir
}

func TestAdminUserGroupsReadWriteClear(t *testing.T) {
	dir := bootstrapTestPanel(t)
	if out, err := runCLI(t, "admin", "--data-dir", dir, "user", "add", "alice"); err != nil {
		t.Fatalf("user add: %v (%s)", err, out)
	}

	// Without --group or --clear, groups must be printed and NOT erased.
	out, err := runCLI(t, "admin", "--data-dir", dir, "user", "groups", "alice")
	if err != nil {
		t.Fatalf("user groups read: %v (%s)", err, out)
	}
	if !strings.Contains(out, "Основная") {
		t.Fatalf("expected default group Основная in output, got:\n%s", out)
	}

	// Combining --clear and --group must fail.
	if _, err := runCLI(t, "admin", "--data-dir", dir, "user", "groups", "alice", "--clear", "--group", "Основная"); err == nil {
		t.Fatal("combining --clear and --group must fail")
	}

	// --clear removes all groups.
	out, err = runCLI(t, "admin", "--data-dir", dir, "user", "groups", "alice", "--clear")
	if err != nil {
		t.Fatalf("user groups --clear: %v (%s)", err, out)
	}
	if !strings.Contains(out, "groups    (none)") {
		t.Fatalf("expected cleared groups line, got:\n%s", out)
	}
	out, err = runCLI(t, "admin", "--data-dir", dir, "user", "groups", "alice")
	if err != nil || !strings.Contains(out, "no groups") {
		t.Fatalf("expected no groups after --clear, got err=%v out=%q", err, out)
	}

	// --group sets groups back.
	out, err = runCLI(t, "admin", "--data-dir", dir, "user", "groups", "alice", "--group", "Основная")
	if err != nil || !strings.Contains(out, "Основная") {
		t.Fatalf("user groups --group: err=%v out=%q", err, out)
	}
}

func TestAdminUserReissueSubURLAndConfirmations(t *testing.T) {
	dir := bootstrapTestPanel(t)
	if out, err := runCLI(t, "admin", "--data-dir", dir, "user", "add", "bob"); err != nil {
		t.Fatalf("user add: %v (%s)", err, out)
	}

	out, err := runCLI(t, "admin", "--data-dir", dir, "user", "reissue", "bob")
	if err != nil {
		t.Fatalf("user reissue: %v (%s)", err, out)
	}
	if !strings.Contains(out, "sub url   https://sub.example.com/") {
		t.Fatalf("expected full sub url on reissue, got:\n%s", out)
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "user", "rm", "bob")
	if err != nil {
		t.Fatalf("user rm: %v (%s)", err, out)
	}
	if !strings.Contains(out, "deleted user bob") {
		t.Fatalf("expected confirmation on user rm, got: %q", out)
	}
}

func TestAdminNodeShowEnableDisableAndReadableLists(t *testing.T) {
	dir := bootstrapTestPanel(t)
	if out, err := runCLI(t, "admin", "--data-dir", dir, "setting", "gateway.addr", "203.0.113.10:9443"); err != nil {
		t.Fatalf("set gateway.addr: %v (%s)", err, out)
	}
	if out, err := runCLI(t, "admin", "--data-dir", dir, "setting", "gateway.sni", "panel.example.com"); err != nil {
		t.Fatalf("set gateway.sni: %v (%s)", err, out)
	}
	if out, err := runCLI(t, "admin", "--data-dir", dir, "node", "add", "--code", "NL", "--name", "Нидерланды", "--country", "NL", "--domain", "nl.example.com"); err != nil {
		t.Fatalf("node add: %v (%s)", err, out)
	}

	out, err := runCLI(t, "admin", "--data-dir", dir, "node", "show", "NL")
	if err != nil {
		t.Fatalf("node show: %v (%s)", err, out)
	}
	for _, want := range []string{"node      NL", "domain    nl.example.com", "enabled   true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("node show missing %q:\n%s", want, out)
		}
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "node", "disable", "NL")
	if err != nil || !strings.Contains(out, "node NL disabled") {
		t.Fatalf("node disable: err=%v out=%q", err, out)
	}
	out, err = runCLI(t, "admin", "--data-dir", dir, "node", "show", "NL")
	if err != nil || !strings.Contains(out, "enabled   false") {
		t.Fatalf("node show after disable: err=%v out=%q", err, out)
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "node", "enable", "NL")
	if err != nil || !strings.Contains(out, "node NL enabled") {
		t.Fatalf("node enable: err=%v out=%q", err, out)
	}

	// Readable profile, group, and template lists.
	if out, err := runCLI(t, "admin", "--data-dir", dir, "profile", "add", "--name", "Reality"); err != nil {
		t.Fatalf("profile add: %v (%s)", err, out)
	}
	if out, err := runCLI(t, "admin", "--data-dir", dir, "group", "grant", "Основная", "node", "NL"); err != nil {
		t.Fatalf("group grant node: %v (%s)", err, out)
	}
	out, err = runCLI(t, "admin", "--data-dir", dir, "group", "list")
	if err != nil {
		t.Fatalf("group list: %v (%s)", err, out)
	}
	if !strings.Contains(out, "profile:Reality") || !strings.Contains(out, "node:NL") {
		t.Fatalf("group list should render human-readable names, got:\n%s", out)
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "template", "list")
	if err != nil {
		t.Fatalf("template list: %v (%s)", err, out)
	}
	if !strings.Contains(out, "Основная") || strings.Contains(out, "[1]") {
		t.Fatalf("template list should show group names, got:\n%s", out)
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "profile", "list")
	if err != nil {
		t.Fatalf("profile list: %v (%s)", err, out)
	}
	if strings.Contains(out, "map[") {
		t.Fatalf("profile list should not print raw Go map, got:\n%s", out)
	}

	out, err = runCLI(t, "admin", "--data-dir", dir, "node", "rm", "NL")
	if err != nil || !strings.Contains(out, "deleted node NL") {
		t.Fatalf("node rm: err=%v out=%q", err, out)
	}
}

func TestAdminBotCodeLinkWebSessionPathsAndInstallCmd(t *testing.T) {
	dir := bootstrapTestPanel(t)
	prevFetch := fetchBotUsername
	fetchBotUsername = func(context.Context, string) string { return "my_vynel_bot" }
	t.Cleanup(func() { fetchBotUsername = prevFetch })

	out, err := runCLI(t, "admin", "--data-dir", dir, "bot", "code")
	if err != nil {
		t.Fatalf("bot code: %v (%s)", err, out)
	}
	if !strings.Contains(out, "/start ") || !strings.Contains(out, "https://t.me/my_vynel_bot?start=") {
		t.Fatalf("bot code should include t.me deep link, got:\n%s", out)
	}

	// admin web with SessionPaths must not print a fixed url.
	ctx := t.Context()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := service.New(st)
	if err := s.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLoginMode(ctx, service.ActorCLI, service.ModeLink); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPaths(ctx, service.ActorCLI, true); err != nil {
		t.Fatal(err)
	}
	var webBuf bytes.Buffer
	if err := printWeb(ctx, &webBuf, s, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(webBuf.String(), "url      ") {
		t.Fatalf("printWeb must omit fixed url when SessionPaths is enabled:\n%s", webBuf.String())
	}

	// vynel install prints current installer command.
	out, err = runCLI(t, "install")
	if err != nil {
		t.Fatalf("install cmd: %v (%s)", err, out)
	}
	if !strings.Contains(out, "bash <(curl -fsSL") || strings.Contains(out, "stage 9") {
		t.Fatalf("unexpected install output:\n%s", out)
	}
}

func TestMigratePullAutoFilename(t *testing.T) {
	prevNow := migrateNow
	migrateNow = func() time.Time { return time.Date(2026, 12, 31, 10, 20, 30, 0, time.UTC) }
	t.Cleanup(func() { migrateNow = prevNow })

	if got := defaultMigrationOutPath(); got != "vynel-migration-20261231-102030.tar.gz" {
		t.Fatalf("defaultMigrationOutPath = %q", got)
	}

	tok := (migratetoken.Token{
		URL:    "https://127.0.0.1:1/secret/",
		Secret: "abcdefghijklmnopqrstuvwxyz012345",
	}).Encode()
	out, err := runCLI(t, "migrate", "pull", tok)
	if err == nil {
		t.Fatal("expected network error against closed local port")
	}
	if strings.Contains(err.Error(), "--out is required") || strings.Contains(out, "--out is required") {
		t.Fatalf("migrate pull should auto-generate filename instead of requiring --out: err=%v out=%q", err, out)
	}
}

func TestMenuScreenSearchAndInlineToggle(t *testing.T) {
	items := make([]menuItem, 0, 12)
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta", "iota", "kappa", "lambda", "mu"} {
		items = append(items, menuItem{menuText{title: name, description: "item " + name}, name})
	}
	s := &menuScreen{title: "Items", description: "Pick one", items: items, width: 90, height: 24}
	if !strings.Contains(s.View(), "/ — поиск") {
		t.Fatalf("expected search hint when len(items) > 10:\n%s", s.View())
	}

	// Start incremental search with '/'.
	s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if !s.searching {
		t.Fatal("expected searching=true after '/'")
	}
	s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("lamb")})
	vis := s.filtered()
	if len(vis) != 1 || vis[0].value != "lambda" {
		t.Fatalf("filtered items = %+v, want [lambda]", vis)
	}
	s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if s.result != "lambda" {
		t.Fatalf("Enter during search selected %q, want lambda", s.result)
	}

	// Esc clears active search without leaving screen.
	s2 := &menuScreen{title: "Items", description: "Pick one", items: items, width: 90, height: 24}
	s2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	s2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("beta")})
	s2.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if s2.searching || s2.query != "" || s2.back {
		t.Fatalf("Esc in search should only reset search: searching=%v query=%q back=%v", s2.searching, s2.query, s2.back)
	}

	// Space toggles toggleable item inline.
	s3 := &menuScreen{
		title:      "Flags",
		items:      []menuItem{{menuText{title: "Продолжить"}, ":continue"}, {menuText{title: "UUID"}, "uuid"}},
		toggleable: map[string]bool{"uuid": true},
		cursor:     1,
		width:      90,
		height:     24,
	}
	s3.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !s3.toggled || s3.result != "uuid" {
		t.Fatalf("Space on toggleable item: toggled=%v result=%q", s3.toggled, s3.result)
	}
}

func TestMenuFlagsInlineToggleAndInitialCursor(t *testing.T) {
	m := logicMenu(t)
	cmd := menuTestCommand(t, m.root, "admin user reissue")
	step := 0
	m.selectToggle = func(_ string, _ string, _ []menuItem, _ string, toggleable map[string]bool) (string, bool, error) {
		if !toggleable["uuid"] {
			t.Fatal("boolean flag uuid must be marked toggleable")
		}
		step++
		if step == 1 {
			return "uuid", true, nil // Space inline toggle without opening 4-item subscreen
		}
		return ":continue", false, nil
	}
	flags, err := m.flags(cmd)
	if err != nil || !slices.Contains(flags, "--uuid=true") {
		t.Fatalf("inline flag toggle failed: flags=%v err=%v", flags, err)
	}

	// Scope inline toggle.
	step = 0
	m.selectToggle = func(_ string, _ string, _ []menuItem, _ string, toggleable map[string]bool) (string, bool, error) {
		if !toggleable["users:read"] {
			t.Fatal("scope users:read must be toggleable")
		}
		step++
		if step == 1 {
			return "users:read", true, nil
		}
		return ":done", false, nil
	}
	scopes, err := m.scopeValues("")
	if err != nil || scopes != "users:read" {
		t.Fatalf("scope inline toggle failed: scopes=%q err=%v", scopes, err)
	}

	// Initial cursor for admin user extend and admin node apply.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"admin user extend", "months"},
		{"admin node apply", "template"},
	} {
		var gotSelected string
		m.selectToggle = func(_ string, _ string, _ []menuItem, selected string, _ map[string]bool) (string, bool, error) {
			gotSelected = selected
			return ":back", false, nil
		}
		_, _ = m.flags(menuTestCommand(t, m.root, tc.path))
		if gotSelected != tc.want {
			t.Errorf("%s initial cursor = %q, want %q", tc.path, gotSelected, tc.want)
		}
	}

	if got := flagChoices("mode"); !slices.Equal(got, []string{"skip", "upsert", "rename"}) {
		t.Fatalf("flagChoices(mode) = %v", got)
	}
}

func TestMenuOutputOSC52WrapAndHorizontalScroll(t *testing.T) {
	t.Setenv("TMUX", "")
	var out bytes.Buffer
	p := &menuOutput{title: "Table", body: "0123456789abcdefghijklmnopqrstuvwxyz", width: 20, height: 10, out: &out}

	// 'c' emits OSC 52 sequence.
	p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	wantSeq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(p.body)) + "\x07"
	if !p.copied || out.String() != wantSeq {
		t.Fatalf("OSC 52 copy: copied=%v out=%q want=%q", p.copied, out.String(), wantSeq)
	}

	// 'w' disables wrap, 'l' scrolls right, 'h' scrolls back.
	p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !p.noWrap || len(p.lines()) != 1 {
		t.Fatalf("expected single unwrapped line, noWrap=%v lines=%v", p.noWrap, p.lines())
	}
	p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if p.xOffset != 8 || !strings.HasPrefix(p.lines()[0], "89ab") {
		t.Fatalf("horizontal scroll right failed: xOffset=%d line=%q", p.xOffset, p.lines()[0])
	}
	p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	if p.xOffset != 0 || !strings.HasPrefix(p.lines()[0], "0123") {
		t.Fatalf("horizontal scroll left failed: xOffset=%d line=%q", p.xOffset, p.lines()[0])
	}
}

func TestMenuHidesStandaloneNodeCommandsOnAIOHost(t *testing.T) {
	m := logicMenu(t)
	if err := os.MkdirAll(filepath.Join(m.panelDir, "node"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.panelDir, "panel.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.selectItem = func(_ string, _ string, items []menuItem, _ string) (string, error) {
		for _, forbidden := range []string{"join", "run"} {
			if slices.ContainsFunc(items, func(it menuItem) bool { return it.value == forbidden }) {
				t.Fatalf("aio host node menu exposed standalone command %q", forbidden)
			}
		}
		if !slices.ContainsFunc(items, func(it menuItem) bool { return it.value == "diag" }) {
			t.Fatal("aio host node menu must keep diag")
		}
		return ":back", nil
	}
	if err := m.browse(menuTestCommand(t, m.root, "node")); err != nil {
		t.Fatal(err)
	}
}
