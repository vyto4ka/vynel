package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestSubPageUpgradeBackwardCompatibility(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate a legacy sub.page JSON saved before new visibility, branding, and per-OS download fields existed.
	legacyJSON := `{
		"heading": "Legacy VPN",
		"description": "Old description",
		"instructions": "1. Custom legacy instruction\n2. Click connect",
		"footer": "Support footer",
		"theme": "light",
		"accent": "#ff5fa2",
		"showQr": true,
		"showTraffic": true,
		"apps": [
			{
				"id": "happ",
				"name": "Happ",
				"link": "happ://add/{url}",
				"download": "https://www.happ.su/",
				"platforms": ["ios", "android"],
				"enabled": true
			}
		]
	}`
	if err := svc.SetSetting(ctx, ActorCLI, SettingSubPage, legacyJSON); err != nil {
		t.Fatal(err)
	}

	got, err := svc.SubPage(ctx)
	if err != nil {
		t.Fatalf("SubPage: %v", err)
	}
	if got.Heading != "Legacy VPN" || got.Theme != "light" || got.Accent != "#ff5fa2" {
		t.Fatalf("legacy basics lost: %+v", got)
	}
	if got.Instructions != "1. Custom legacy instruction\n2. Click connect" {
		t.Fatalf("legacy custom instructions overwritten: %q", got.Instructions)
	}
	// Missing *bool fields must preserve backward-compatible defaults.
	if !got.ShowChartEnabled() || !got.ShowDevicesEnabled() || !got.ShowInstructionsEnabled() {
		t.Fatalf("expected showChart/showDevices/showInstructions default true, got chart=%v devices=%v instr=%v",
			got.ShowChartEnabled(), got.ShowDevicesEnabled(), got.ShowInstructionsEnabled())
	}
	if got.ShowLocationsEnabled() {
		t.Fatal("expected showLocations default false")
	}
	if got.LogoURL != "" || got.InviteTemplate != "" {
		t.Fatalf("expected empty logoUrl/inviteTemplate, got %q / %q", got.LogoURL, got.InviteTemplate)
	}
	// Legacy app without Downloads map must fall back to Download for every OS.
	if len(got.Apps) == 0 || got.Apps[0].ID != "happ" {
		t.Fatalf("expected legacy happ app first, got %+v", got.Apps)
	}
	if got.Apps[0].Downloads != nil {
		t.Fatalf("expected nil Downloads on legacy app, got %+v", got.Apps[0].Downloads)
	}
	for _, osName := range []string{"ios", "android", "windows", ""} {
		if dl := got.Apps[0].DownloadForOS(osName); dl != "https://www.happ.su/" {
			t.Fatalf("DownloadForOS(%q) = %q, want fallback https://www.happ.su/", osName, dl)
		}
	}
	// Newly added catalog apps should still be appended as disabled with their per-OS downloads intact.
	var streisand *SubApp
	for i := range got.Apps {
		if got.Apps[i].ID == "streisand" {
			streisand = &got.Apps[i]
			break
		}
	}
	if streisand == nil || streisand.Enabled {
		t.Fatalf("expected streisand appended disabled, got %+v", streisand)
	}
	if !strings.Contains(streisand.DownloadForOS("ios"), "apps.apple.com") {
		t.Fatalf("streisand iOS App Store link missing: %q", streisand.DownloadForOS("ios"))
	}
}

func TestDefaultSubPageAndCatalogDownloads(t *testing.T) {
	def := DefaultSubPage()
	if def.Instructions != "" {
		t.Fatalf("DefaultSubPage().Instructions = %q, want empty for localized built-in steps", def.Instructions)
	}
	if !def.ShowChartEnabled() || !def.ShowDevicesEnabled() || !def.ShowInstructionsEnabled() || def.ShowLocationsEnabled() {
		t.Fatalf("unexpected default visibility flags: chart=%v dev=%v instr=%v loc=%v",
			def.ShowChartEnabled(), def.ShowDevicesEnabled(), def.ShowInstructionsEnabled(), def.ShowLocationsEnabled())
	}

	byID := map[string]SubApp{}
	for _, a := range def.Apps {
		byID[a.ID] = a
	}
	for _, id := range []string{"streisand", "shadowrocket"} {
		a, ok := byID[id]
		if !ok {
			t.Fatalf("missing catalog app %q", id)
		}
		if !strings.HasPrefix(a.DownloadForOS("ios"), "https://apps.apple.com/") {
			t.Fatalf("%s iOS download = %q, want App Store https link", id, a.DownloadForOS("ios"))
		}
	}
	if !strings.HasPrefix(byID["happ"].DownloadForOS("ios"), "https://apps.apple.com/") {
		t.Fatalf("happ iOS download = %q", byID["happ"].DownloadForOS("ios"))
	}
	if !strings.HasPrefix(byID["happ"].DownloadForOS("android"), "https://play.google.com/") {
		t.Fatalf("happ android download = %q", byID["happ"].DownloadForOS("android"))
	}
	if byID["happ"].DownloadForOS("unknown") != "https://www.happ.su/" {
		t.Fatalf("happ unknown OS fallback = %q", byID["happ"].DownloadForOS("unknown"))
	}

	// Mutating returned DefaultSubPage apps must not mutate global SubAppCatalog.
	def.Apps[1].Downloads["ios"] = "https://mutated.example/"
	fresh := DefaultSubPage()
	if strings.Contains(fresh.Apps[1].Downloads["ios"], "mutated.example") {
		t.Fatal("DefaultSubPage shared Downloads map with SubAppCatalog")
	}
}

func TestCheckSubPageValidationAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}

	// LogoURL validation: empty and https:// allowed; http://, javascript:, control chars, whitespace rejected.
	for _, good := range []string{"", "https://cdn.example.com/logo.png", "  https://cdn.example.com/a/b.svg  "} {
		p := DefaultSubPage()
		p.LogoURL = good
		if err := CheckSubPage(&p); err != nil {
			t.Fatalf("CheckSubPage rejected valid LogoURL %q: %v", good, err)
		}
	}
	for _, bad := range []string{
		"http://cdn.example.com/logo.png",
		"javascript:alert(1)",
		"data:image/png;base64,AAAA",
		"https://cdn.example.com/logo\n.png",
		"https://cdn.example.com/logo\x00.png",
		"https://cdn.example.com/my logo.png",
		"https://",
		"ftp://example.com/logo.png",
	} {
		p := DefaultSubPage()
		p.LogoURL = bad
		if err := CheckSubPage(&p); err == nil {
			t.Fatalf("CheckSubPage accepted invalid LogoURL %q", bad)
		}
	}

	// Per-OS Downloads validation.
	badDL := DefaultSubPage()
	badDL.Apps[0].Downloads = map[string]string{"ios": "javascript:alert(1)"}
	if err := CheckSubPage(&badDL); err == nil {
		t.Fatal("CheckSubPage accepted javascript: in Downloads")
	}
	badCtrl := DefaultSubPage()
	badCtrl.Apps[0].Downloads = map[string]string{"android": "https://example.com/app\r\n"}
	if err := CheckSubPage(&badCtrl); err == nil {
		t.Fatal("CheckSubPage accepted control characters in Downloads")
	}

	// Full round-trip with explicit *bool values and new fields.
	fFalse, fTrue := false, true
	saved := DefaultSubPage()
	saved.ShowChart = &fFalse
	saved.ShowDevices = &fFalse
	saved.ShowInstructions = &fFalse
	saved.ShowLocations = &fTrue
	saved.LogoURL = "https://cdn.example.com/brand.png"
	saved.InviteTemplate = "Привет, {username}! Ссылка: {sub_url}"
	saved.Apps[0].Downloads = map[string]string{
		"android": "https://example.com/android.apk",
		"windows": "https://example.com/win.exe",
		"ignored": "https://example.com/ignored",
		"linux":   "   ",
	}
	if err := svc.SetSubPage(ctx, ActorCLI, &saved); err != nil {
		t.Fatalf("SetSubPage: %v", err)
	}
	loaded, err := svc.SubPage(ctx)
	if err != nil {
		t.Fatalf("SubPage: %v", err)
	}
	if loaded.ShowChartEnabled() || loaded.ShowDevicesEnabled() || loaded.ShowInstructionsEnabled() || !loaded.ShowLocationsEnabled() {
		t.Fatalf("flags did not round-trip: %+v", loaded)
	}
	if loaded.LogoURL != "https://cdn.example.com/brand.png" || loaded.InviteTemplate != saved.InviteTemplate {
		t.Fatalf("logo/invite did not round-trip: %+v", loaded)
	}
	if loaded.Apps[0].DownloadForOS("android") != "https://example.com/android.apk" ||
		loaded.Apps[0].DownloadForOS("windows") != "https://example.com/win.exe" ||
		loaded.Apps[0].Downloads["ignored"] != "" ||
		loaded.Apps[0].Downloads["linux"] != "" {
		t.Fatalf("downloads normalization failed: %+v", loaded.Apps[0].Downloads)
	}

	// JSON serialization of default SubPage omits unset optional fields.
	b, err := json.Marshal(DefaultSubPage())
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{`"showChart"`, `"showDevices"`, `"showInstructions"`, `"showLocations"`, `"logoUrl"`, `"inviteTemplate"`} {
		if strings.Contains(string(b), omitted) {
			t.Fatalf("default SubPage JSON should omit %s: %s", omitted, b)
		}
	}
}

func TestHWIDStubMessagesConciseAndActionable(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetting(ctx, ActorCLI, SettingHWIDLimit, "1"); err != nil {
		t.Fatal(err)
	}
	u, err := svc.CreateUser(ctx, ActorCLI, CreateUserInput{Username: "stubtest"})
	if err != nil {
		t.Fatal(err)
	}

	noHWID, err := svc.PreviewDevice(ctx, u, DeviceInfo{UserAgent: "v2rayNG/1.9"})
	if err != nil {
		t.Fatal(err)
	}
	if !noHWID.NoHWID || noHWID.OK {
		t.Fatalf("expected NoHWID refusal, got %+v", noHWID)
	}
	if n := utf8.RuneCountInString(noHWID.Reason); n == 0 || n > 100 {
		t.Fatalf("missing-HWID stub reason length=%d (want <=100): %q", n, noHWID.Reason)
	}

	if v, err := svc.CheckDevice(ctx, u, DeviceInfo{HWID: "dev-1", UserAgent: "Happ/4.8.0"}); err != nil || !v.OK {
		t.Fatalf("first device failed: %+v %v", v, err)
	}
	full, err := svc.CheckDevice(ctx, u, DeviceInfo{HWID: "dev-2", UserAgent: "Happ/4.8.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !full.Full || full.OK {
		t.Fatalf("expected full verdict, got %+v", full)
	}
	if !strings.Contains(full.Reason, "1/1") || !strings.Contains(full.Reason, "странице подписки") {
		t.Fatalf("full HWID reason should contain 1/1 and self-service hint: %q", full.Reason)
	}
	if n := utf8.RuneCountInString(full.Reason); n > 90 {
		t.Fatalf("full HWID reason too long (%d): %q", n, full.Reason)
	}
}
