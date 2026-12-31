package setup

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/backup"
)

func TestShellAnswersAreSafe(t *testing.T) {
	a := &Answers{Mode: "aio", Domain: "nl.example.com", Name: "It's $(rm -rf /) `x`", BotToken: "1:AA'b", MigrateFrom: "vynm1.abc"}
	var buf bytes.Buffer
	if err := a.Shell(&buf); err != nil {
		t.Fatal(err)
	}
	// Source it in bash and read the values back: nothing runs, everything round-trips.
	f := filepath.Join(t.TempDir(), "a.env")
	if err := os.WriteFile(f, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c", `set -eu; source "$1"; printf '%s|%s|%s|%s' "$MODE" "$NAME" "$BOT_TOKEN" "$MIGRATE_FROM"`, "_", f).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "aio|It's $(rm -rf /) `x`|1:AA'b|vynm1.abc" {
		t.Fatalf("round trip: %q", out)
	}
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if !strings.Contains(l, "='") {
			t.Fatalf("unquoted line %q", l)
		}
	}
}

func TestCloudflareAndDomains(t *testing.T) {
	if !IsCloudflare("104.21.5.9") || !IsCloudflare("172.67.1.1") || IsCloudflare("176.125.254.200") {
		t.Fatal("cloudflare ranges")
	}
	if validDomain("https://FI.Kequing.tech/") != nil || validDomain("localhost") == nil {
		t.Fatal("domain check")
	}
	if !isPrivate("10.0.0.5") || !isPrivate("100.64.1.1") || isPrivate("203.0.113.7") {
		t.Fatal("private ranges")
	}
}

func TestStateKeepsAnswersButFlagsWin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	sentinel := path + ".tmp"
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	saveState(path, &state{Answers: Answers{Mode: "aio", Domain: "old.example.com", BotToken: "1:AAx", SubPath: "/sub/", MigrateFrom: "vynm1.saved"}, Security: []string{"port"}})
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file must be root-only: %v %v", fi, err)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
		t.Fatalf("saveState must not touch predictable path.tmp: %q %v", got, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".vynel-state-*.tmp")); len(matches) != 0 {
		t.Fatalf("leftover temp files: %v", matches)
	}
	s := loadState(path)
	if s == nil || s.BotToken != "1:AAx" || len(s.Security) != 1 {
		t.Fatalf("round trip: %+v", s)
	}
	a := &Answers{Domain: "flag.example.com", AdminLogin: "admin"}
	a.restore(&s.Answers, Options{Domain: "flag.example.com"})
	if a.Domain != "flag.example.com" || a.BotToken != "1:AAx" || a.SubPath != "/sub/" || a.AdminLogin != "admin" || a.MigrateFrom != "vynm1.saved" {
		t.Fatalf("restore: %+v", a)
	}
	if loadState(filepath.Join(t.TempDir(), "none")) != nil {
		t.Fatal("missing file")
	}
}

