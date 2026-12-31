package subscription

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestUAMatrixAndBrowserClientTypePrecedence(t *testing.T) {
	def := service.DefaultSubRules()

	cases := []struct {
		name       string
		ua         string
		accept     string
		explicit   string
		clientType string
		want       Format
	}{
		// All standard VPN clients with auto clientType.
		{name: "KeqDroid", ua: "keqdroid/0.35.0", want: FormatBase64},
		{name: "keqwrt", ua: "keqwrt/0.2.2 (Xray)", want: FormatBase64},
		{name: "Happ", ua: "Happ/4.8.0", want: FormatHapp},
		{name: "Karing", ua: "karing/1.2.26 android", want: FormatKaring},
		{name: "ClashVerge", ua: "clash-verge/v2.2.3", want: FormatMihomo},
		{name: "FlClash", ua: "FlClash/0.8.7", want: FormatMihomo},
		{name: "Stash", ua: "Stash/2.6.0", want: FormatMihomo},
		{name: "SingBoxSFA", ua: "SFA/1.12.0", want: FormatSingBox},
		{name: "v2RayTun", ua: "v2RayTun/5.1.0", want: FormatBase64},
		{name: "v2rayNG", ua: "v2rayNG/1.9.10", want: FormatBase64},
		{name: "Hiddify", ua: "Hiddify/2.5.7", want: FormatBase64},
		{name: "Streisand", ua: "Streisand/1.6.0", want: FormatBase64},
		{name: "Shadowrocket", ua: "Shadowrocket/2200", want: FormatBase64},

		// Browsers ALWAYS open the HTML self-service page, even when user has explicit ClientType set!
		{
			name:       "ChromeWithMihomoClientType",
			ua:         "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
			accept:     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			clientType: "mihomo",
			want:       FormatHTML,
		},
		{
			name:       "SafariWithSingboxClientType",
			ua:         "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 Version/18.2 Mobile/15E148 Safari/604.1",
			accept:     "text/html,application/xhtml+xml",
			clientType: "singbox",
			want:       FormatHTML,
		},
		{
			name:       "FirefoxWithXrayClientType",
			ua:         "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
			accept:     "text/html",
			clientType: "xray",
			want:       FormatHTML,
		},

		// Explicit URL suffix still wins over browser HTML.
		{
			name:       "BrowserWithExplicitMihomo",
			ua:         "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0",
			accept:     "text/html",
			explicit:   "mihomo",
			clientType: "singbox",
			want:       FormatMihomo,
		},

		// VPN clients with u.ClientType still get u.ClientType (even if Accept contains text/html or UA contains Mozilla).
		{
			name:       "ClashWithClientTypeSingbox",
			ua:         "clash-verge/v2.2.3",
			accept:     "text/html",
			clientType: "singbox",
			want:       FormatSingBox,
		},
		{
			name:       "HappWithMozillaAndAcceptAndClientTypeBase64",
			ua:         "Mozilla/5.0 Happ/4.8.0",
			accept:     "text/html",
			clientType: "base64",
			want:       FormatBase64,
		},
		{
			name:       "CurlWithClientTypeMihomo",
			ua:         "curl/8.7.1",
			clientType: "mihomo",
			want:       FormatMihomo,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("User-Agent", tc.ua)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			got, _ := Pick(req, tc.explicit, tc.clientType, def)
			if got != tc.want {
				t.Fatalf("Pick(ua=%q, accept=%q, explicit=%q, clientType=%q) = %s, want %s",
					tc.ua, tc.accept, tc.explicit, tc.clientType, got, tc.want)
			}
		})
	}
}

