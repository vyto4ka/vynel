package webapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestWebAPIUXWave1B(t *testing.T) {
	c, svc, pw := newServer(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	svc.SetClock(func() time.Time { return now })
	defer func() { store.Now = time.Now }()

	// Bind Telegram admin 4242 ("Ivan" / "ivan_adm") and sign in via Mini App.
	if err := svc.SetBotToken(ctx, service.ActorCLI, testBotToken); err != nil {
		t.Fatal(err)
	}
	code, err := svc.NewBindCode(ctx, service.ActorCLI)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.BindBotAdmin(ctx, code, service.BotAdmin{ID: 4242, Name: "Ivan", Username: "ivan_adm"}); !ok || err != nil {
		t.Fatalf("bind: ok=%v err=%v", ok, err)
	}

	// Sign in via Telegram Mini App on client tg.
	tg := &client{t: t, srv: c.srv, base: c.base}
	body, _ := json.Marshal(map[string]string{"initData": initData(testBotToken, 4242, now)})
	if w := tg.do("POST", "/api/login/telegram", string(body), true); w.Code != 200 {
		t.Fatalf("telegram login: %d %s", w.Code, w.Body.String())
	}

	// GET /api/session returns loginMode.
	w := tg.do("GET", "/api/session", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"loginMode":"password"`) {
		t.Fatalf("session loginMode: %d %s", w.Code, w.Body.String())
	}

	// GET /api/sessions includes actorLabel for Telegram session.
	w = tg.do("GET", "/api/sessions", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"actorLabel":"Ivan (@ivan_adm)"`) {
		t.Fatalf("sessions actorLabel: %d %s", w.Code, w.Body.String())
	}

	// Action performed by Telegram session is attributed to actor="bot", actorId="4242" in audit log.
	w = tg.do("POST", "/api/users", `{"username":"tg_created","telegramId":990011}`, true)
	if w.Code != 200 {
		t.Fatalf("create user as telegram admin: %d %s", w.Code, w.Body.String())
	}
	var created User
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.TelegramID == nil || *created.TelegramID != 990011 {
		t.Fatalf("userDTO telegramId: %+v", created)
	}

	// PUT /api/users/{id} updates and clears telegramId (0 and null).
	if w := tg.do("PUT", "/api/users/"+itoa(created.ID), `{"telegramId":990022}`, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"telegramId":990022`) {
		t.Fatalf("PUT telegramId set: %d %s", w.Code, w.Body.String())
	}
	if w := tg.do("PUT", "/api/users/"+itoa(created.ID), `{"telegramId":0}`, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"telegramId":null`) {
		t.Fatalf("PUT telegramId clear with 0: %d %s", w.Code, w.Body.String())
	}
	if w := tg.do("PATCH", "/api/users/"+itoa(created.ID), `{"telegramId":990033}`, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"telegramId":990033`) {
		t.Fatalf("PATCH telegramId set: %d %s", w.Code, w.Body.String())
	}
	if w := tg.do("PATCH", "/api/users/"+itoa(created.ID), `{"telegramId":null}`, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"telegramId":null`) {
		t.Fatalf("PATCH telegramId clear with null: %d %s", w.Code, w.Body.String())
	}

	// GET /api/audit: filtered by actor=bot & action=user.create, with actorLabel, X-Total-Count, and paged mode.
	w = tg.do("GET", "/api/audit?actor=bot&action=user.create&q=tg_created", "", false)
	if w.Code != 200 {
		t.Fatalf("audit filter: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Total-Count") != "1" {
		t.Fatalf("X-Total-Count = %q, want 1", w.Header().Get("X-Total-Count"))
	}
	var auditRows []map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &auditRows)
	if len(auditRows) != 1 || auditRows[0]["actor"] != "bot" || auditRows[0]["actorId"] != "4242" || auditRows[0]["actorLabel"] != "Ivan (@ivan_adm)" {
		t.Fatalf("audit attribution mismatch: %+v", auditRows)
	}

	w = tg.do("GET", "/api/audit?paged=1&limit=1&offset=0", "", false)
	var pagedAudit struct {
		Items   []map[string]any `json:"items"`
		Total   int              `json:"total"`
		HasMore bool             `json:"hasMore"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pagedAudit)
	if w.Code != 200 || len(pagedAudit.Items) != 1 || pagedAudit.Total < 2 || !pagedAudit.HasMore {
		t.Fatalf("paged audit: %d %+v", w.Code, pagedAudit)
	}

	// Password session still attributes to actor="admin".
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatalf("password login: %d", w.Code)
	}
	if w := c.do("POST", "/api/users", `{"username":"pw_created"}`, true); w.Code != 200 {
		t.Fatalf("create user as password admin: %d %s", w.Code, w.Body.String())
	}
	w = c.do("GET", "/api/audit?actor=admin&q=pw_created", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"actor":"admin"`) || !strings.Contains(w.Body.String(), `"actorId":"boss"`) {
		t.Fatalf("password session audit: %d %s", w.Code, w.Body.String())
	}

	// GET/PUT /api/bot new settings round-trip and validation.
	w = c.do("PUT", "/api/bot", `{"quietHours":"23:00-08:00","quietCritical":false,"notifyApply":false,"notifyLoginSelf":true,"notifyIntegrations":false,"botLang":"en"}`, true)
	if w.Code != 200 {
		t.Fatalf("PUT /api/bot: %d %s", w.Code, w.Body.String())
	}
	for _, want := range []string{
		`"quietHours":"23:00-08:00"`, `"quietCritical":false`, `"notifyApply":false`,
		`"notifyLogin":true`, `"notifyLoginSelf":true`, `"notifyIpLimit":true`,
		`"notifyBilling":true`, `"notifyIntegrations":false`, `"botLang":"en"`,
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("PUT /api/bot response missing %s: %s", want, w.Body.String())
		}
	}
	if w := c.do("PUT", "/api/bot", `{"quietHours":"bad"}`, true); w.Code != 400 {
		t.Fatalf("invalid quietHours: %d", w.Code)
	}
	if w := c.do("PUT", "/api/bot", `{"botLang":"fr"}`, true); w.Code != 400 {
		t.Fatalf("invalid botLang: %d", w.Code)
	}
	// POST /api/bot/test returns 400 when bot is nil/not running.
	if w := c.do("POST", "/api/bot/test", "{}", true); w.Code != 400 {
		t.Fatalf("bot test without running bot: %d %s", w.Code, w.Body.String())
	}

	// GET /api/users?online=1&expiring=7 filters.
	expSoon := now.Add(3 * 24 * time.Hour)
	expLater := now.Add(20 * 24 * time.Hour)
	uSoon, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "soon_online", ExpireAt: &expSoon})
	if err != nil {
		t.Fatal(err)
	}
	uLater, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "later_offline", ExpireAt: &expLater})
	if err != nil {
		t.Fatal(err)
	}
	// Mark uSoon as online right now.
	if _, err := svc.Store().DB.ExecContext(ctx, `UPDATE users SET online_at=? WHERE id=?`, now.Unix(), uSoon.ID); err != nil {
		t.Fatal(err)
	}
	w = c.do("GET", "/api/users?online=1&expiring=7", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"soon_online"`) || strings.Contains(w.Body.String(), `"later_offline"`) {
		t.Fatalf("users online+expiring filter: %d %s", w.Code, w.Body.String())
	}

	// DELETE /api/users/{id}/devices unbinds all devices at once.
	for i := 0; i < 2; i++ {
		if err := store.AddDevice(ctx, svc.Store().DB, &store.Device{
			UserID: uSoon.ID, HWID: fmt.Sprintf("hw-%d", i), FirstSeen: now.Unix(), LastSeen: now.Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	w = c.do("DELETE", "/api/users/"+itoa(uSoon.ID)+"/devices", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":2`) {
		t.Fatalf("delete all devices: %d %s", w.Code, w.Body.String())
	}
	if ds, err := svc.Devices(ctx, uSoon.ID); err != nil || len(ds) != 0 {
		t.Fatalf("devices left after clear: %v %d", err, len(ds))
	}

	// POST /api/users/bulk: removeGroup and applyTemplate.
	g1, err := svc.CreateGroup(ctx, service.ActorCLI, "G1", "")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := svc.CreateGroup(ctx, service.ActorCLI, "G2", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetUserGroups(ctx, service.ActorCLI, uSoon.ID, []int64{g1.ID, g2.ID}); err != nil {
		t.Fatal(err)
	}
	w = c.do("POST", "/api/users/bulk", fmt.Sprintf(`{"ids":[%d],"action":"removeGroup","groupId":%d}`, uSoon.ID, g1.ID), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"done":1`) {
		t.Fatalf("bulk removeGroup: %d %s", w.Code, w.Body.String())
	}
	if gs, _ := svc.UserGroupIDs(ctx, uSoon.ID); len(gs) != 1 || gs[0] != g2.ID {
		t.Fatalf("groups after removeGroup: %v", gs)
	}

	limBytes := int64(50) << 30
	hwidLim := int64(3)
	tpl, err := svc.CreateUserTemplate(ctx, service.ActorCLI, service.UserTemplateInput{
		Name:              "Pro",
		ExpireDays:        14,
		TrafficLimitBytes: &limBytes,
		ResetStrategy:     "month",
		HWIDLimit:         &hwidLim,
		GroupIDs:          []int64{g1.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	w = c.do("POST", "/api/users/bulk", fmt.Sprintf(`{"ids":[%d,%d],"action":"applyTemplate","templateId":%d,"applyExpiry":true}`, uSoon.ID, uLater.ID, tpl.ID), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"done":2`) {
		t.Fatalf("bulk applyTemplate: %d %s", w.Code, w.Body.String())
	}
	uReloaded, err := svc.User(ctx, uLater.ID)
	if err != nil {
		t.Fatal(err)
	}
	if uReloaded.TrafficLimitBytes == nil || *uReloaded.TrafficLimitBytes != limBytes || uReloaded.ResetStrategy != "month" || uReloaded.HWIDLimit == nil || *uReloaded.HWIDLimit != 3 {
		t.Fatalf("template not applied: %+v", uReloaded)
	}
	if gs, _ := svc.UserGroupIDs(ctx, uLater.ID); len(gs) != 1 || gs[0] != g1.ID {
		t.Fatalf("template groups not applied: %v", gs)
	}

	// POST /api/tokens/{id}/rotate & /api/integrations/tokens/{id}/rotate.
	w = c.do("POST", "/api/integrations/tokens", `{"name":"rot-test","scopes":["users:read"]}`, true)
	var made struct {
		Token  tokenDTO `json:"token"`
		Secret string   `json:"secret"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	w = c.do("POST", "/api/tokens/"+itoa(made.Token.ID)+"/rotate", "{}", true)
	if w.Code != 200 {
		t.Fatalf("rotate token: %d %s", w.Code, w.Body.String())
	}
	var rotated struct {
		Token  tokenDTO `json:"token"`
		Secret string   `json:"secret"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &rotated)
	if rotated.Secret == "" || rotated.Secret == made.Secret {
		t.Fatalf("rotate did not return new secret: %+v", rotated)
	}
	if w := apiCall(t, c, made.Secret, "GET", "/users", ""); w.Code != 401 {
		t.Fatalf("old secret still worked: %d", w.Code)
	}
	if w := apiCall(t, c, rotated.Secret, "GET", "/users", ""); w.Code != 200 {
		t.Fatalf("new secret failed: %d %s", w.Code, w.Body.String())
	}

	// POST /api/webhooks/{id}/retry-failed.
	w = c.do("POST", "/api/integrations/webhooks", `{"name":"hook","url":"https://example.com/hook","events":["*"],"enabled":true}`, true)
	var hook webhookDTO
	_ = json.Unmarshal(w.Body.Bytes(), &hook)
	d := &store.Delivery{WebhookID: hook.ID, Type: "user.created", Body: `{}`}
	if err := store.AddDelivery(ctx, svc.Store().DB, d); err != nil {
		t.Fatal(err)
	}
	d.State, d.Attempts, d.Error = "failed", 8, "timeout"
	if err := store.SaveDelivery(ctx, svc.Store().DB, d); err != nil {
		t.Fatal(err)
	}
	w = c.do("POST", "/api/webhooks/"+itoa(hook.ID)+"/retry-failed", "{}", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"requeued":1`) {
		t.Fatalf("retry-failed: %d %s", w.Code, w.Body.String())
	}
}