func TestShellStripsLineBreaksAndSubPathRoot(t *testing.T) {
	a := &Answers{Mode: "panel", Domain: "panel.example.com", SubDomain: "sub.example.com", SubPath: "/", Name: "line1\nline2\r\nline3"}
	var buf bytes.Buffer
	if err := a.Shell(&buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 26 {
		t.Fatalf("expected 26 single-line assignments, got %d:\n%s", len(lines), buf.String())
	}
	if cleanSubPath("/") != "/" || cleanSubPath("sub") != "/sub/" || cleanSubPath("") != "" {
		t.Fatalf("cleanSubPath: %q %q %q", cleanSubPath("/"), cleanSubPath("sub"), cleanSubPath(""))
	}
	cache := &dnsCache{m: map[string]dnsEntry{
		"panel.example.com@203.0.113.10": {status: DNSStatus{OK: true, Message: "✓ 203.0.113.10"}},
		"sub.example.com@203.0.113.10":   {status: DNSStatus{OK: true, Message: "✓ 203.0.113.10"}},
	}}
	sum := summary(a, "panel.example.com", true, []string{"firewall"}, cache, func(string) string { return "203.0.113.10" }, nil)
	for _, want := range []string{
		"Домен        panel.example.com",
		"Домен ссылок sub.example.com",
		"Домен панели panel.example.com",
		"Подписки     https://sub.example.com/<токен>",
	} {
		if !strings.Contains(sum, want) {
			t.Fatalf("summary missing %q:\n%s", want, sum)
		}
	}
}

func TestValidSystemHostname(t *testing.T) {
	good := map[string]string{
		"nl.example.com":     "nl.example.com",
		"NL.Example.COM.\n":  "nl.example.com",
		"  node-1.my.org.  ": "node-1.my.org",
	}
	for raw, want := range good {
		got, ok := validSystemHostname(raw)
		if !ok || got != want {
			t.Fatalf("validSystemHostname(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	longLabel := strings.Repeat("a", 64) + ".example.com"
	longHost := strings.Repeat("a.", 128) + "com"
	bad := []string{
		"",
		"ubuntu",
		"localhost",
		"vps.localdomain",
		"server.local",
		"host.internal",
		"box.lan",
		"host.home.arpa",
		"foo.localhost",
		"bad_host.example.com",
		"https://nl.example.com/path",
		"nl.example.com/extra",
		"-bad.example.com",
		"bad-.example.com",
		"a..b.example.com",
		"1.2.3.4",
		"node.example.com..",
		longLabel,
		longHost,
	}
	for _, raw := range bad {
		if got, ok := validSystemHostname(raw); ok {
			t.Fatalf("validSystemHostname(%q) unexpectedly accepted as %q", raw, got)
		}
	}
	if validDomain(longLabel) == nil || validDomain(longHost) == nil {
		t.Fatal("validDomain must reject overlong labels and hostnames")
	}
}

func TestApplyBackupSetupAndSummary(t *testing.T) {
	info := &backup.SetupInfo{
		Meta:        backup.Meta{Users: 7, Nodes: 1, Migration: true},
		Mode:        "aio",
		Domain:      "vpn.example.com",
		SubDomain:   "sub.example.com",
		Email:       "ops@example.com",
		NodeName:    "Нидерланды",
		Country:     "NL",
		AdminLogin:  "chief",
		LoginMode:   "password",
		SubPrefix:   "/custom-sub/",
		WebPath:     "/secret123/",
		HasBot:      true,
		RemoteNodes: 0,
	}
	a := &Answers{PublicIP: "203.0.113.50", Restore: "/root/vynel-migration.tar.gz"}
	applyBackupSetup(a, info)
	if a.Mode != "aio" || a.Domain != "vpn.example.com" || a.SubDomain != "sub.example.com" ||
		a.Email != "ops@example.com" || a.Name != "Нидерланды" || a.Country != "NL" || a.AdminLogin != "chief" {
		t.Fatalf("applyBackupSetup mismatch: %+v", a)
	}
	cache := &dnsCache{m: map[string]dnsEntry{
		"vpn.example.com@203.0.113.50": {status: DNSStatus{OK: true, Message: "✓ 203.0.113.50"}},
		"sub.example.com@203.0.113.50": {status: DNSStatus{OK: true, Message: "✓ 203.0.113.50"}},
	}}
	sum := summary(a, a.Domain, true, []string{"firewall"}, cache, func(string) string { return "203.0.113.50" }, info)
	for _, want := range []string{
		"Подписки     https://sub.example.com/custom-sub/<токен>",
		"путь /secret123/, логин chief, пароль прежний из бэкапа",
		"Бот          из бэкапа",
		"пользователей: 7",
	} {
		if !strings.Contains(sum, want) {
			t.Fatalf("restored summary missing %q:\n%s", want, sum)
		}
	}
}

func TestDNSCacheNegativeTTLAndReset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var calls atomic.Int32
	c := &dnsCache{
		m:      map[string]dnsEntry{},
		negTTL: 5 * time.Second,
		now:    func() time.Time { return now },
		lookup: func(_ context.Context, domain, want string) DNSStatus {
			n := calls.Add(1)
			if n == 1 {
				return DNSStatus{OK: false, Message: "✗ нет A-записи"}
			}
			return DNSStatus{OK: true, Message: "✓ " + domain + " → " + want}
		},
	}

	// First check returns negative and is cached within negTTL.
	st1 := c.status("nl.example.com", "203.0.113.10")
	if st1.OK || calls.Load() != 1 {
		t.Fatalf("first check: st=%+v calls=%d", st1, calls.Load())
	}
	now = now.Add(3 * time.Second)
	st2 := c.status("nl.example.com", "203.0.113.10")
	if st2.OK || calls.Load() != 1 {
		t.Fatalf("negative result should stay cached before TTL: st=%+v calls=%d", st2, calls.Load())
	}

	// After negTTL expires, lookup runs again and sees the newly created A record.
	now = now.Add(3 * time.Second)
	st3 := c.status("nl.example.com", "203.0.113.10")
	if !st3.OK || calls.Load() != 2 {
		t.Fatalf("negative entry should expire after TTL: st=%+v calls=%d", st3, calls.Load())
	}

	// Positive entry stays cached beyond negTTL until reset().
	now = now.Add(time.Minute)
	if st4 := c.status("nl.example.com", "203.0.113.10"); !st4.OK || calls.Load() != 2 {
		t.Fatalf("positive entry should stay cached: st=%+v calls=%d", st4, calls.Load())
	}
	c.reset()
	if st5 := c.status("nl.example.com", "203.0.113.10"); !st5.OK || calls.Load() != 3 {
		t.Fatalf("reset must force a fresh lookup: st=%+v calls=%d", st5, calls.Load())
	}
}

func TestDNSCachePeekNonBlocking(t *testing.T) {
	release := make(chan struct{})
	done := make(chan struct{})
	c := &dnsCache{
		m:        map[string]dnsEntry{},
		pending:  map[string]bool{},
		latest:   map[string]string{},
		negTTL:   5 * time.Second,
		debounce: 0,
		lookup: func(_ context.Context, domain, want string) DNSStatus {
			<-release
			defer close(done)
			return DNSStatus{OK: true, Message: "✓ " + domain + " → " + want}
		},
	}

	start := time.Now()
	msg := c.peek("nl.example.com", "203.0.113.10")
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("peek blocked for %v", time.Since(start))
	}
	if !strings.Contains(msg, "проверка DNS") {
		t.Fatalf("expected pending message, got %q", msg)
	}
	close(release)
	<-done
	// Wait briefly for map update under mutex.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := c.peek("nl.example.com", "203.0.113.10"); strings.HasPrefix(got, "✓") {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("cached result never appeared: %q", c.peek("nl.example.com", "203.0.113.10"))
}

func TestSummaryReportDNSFlagAndMigrateMode(t *testing.T) {
	badCache := &dnsCache{m: map[string]dnsEntry{
		"bad.example.com@203.0.113.10": {status: DNSStatus{OK: false, Message: "✗ нет A-записи"}, checkedAt: time.Now()},
	}}
	a := &Answers{Mode: "aio", PublicIP: "203.0.113.10", Country: "NL"}
	sum, ok := summaryReport(a, "bad.example.com", true, []string{"firewall"}, badCache, func(string) string { return "203.0.113.10" }, nil)
	if ok || !strings.Contains(sum, "✗ нет A-записи") {
		t.Fatalf("expected dnsOK=false on DNS error, got ok=%v:\n%s", ok, sum)
	}

	mig := &Answers{Mode: "migrate", MigrateFrom: "vynm1.supersecrettokenvalue"}
	migSum, migOK := summaryReport(mig, "", false, []string{"firewall"}, newDNSCache(), func(string) string { return "" }, nil)
	if !migOK || !strings.Contains(migSum, "vynm1.") || !strings.Contains(migSum, "переезд") {
		t.Fatalf("unexpected migrate summary (ok=%v):\n%s", migOK, migSum)
	}
}