func TestLinkPreviewBotsBlockedWithoutTouchingSubscription(t *testing.T) {
	e := newEnv(t)
	bots := []string{
		"TelegramBot (like TwitterBot)",
		"WhatsApp/2.23.20.0 A",
		"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)",
		"Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)",
		"Twitterbot/1.0",
		"facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)",
		"Mozilla/5.0 (compatible; vkShare; +http://vk.com/dev/Share)",
		"LinkedInBot/1.0 (compatible; Mozilla/5.0; Apache-HttpClient +http://www.linkedin.com)",
	}

	for _, ua := range bots {
		rec := e.get(e.path(), ua, "bot-hwid", "Accept", "text/html")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bot %q got HTTP %d, want 404 decoy", ua, rec.Code)
		}
		body := rec.Body.String()
		for _, secret := range []string{e.user.UUID, e.user.SubToken, "vless://", "happ://", "nl.example.com"} {
			if strings.Contains(body, secret) {
				t.Fatalf("bot %q response leaked %q", ua, secret)
			}
		}
	}

	u, err := e.svc.User(e.ctx, e.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.SubLastAt != nil {
		t.Fatalf("link preview bots must not call TouchSubscription, got SubLastAt=%v ua=%q", *u.SubLastAt, u.SubLastUA)
	}
	devs, err := e.svc.Devices(e.ctx, e.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 0 {
		t.Fatalf("link preview bots must not register devices, got %d", len(devs))
	}
}

func TestPageUXOrderBannersLocalizationAndVisibility(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	exp := now.AddDate(0, 0, 12).Unix()
	tbLimit := int64(2 << 40) // 2.0 TB
	u := &store.User{
		ID:                7,
		Username:          "miku",
		Status:            store.StatusLimited,
		SubToken:          "demo-token-123456",
		ExpireAt:          &exp,
		TrafficLimitBytes: &tbLimit,
		TrafficUsedBytes:  int64(1536) << 30, // 1.5 TB
		ResetStrategy:     "month",
	}
	basics := service.SubBasics{
		Title:      "Vynel VPN",
		SupportURL: "https://t.me/support",
	}
	p := service.DefaultSubPage()
	p.Heading = "{title} — {username} ({status})"
	p.Description = "Left: {left} of {limit}"
	p.LogoURL = "https://cdn.example.com/logo.png"

	// 1. RU + EN translation of "трафик исчерпан", TB formatting, Heading expansion, inactive banner & dimming.
	d, err := BuildPage(u, "https://sub.example.com/s/demo-token-123456", basics, p, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Used != "1.5 ТБ" || d.Limit != "2.0 ТБ" {
		t.Fatalf("RU TB units = %q / %q", d.Used, d.Limit)
	}
	if !strings.Contains(d.Heading, "miku") || !strings.Contains(d.Heading, "трафик исчерпан") {
		t.Fatalf("Heading not expanded: %q", d.Heading)
	}
	if !strings.Contains(d.Description, "512.0 ГБ") && !strings.Contains(d.Description, "512") {
		t.Fatalf("Description {left} not expanded: %q", d.Description)
	}

	ApplyPageLang(&d, "en")
	if d.Status != "traffic limit" {
		t.Fatalf("EN limited status = %q, want %q", d.Status, "traffic limit")
	}
	if d.Used != "1.5 TB" || d.Limit != "2.0 TB" {
		t.Fatalf("EN TB units = %q / %q", d.Used, d.Limit)
	}
	if !strings.Contains(d.Heading, "traffic limit") {
		t.Fatalf("EN Heading not re-expanded: %q", d.Heading)
	}
	if d.ResetNote != "Resets monthly" {
		t.Fatalf("EN ResetNote = %q", d.ResetNote)
	}
	ApplyDetectedOS(&d, "ios")

	var buf bytes.Buffer
	if err := RenderPage(&buf, d); err != nil {
		t.Fatal(err)
	}
	htmlStr := buf.String()
	for _, want := range []string{
		".sec-apps{order:1}",
		".sec-connect{order:2}",
		".sec-devices{order:3}",
		".sec-chart{order:4}",
		".sec-support{order:6}",
		`class="alert alert-bad"`,
		`class="card sec-apps is-inactive"`,
		`class="card sec-connect is-inactive"`,
		`QR code for another device`,
		`<details class="qr-box" id="qr-box">`, // collapsed on iOS mobile!
		`Resets monthly`,
		`https://cdn.example.com/logo.png`,
		`rel="icon" type="image/svg+xml"`,
		`?lang=ru`,
		`?lang=en`,
		`https://apps.apple.com/app/happ-proxy-utility/id6504287215`,
		`https://apps.apple.com/app/streisand/id6450534064`,
		"Recommended: routing, HWID, announcements",
	} {
		if !strings.Contains(htmlStr, want) {
			t.Fatalf("rendered page missing %q", want)
		}
	}
	if strings.Contains(htmlStr, `translate="no"`) || strings.Contains(htmlStr, "notranslate") {
		t.Fatal("rendered page still has translate=no/notranslate")
	}

	// Verify ApplyPageLang also translates "трафик исчерпан" on manually constructed PageData (no src).
	manual := PageData{Status: "трафик исчерпан", Used: "1.5 ТБ", Limit: "2.0 ТБ"}
	ApplyPageLang(&manual, "en")
	if manual.Status != "traffic limit" || manual.Used != "1.5 TB" || manual.Limit != "2.0 TB" {
		t.Fatalf("manual ApplyPageLang failed: %+v", manual)
	}
}

func TestPageHidesEmptyChartAndDisabledDevicesAndShowsFullLimitAndLocations(t *testing.T) {
	now := time.Now()
	u := &store.User{ID: 1, Username: "alice", Status: store.StatusActive, SubToken: "tok-123456"}
	basics := service.SubBasics{Title: "VPN"}

	// 1. Empty chart (all zeroes) must NOT render .sec-chart; HWIDOff with 0 devices must hide .sec-devices.
	d, err := BuildPage(u, "https://sub.example.com/s/tok-123456", basics, service.DefaultSubPage(), now)
	if err != nil {
		t.Fatal(err)
	}
	zeroDaily := []service.DayTraffic{{Day: now.Unix(), Down: 0, Up: 0}}
	PopulatePageExtras(&d, nil, 0, true, zeroDaily, "/s/tok-123456/devices/", now)
	var buf bytes.Buffer
	if err := RenderPage(&buf, d); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, `class="card sec-chart"`) {
		t.Fatal("empty traffic chart must not be rendered")
	}
	if strings.Contains(out, `class="card sec-devices"`) {
		t.Fatal("devices section must be hidden when HWIDOff and 0 devices")
	}

	// 2. ShowChart=false, ShowDevices=false, ShowInstructions=false hide their sections even with data.
	fFalse, fTrue := false, true
	p := service.DefaultSubPage()
	p.ShowChart = &fFalse
	p.ShowDevices = &fFalse
	p.ShowInstructions = &fFalse
	p.ShowLocations = &fTrue
	d2, err := BuildPage(u, "https://sub.example.com/s/tok-123456", basics, p, now)
	if err != nil {
		t.Fatal(err)
	}
	devs := []*store.Device{{ID: 1, HWID: "hwid-abcdef123456", Model: "Pixel 9", Platform: "Android", UserAgent: "KeqDroid/0.35.0", LastSeen: now.Unix()}}
	daily := []service.DayTraffic{{Day: now.Unix(), Down: 2 << 30, Up: 1 << 29}}
	PopulatePageExtras(&d2, devs, 1, false, daily, "/s/tok-123456/devices/", now)
	PopulatePageLocations(&d2, []string{"🇳🇱 Amsterdam", "🇩🇪 Frankfurt", "🇳🇱 Amsterdam"})
	buf.Reset()
	if err := RenderPage(&buf, d2); err != nil {
		t.Fatal(err)
	}
	out2 := buf.String()
	if strings.Contains(out2, `class="card sec-chart"`) {
		t.Fatal("chart rendered despite ShowChart=false")
	}
	if strings.Contains(out2, `class="card sec-devices"`) {
		t.Fatal("devices rendered despite ShowDevices=false")
	}
	if strings.Contains(out2, `class="guide"`) {
		t.Fatal("instructions rendered despite ShowInstructions=false")
	}
	if !strings.Contains(out2, `class="card sec-locations"`) || !strings.Contains(out2, "🇳🇱 Amsterdam") || !strings.Contains(out2, "🇩🇪 Frankfurt") {
		t.Fatalf("locations missing when ShowLocations=true: %s", out2)
	}

	// 3. Full device limit shows top warning banner linking to #sec-devices, plus device app badge & policy hint.
	d3, err := BuildPage(u, "https://sub.example.com/s/tok-123456", basics, service.DefaultSubPage(), now)
	if err != nil {
		t.Fatal(err)
	}
	PopulatePageExtras(&d3, devs, 1, false, daily, "/s/tok-123456/devices/", now)
	PopulatePagePolicy(&d3, 5, 3)
	ApplyDetectedOS(&d3, "windows")
	buf.Reset()
	if err := RenderPage(&buf, d3); err != nil {
		t.Fatal(err)
	}
	out3 := buf.String()
	for _, want := range []string{
		`id="hwid-full-banner"`,
		`href="#sec-devices"`,
		`id="sec-devices"`,
		`<span class="dev-app">KeqDroid</span>`,
		`<div class="dev-id">ID hwid-abcde…</div>`,
		`5 дн.`,
		`3 IP`,
		`<details class="qr-box" id="qr-box" open>`, // desktop keeps QR open!
	} {
		if !strings.Contains(out3, want) {
			t.Fatalf("full-limit page missing %q", want)
		}
	}
}

func TestPublicPageQueryLangAndLocationsNoSecretLeak(t *testing.T) {
	e := newEnv(t)
	fTrue := true
	p := service.DefaultSubPage()
	p.ShowLocations = &fTrue
	p.LogoURL = "https://cdn.example.com/logo.png"
	if err := e.svc.SetSubPage(e.ctx, actor, &p); err != nil {
		t.Fatal(err)
	}
	rec := e.get(e.path()+"?lang=en", "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Safari/605.1.15", "", "Accept", "text/html")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, "Available locations") || !strings.Contains(body, "Нидерланды") {
		t.Fatalf("expected EN page with safe location names")
	}
	if strings.Contains(body, "vless://") || strings.Contains(body, e.user.UUID) {
		t.Fatal("subscription page leaked raw link or user UUID")
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src data: https:") {
		t.Fatalf("expected CSP img-src data: https: when LogoURL is set, got %q", csp)
	}
}

func TestCopyOnlyAppAdaptsStep2(t *testing.T) {
	now := time.Now()
	u := &store.User{ID: 1, Username: "alice", Status: store.StatusActive, SubToken: "tok-123456"}
	p := service.DefaultSubPage()
	p.Apps = []service.SubApp{
		{ID: "v2rayn", Name: "v2rayN", Link: "", Download: "https://github.com/2dust/v2rayN/releases/latest", Platforms: []string{"windows"}, Enabled: true},
	}
	d, err := BuildPage(u, "https://sub.example.com/s/tok-123456", service.SubBasics{Title: "VPN"}, p, now)
	if err != nil {
		t.Fatal(err)
	}
	ApplyDetectedOS(&d, "windows")
	if !d.ActiveOSCopyOnly {
		t.Fatal("expected ActiveOSCopyOnly=true for copy-only v2rayN")
	}
	var buf bytes.Buffer
	if err := RenderPage(&buf, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), pageTextRU.Step2Copy) || !strings.Contains(buf.String(), pageTextRU.CopyOnlyNote) {
		t.Fatal("copy-only app page did not adapt step 2 or note")
	}
}
