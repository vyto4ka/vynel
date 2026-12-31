package webapi

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestSubscriptionResetScopes(t *testing.T) {
	c, _, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}

	// Save custom heading + custom app list.
	putBody := `{"page":{"heading":"CustomBrand","theme":"light","accent":"#ff5fa2","showQr":true,"showTraffic":true,"apps":[{"id":"custom","name":"CustomApp","link":"custom://add/{url}","platforms":["ios"],"enabled":true}]}}`
	if w := c.do("PUT", "/api/subscription", putBody, true); w.Code != 200 {
		t.Fatalf("save custom page: %d %s", w.Code, w.Body.String())
	}

	// scope=page resets look/heading to defaults while keeping custom apps.
	w := c.do("POST", "/api/subscription/reset", `{"part":"page","scope":"page"}`, true)
	if w.Code != 200 {
		t.Fatalf("reset scope=page: %d %s", w.Code, w.Body.String())
	}
	var cfg struct {
		Page struct {
			Heading string `json:"heading"`
			Theme   string `json:"theme"`
			Apps    []struct {
				ID string `json:"id"`
			} `json:"apps"`
		} `json:"page"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Page.Heading != "" || cfg.Page.Theme != "dark" {
		t.Fatalf("scope=page did not reset heading/theme: %+v", cfg.Page)
	}
	foundCustom := false
	for _, a := range cfg.Page.Apps {
		if a.ID == "custom" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatal("scope=page wiped custom app")
	}

	// Save custom heading again, then reset only apps via query ?scope=apps.
	if w := c.do("PUT", "/api/subscription", putBody, true); w.Code != 200 {
		t.Fatalf("re-save: %d", w.Code)
	}
	w = c.do("POST", "/api/subscription/reset?scope=apps", `{"part":"page"}`, true)
	if w.Code != 200 {
		t.Fatalf("reset scope=apps: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Page.Heading != "CustomBrand" || cfg.Page.Theme != "light" {
		t.Fatalf("scope=apps wiped heading/theme: %+v", cfg.Page)
	}
	for _, a := range cfg.Page.Apps {
		if a.ID == "custom" {
			t.Fatal("scope=apps did not restore default apps")
		}
	}

	// Invalid scope returns 400.
	if w := c.do("POST", "/api/subscription/reset", `{"part":"page","scope":"bogus"}`, true); w.Code != 400 {
		t.Fatalf("invalid scope got %d, want 400", w.Code)
	}
}

func TestSubscriptionPreviewStatesDemoDataAndDraftHexTolerance(t *testing.T) {
	c, _, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}

	// Demo user (no real users in DB) gets 14-day demo chart and demo devices.
	w := c.do("GET", "/api/subscription/preview?lang=ru", "", false)
	if w.Code != 200 {
		t.Fatalf("preview demo: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{`id="chart-bars"`, "iPhone 16 Pro", "Work Laptop", "Happ", "KeqDroid"} {
		if !strings.Contains(body, want) {
			t.Fatalf("demo preview missing %q", want)
		}
	}

	// ?state=expired renders inactive banner and dimmed app section.
	w = c.do("GET", "/api/subscription/preview?state=expired&lang=en", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Subscription expired") || !strings.Contains(w.Body.String(), "is-inactive") {
		t.Fatalf("expired preview failed: %d", w.Code)
	}

	// ?state=limited translates status to "traffic limit" in EN.
	w = c.do("GET", "/api/subscription/preview?state=limited&lang=en", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "traffic limit") || !strings.Contains(w.Body.String(), "Traffic limit reached") {
		t.Fatalf("limited EN preview failed: %d", w.Code)
	}

	// ?state=hwid_full shows top HWID warning banner with #sec-devices anchor.
	w = c.do("GET", "/api/subscription/preview?state=hwid_full&lang=ru", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="hwid-full-banner"`) || !strings.Contains(w.Body.String(), `href="#sec-devices"`) {
		t.Fatalf("hwid_full preview failed: %d", w.Code)
	}

	// Intermediate invalid HEX accent in draft preview must NOT return 400 (falls back to default accent).
	draftJSON := `{"page":{"heading":"DraftTest","theme":"dark","accent":"#39c","showQr":true,"showTraffic":true,"apps":[{"id":"happ","name":"Happ","link":"happ://add/{url}","platforms":["ios"],"enabled":true}]}}`
	draft := base64.RawURLEncoding.EncodeToString([]byte(draftJSON))
	w = c.do("GET", "/api/subscription/preview?draft="+draft, "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "DraftTest") || !strings.Contains(w.Body.String(), "--accent:#39c5bb") {
		t.Fatalf("draft invalid hex preview failed: %d %.200s", w.Code, w.Body.String())
	}

	// PUT /api/subscription must still strictly reject invalid HEX with 400.
	if w := c.do("PUT", "/api/subscription", draftJSON, true); w.Code != 400 {
		t.Fatalf("PUT accepted invalid hex accent: %d", w.Code)
	}
}

func TestSubscriptionTestAppLinksIncludesAllEnabledApps(t *testing.T) {
	c, _, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}

	w := c.do("POST", "/api/subscription/test", `{"userAgent":"Happ/4.8.0"}`, true)
	if w.Code != 200 {
		t.Fatalf("subTest: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		AppLinks []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"appLinks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, item := range resp.AppLinks {
		got[item.Name] = item.Value
	}
	for _, wantName := range []string{"KeqDroid", "Happ", "v2RayTun", "Hiddify", "Streisand", "Clash / Mihomo", "v2rayNG"} {
		if got[wantName] == "" {
			t.Fatalf("subTest appLinks missing enabled app %q: %+v", wantName, resp.AppLinks)
		}
	}
	if got["v2rayN"] != "" {
		t.Fatalf("subTest appLinks should not include copy-only/disabled v2rayN: %+v", resp.AppLinks)
	}
}
