package bot

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestInQuietHours(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	at := func(h, m int) time.Time { return time.Date(2026, 5, 1, h, m, 0, 0, loc) }

	// Overnight window 23:00-08:00.
	if !inQuietHours(at(23, 0), "23:00-08:00", loc) {
		t.Fatal("23:00 should be in 23:00-08:00")
	}
	if !inQuietHours(at(2, 30), "23:00-08:00", loc) {
		t.Fatal("02:30 should be in 23:00-08:00")
	}
	if inQuietHours(at(8, 0), "23:00-08:00", loc) {
		t.Fatal("08:00 should be outside 23:00-08:00")
	}
	if inQuietHours(at(15, 0), "23:00-08:00", loc) {
		t.Fatal("15:00 should be outside 23:00-08:00")
	}

	// Same-day window 01:00-07:00.
	if !inQuietHours(at(4, 15), "01:00-07:00", loc) {
		t.Fatal("04:15 should be in 01:00-07:00")
	}
	if inQuietHours(at(0, 59), "01:00-07:00", loc) {
		t.Fatal("00:59 should be outside 01:00-07:00")
	}
	if inQuietHours(at(23, 30), "", loc) {
		t.Fatal("empty window must be false")
	}
}

func TestBotUXQuietHoursLoginSearchPaginationAndNodes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	// Fixed time: 02:30 UTC (inside quiet hours 23:00-08:00 UTC).
	now := time.Date(2026, 5, 1, 2, 30, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return now })
	defer func() { store.Now = time.Now }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(svc.EnsureDefaults(ctx))
	_ = svc.EnsureWebDefaults(ctx)
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingSubDomain, "nl.example.com"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotTimezone, "UTC"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotQuietHours, "23:00-08:00"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotQuietCritical, "true"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotAlertDelay, "0"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotBackupTime, "off"))
	must(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotSummaryTime, "off"))
	must(svc.SetBotToken(ctx, service.ActorCLI, token))

	// Bind two admins: 101 (Alice @alice) and 202 (Bob @bob).
	for _, a := range []service.BotAdmin{
		{ID: 101, Name: "Alice", Username: "alice"},
		{ID: 202, Name: "Bob", Username: "bob"},
	} {
		code, err := svc.NewBindCode(ctx, service.ActorCLI)
		must(err)
		ok, err := svc.BindBotAdmin(ctx, code, a)
		if err != nil || !ok {
			t.Fatalf("bind %d: %v %v", a.ID, ok, err)
		}
	}

	node, err := svc.EnsureLocalNode(ctx, service.NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com"})
	must(err)

	fake := &fakeTG{t: t}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var connected atomic.Bool
	connected.Store(true)
	b := New(Config{
		Service:   svc,
		DataDir:   t.TempDir(),
		Version:   "test",
		API:       srv.URL,
		Poll:      time.Second,
		Tick:      50 * time.Millisecond,
		Connected: func(int64) bool { return connected.Load() },
		Now:       func() time.Time { return now },
	})
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(5 * time.Second)
	for !b.Status().Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !b.Status().Running {
		t.Fatal("bot did not start")
	}

	// 1. onLogin in ModeLink: self-suppression skips 101, sends to 202 silently (quiet hours),
	// resolves actor label "Alice (@alice)", and does NOT say "смените пароль".
	must(svc.SetLoginMode(ctx, service.ActorCLI, service.ModeLink))
	n := fake.n()
	_, err = svc.StartWebSession(ctx, service.LoginTelegram, "bot:101", "203.0.113.9", "Telegram Android", "", time.Hour)
	must(err)
	c := fake.waitCall(t, n, "login notice to other admin", textHas("sendMessage", "Alice (@alice)"))
	if id, _ := c.Params["chat_id"].(float64); id != 202 {
		t.Fatalf("expected alert to 202, got %v", id)
	}
	if silent, _ := c.Params["disable_notification"].(bool); !silent {
		t.Fatalf("expected silent login alert during quiet hours, params=%+v", c.Params)
	}
	if txt, _ := c.Params["text"].(string); strings.Contains(txt, "смените пароль") {
		t.Fatalf("non-password mode must not mention password change: %q", txt)
	}
	time.Sleep(100 * time.Millisecond)
	for _, call := range fake.since(n) {
		if textHas("sendMessage", "Вход в панель")(call) {
			if id, _ := call.Params["chat_id"].(float64); id == 101 {
				t.Fatalf("self-suppression failed: admin 101 received their own login alert")
			}
		}
	}

	// 2. Critical node alert during quiet hours with quiet_critical=true must NOT be silent,
	// and must contain inline context buttons (including WebApp deep-link).
	n = fake.n()
	connected.Store(false)
	down := fake.waitCall(t, n, "critical node down alert", textHas("sendMessage", "недоступна"))
	if silent, _ := down.Params["disable_notification"].(bool); silent {
		t.Fatalf("critical node alert should buzz when quiet_critical=true")
	}
	if kbStr := fmt.Sprint(down.Params["reply_markup"]); !strings.Contains(kbStr, "#/nodes/") || !strings.Contains(kbStr, "nd:") {
		t.Fatalf("node down alert missing context buttons: %s", kbStr)
	}
	connected.Store(true)
	fake.waitCall(t, n, "node back up", textHas("editMessageText", "снова в строю"))

	// 3. Search pagination (>8 results) + user card Note / Groups / +7d / Telegram ID.
	grp, err := svc.CreateGroup(ctx, service.ActorCLI, "VIP", "")
	must(err)
	var firstUserID int64
	for i := 0; i < 10; i++ {
		var tg *int64
		if i == 0 {
			v := int64(555001)
			tg = &v
		}
		u, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{
			Username:   fmt.Sprintf("alpha%02d", i),
			TelegramID: tg,
		})
		must(err)
		if i == 0 {
			firstUserID = u.ID
		}
	}
	n = fake.n()
	fake.text(101, "/find alpha")
	page1 := fake.waitCall(t, n, "search page 1", textHas("sendMessage", "стр. 1/2"))
	if kbStr := fmt.Sprint(page1.Params["reply_markup"]); !strings.Contains(kbStr, "ul:1") {
		t.Fatalf("search page 1 missing next page button: %s", kbStr)
	}
	n = fake.n()
	fake.press(101, "ul:1")
	page2 := fake.waitCall(t, n, "search page 2", textHas("editMessageText", "стр. 2/2"))
	if kbStr := fmt.Sprint(page2.Params["reply_markup"]); !strings.Contains(kbStr, "ul:0") {
		t.Fatalf("search page 2 missing prev page button: %s", kbStr)
	}

	// Open user card -> Telegram ID shown; toggle group; edit note; extend +7d.
	n = fake.n()
	fake.press(101, "u:"+itoa(firstUserID))
	card := fake.waitCall(t, n, "user card", textHas("editMessageText", "555001"))
	if kbStr := fmt.Sprint(card.Params["reply_markup"]); !strings.Contains(kbStr, "uxd:") || !strings.Contains(kbStr, "ug:") || !strings.Contains(kbStr, "un:") {
		t.Fatalf("user card missing new action buttons: %s", kbStr)
	}
	n = fake.n()
	fake.press(101, fmt.Sprintf("ugt:%d:%d", firstUserID, grp.ID))
	fake.waitCall(t, n, "groups updated", textHas("editMessageText", "Группы"))
	gs, err := svc.UserGroupIDs(ctx, firstUserID)
	must(err)
	if !slices.Contains(gs, grp.ID) {
		t.Fatalf("group toggle add failed: %v (want %d)", gs, grp.ID)
	}
	n = fake.n()
	fake.press(101, fmt.Sprintf("ugt:%d:%d", firstUserID, grp.ID))
	fake.waitCall(t, n, "groups toggled off", textHas("editMessageText", "Группы"))
	gs, err = svc.UserGroupIDs(ctx, firstUserID)
	must(err)
	if slices.Contains(gs, grp.ID) {
		t.Fatalf("group toggle remove failed: %v (must not contain %d)", gs, grp.ID)
	}
	n = fake.n()
	fake.press(101, "un:"+itoa(firstUserID))
	fake.waitCall(t, n, "note prompt", textHas("sendMessage", "новую заметку"))
	n = fake.n()
	fake.text(101, "vip customer")
	fake.waitCall(t, n, "note saved", textHas("sendMessage", "vip customer"))

	// 4. Node card and toggle (with confirmation).
	n = fake.n()
	fake.press(101, "n:"+itoa(node.ID))
	ncard := fake.waitCall(t, n, "node card", textHas("editMessageText", "Нидерланды"))
	if kbStr := fmt.Sprint(ncard.Params["reply_markup"]); !strings.Contains(kbStr, "nd:"+itoa(node.ID)+":0") {
		t.Fatalf("node card missing disable button: %s", kbStr)
	}
	n = fake.n()
	fake.press(101, "nd:"+itoa(node.ID)+":0")
	fake.waitCall(t, n, "node disable confirm", textHas("editMessageText", "Отключить ноду"))
	n = fake.n()
	fake.press(101, "nd!:"+itoa(node.ID)+":0")
	fake.waitCall(t, n, "node disabled", textHas("editMessageText", "выключена"))
	gotNode, err := svc.Node(ctx, node.ID)
	must(err)
	if gotNode.Enabled {
		t.Fatal("node was not disabled via bot")
	}

	// 5. sendLoginLink in ModeMiniApp sends WebApp button instead of error.
	must(svc.SetLoginMode(ctx, service.ActorCLI, service.ModeMiniApp))
	n = fake.n()
	fake.text(101, "/login")
	mini := fake.waitCall(t, n, "miniapp login response", textHas("sendMessage", "Mini App"))
	if kbStr := fmt.Sprint(mini.Params["reply_markup"]); !strings.Contains(kbStr, "web_app") {
		t.Fatalf("miniapp login response missing web_app button: %s", kbStr)
	}

	// 6. /stats sends summary, and SendTestNotification works.
	n = fake.n()
	fake.text(101, "/stats")
	fake.waitCall(t, n, "stats summary", textHas("sendMessage", "Сводка за сутки"))

	n = fake.n()
	must(b.SendTestNotification(ctx))
	fake.waitCall(t, n, "test notification", textHas("sendMessage", "Тестовое уведомление"))

	// 7. Expiring API token warning fires once per day.
	exp := now.Add(3 * 24 * time.Hour)
	_, _, err = svc.CreateAPIToken(ctx, service.ActorCLI, service.APITokenInput{
		Name:      "expiring-billing",
		Scopes:    []string{service.ScopeUsersRead},
		ExpiresAt: &exp,
	})
	must(err)
	n = fake.n()
	b.checkExpiringTokens(ctx)
	tokMsg := fake.waitCall(t, n, "expiring token alert", textHas("sendMessage", "expiring-billing"))
	if silent, _ := tokMsg.Params["disable_notification"].(bool); !silent {
		t.Fatalf("expiring token alert should be silent during quiet hours")
	}
	// Second check same day does not re-send.
	n2 := fake.n()
	b.checkExpiringTokens(ctx)
	for _, call := range fake.since(n2) {
		if textHas("sendMessage", "expiring-billing")(call) {
			t.Fatal("expiring token alert sent twice on the same day")
		}
	}
}
