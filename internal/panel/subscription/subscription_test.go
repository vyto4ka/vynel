package subscription

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

var actor = service.Actor{Kind: "test"}

type env struct {
	ctx  context.Context
	svc  *service.Service
	h    *Handler
	user *store.User
}

// newEnv builds NL with Reality and XHTTP CDN inbounds and one user with access to both.
func newEnv(t *testing.T) *env {
	t.Helper()
	// The tests' "friend" panels listen on loopback, which the panel refuses to fetch in production.
	service.FetchPrivate = true
	t.Cleanup(func() { service.FetchPrivate = false })
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	nl, _, err := svc.CreateNode(ctx, actor, service.NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	main, _ := svc.GroupByName(ctx, "Основная")
	src, _ := xrayconf.RetiredTemplate("vless-xhttp-vkcdn")
	if _, err := svc.SaveTemplate(ctx, actor, "", src); err != nil {
		t.Fatal(err)
	}
	for _, p := range []service.ProfileInput{
		{Name: "Reality", TemplateID: "vless-reality-selfsteal"},
		{Name: "CDN", TemplateID: "vless-xhttp-vkcdn", Values: map[string]any{"UPLINK_PATH": "/upload"}},
	} {
		prof, err := svc.CreateProfile(ctx, actor, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.GrantAccess(ctx, actor, main.ID, store.AccessProfile, prof.ID); err != nil {
			t.Fatal(err)
		}
		in := service.AttachInput{NodeID: nl.ID, ProfileID: prof.ID}
		if p.Name == "CDN" {
			in.Values = map[string]any{"CDN_DOMAIN": "cdn.example.com", "ORIGIN_DOMAIN": "origin.example.com"}
		}
		if _, err := svc.AttachProfile(ctx, actor, in); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{service.SettingSubDomain: "sub.example.com", service.SettingHWIDLimit: "2"} {
		if err := svc.SetSetting(ctx, actor, k, v); err != nil {
			t.Fatal(err)
		}
	}
	u, err := svc.CreateUser(ctx, actor, service.CreateUserInput{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return &env{ctx: ctx, svc: svc, h: NewHandler(svc, nil), user: u}
}

func (e *env) get(path, ua, hwid string, extra ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("User-Agent", ua)
	if hwid != "" {
		req.Header.Set("x-hwid", hwid)
		req.Header.Set("x-device-model", "Pixel 8")
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) path() string { return service.DefaultSubPrefix + e.user.SubToken }

func links(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(rec.Body.String())
	if err != nil {
		t.Fatalf("not base64: %q", rec.Body.String())
	}
	return strings.Split(string(raw), "\n")
}

func TestBase64WithBothTemplates(t *testing.T) {
	e := newEnv(t)
	rec := e.get(e.path()+"/base64", "Happ/3.1.0", "hw-1")
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	ls := links(t, rec)
	if len(ls) != 2 {
		t.Fatalf("links %v", ls)
	}
	reality, cdn := ls[0], ls[1]
	for _, want := range []string{"vless://" + e.user.UUID + "@nl.example.com:443", "security=reality", "sni=nl.example.com", "fp=firefox", "flow=xtls-rprx-vision", "pbk=", "sid=", "#%F0%9F%87%B3%F0%9F%87%B1"} {
		if !strings.Contains(reality, want) {
			t.Fatalf("reality link lacks %q: %s", want, reality)
		}
	}
	for _, want := range []string{"@cdn.example.com:443", "type=xhttp", "security=tls", "path=%2Fupload%2F", "mode=packet-up", "alpn=h2%2Chttp%2F1.1", "extra=", "xmux", "uplinkDataPlacement"} {
		if !strings.Contains(cdn, want) {
			t.Fatalf("cdn link lacks %q: %s", want, cdn)
		}
	}
	h := rec.Header()
	if !strings.HasPrefix(h.Get("Subscription-Userinfo"), "upload=0; download=0; total=0; expire=") || h.Get("Profile-Update-Interval") != "12" {
		t.Fatalf("headers %v", h)
	}
}

func TestHWIDLimitAndMissing(t *testing.T) {
	e := newEnv(t)
	if body := e.get(e.path(), "Happ/3", "").Body.String(); !strings.Contains(body, StubUUID) {
		t.Fatalf("missing hwid in Happ JSON must give a stub: %s", body)
	}
	if ls := links(t, e.get(e.path()+"/base64", "Happ/3", "")); !strings.Contains(ls[0], StubUUID) {
		t.Fatalf("missing hwid must give a stub: %v", ls)
	}
	e.get(e.path()+"/base64", "Happ/3", "hw-1")
	e.get(e.path()+"/base64", "Happ/3", "hw-2")
	ls := links(t, e.get(e.path()+"/base64", "Happ/3", "hw-3"))
	if len(ls) != 1 || !strings.Contains(ls[0], StubUUID) || !strings.Contains(ls[0], "2%2F2") {
		t.Fatalf("third device must be refused with a reason: %v", ls)
	}
	if ls := links(t, e.get(e.path()+"/base64", "Happ/3", "hw-1")); len(ls) != 2 {
		t.Fatal("a known device keeps working")
	}
	devs, _ := e.svc.Devices(e.ctx, e.user.ID)
	if len(devs) != 2 || devs[0].Model != "Pixel 8" {
		t.Fatalf("devices %+v", devs)
	}
	// Freeing a slot admits the new device.
	if err := e.svc.DeleteDevice(e.ctx, actor, e.user.ID, devs[0].ID); err != nil {
		t.Fatal(err)
	}
	if ls := links(t, e.get(e.path()+"/base64", "Happ/3", "hw-3")); len(ls) != 2 {
		t.Fatal("freed slot not reused")
	}
	// The checkbox that lets clients without HWID through.
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDAllowNone, "true"); err != nil {
		t.Fatal(err)
	}
	if ls := links(t, e.get(e.path(), "v2rayNG/1.9", "")); len(ls) != 2 {
		t.Fatal("allow_missing must admit clients without HWID")
	}
}

// Remnawave-style response headers tell clients HWID is required; a per-user switch turns it off.
func TestHWIDHeadersAndPerUserOff(t *testing.T) {
	e := newEnv(t)
	rec := e.get(e.path(), "Happ/3", "")
	if rec.Header().Get("x-hwid-active") != "true" || rec.Header().Get("x-hwid-not-supported") != "true" {
		t.Fatalf("headers without hwid: %v", rec.Header())
	}
	rec = e.get(e.path(), "Happ/3", "hw-1")
	if rec.Header().Get("x-hwid-active") != "true" || rec.Header().Get("x-hwid-not-supported") != "" {
		t.Fatalf("headers with hwid: %v", rec.Header())
	}
	e.get(e.path(), "Happ/3", "hw-2")
	if rec := e.get(e.path(), "Happ/3", "hw-3"); rec.Header().Get("x-hwid-max-devices-reached") != "true" {
		t.Fatalf("limit header: %v", rec.Header())
	}

	off := true
	if _, err := e.svc.SetUserDetails(e.ctx, actor, e.user.ID, service.UserDetailsInput{HWIDOff: &off}); err != nil {
		t.Fatal(err)
	}
	rec = e.get(e.path(), "v2rayNG/1.9", "")
	if ls := links(t, rec); len(ls) != 2 || strings.Contains(ls[0], StubUUID) {
		t.Fatalf("HWID off for the user must admit any client: %v", ls)
	}
	if rec.Header().Get("x-hwid-active") != "" {
		t.Fatal("x-hwid-active sent while HWID is off for the user")
	}
	if devs, _ := e.svc.Devices(e.ctx, e.user.ID); len(devs) != 2 {
		t.Fatalf("devices are not counted while off: %d", len(devs))
	}
}

// Karing gets its import profile with remote routing rules, without XHTTP points it cannot use.
func TestKaring(t *testing.T) {
	e := newEnv(t)
	rec := e.get(e.path(), "karing/1.2.25.2802 android", "kr-1")
	var cfg struct {
		Outbounds []map[string]any `json:"outbounds"`
		Route     map[string]any   `json:"route"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outbounds) != 4 || cfg.Outbounds[3]["uuid"] != e.user.UUID || cfg.Outbounds[3]["type"] != "vless" || cfg.Route["rule_set"] == nil {
		t.Fatalf("karing profile: %s", rec.Body.String())
	}
}

func TestStubsForInactiveUsers(t *testing.T) {
	e := newEnv(t)
	past := time.Now().Add(-time.Hour)
	if _, err := e.svc.SetUserExpiry(e.ctx, actor, e.user.ID, &past); err != nil {
		t.Fatal(err)
	}
	var happStub []map[string]any
	if err := json.Unmarshal(e.get(e.path(), "Happ/3", "hw-1").Body.Bytes(), &happStub); err != nil || len(happStub) != 1 || !strings.Contains(happStub[0]["remarks"].(string), "истекла") {
		t.Fatalf("expired Happ JSON stub: %v %v", err, happStub)
	}
	ls := links(t, e.get(e.path()+"/base64", "Happ/3", "hw-1"))
	if len(ls) != 1 || !strings.Contains(ls[0], StubUUID) || !strings.Contains(ls[0], "%D0%B8%D1%81%D1%82%D0%B5%D0%BA%D0%BB%D0%B0") { // "истекла"
		t.Fatalf("expired stub: %v", ls)
	}
}

func TestFormatsByUserAgent(t *testing.T) {
	e := newEnv(t)
	// Mihomo gets only the Reality point (no XHTTP CDN extra support).
	rec := e.get(e.path(), "clash-verge/v2.0 mihomo", "hw-1")
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Proxies) != 1 {
		t.Fatalf("mihomo: %v %s", err, rec.Body.String())
	}
	if p := doc.Proxies[0]; p["servername"] != "nl.example.com" || p["reality-opts"] == nil {
		t.Fatalf("mihomo proxy %v", p)
	}
	// sing-box
	rec = e.get(e.path(), "SFA/1.11.0 (sing-box 1.11.0)", "hw-1")
	var sb map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sb); err != nil || len(sb["outbounds"].([]any)) != 3 {
		t.Fatalf("sing-box: %v %s", err, rec.Body.String())
	}
	// Happ gets Happ JSON by default, and keqwrt gets base64 links by default.
	rec = e.get(e.path(), "Happ/4.8.0", "hw-1")
	var xs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &xs); err != nil || len(xs) != 2 {
		t.Fatalf("happ json: %v %s", err, rec.Body.String())
	}
	if ls := links(t, e.get(e.path(), "keqwrt/0.2.2 (Xray)", "hw-2")); len(ls) != 2 {
		t.Fatalf("keqwrt links: %v", ls)
	}
	// Explicit format in the URL wins over the UA.
	rec = e.get(e.path()+"/json", "Happ/3", "hw-1")
	xs = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &xs); err != nil || len(xs) != 2 {
		t.Fatalf("xray json: %v %s", err, rec.Body.String())
	}
	// Browser gets the page, not configs (and no HWID needed).
	rec = e.get(e.path(), "Mozilla/5.0 (iPhone)", "", "Accept", "text/html")
	if body := rec.Body.String(); !strings.Contains(body, "happ://add/https://sub.example.com/s/") || strings.Contains(body, "vless://") {
		t.Fatalf("page: %s", body)
	}
}

func TestXrayJSONAcceptedByXray(t *testing.T) {
	if os.Getenv("XRAY_BIN") == "" {
		t.Skip("XRAY_BIN not set")
	}
	bin := xraytest.Binary(t)
	e := newEnv(t)
	rec := e.get(e.path()+"/json", "x", "hw-1")
	var configs []json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &configs); err != nil {
		t.Fatal(err)
	}
	for _, c := range configs {
		if err := bin.Test(context.Background(), c); err != nil {
			t.Fatalf("xray rejects the client config: %v\n%s", err, c)
		}
	}
}

func TestUnknownTokenLooksLikeAWebsite(t *testing.T) {
	e := newEnv(t)
	e.h.MaxMisses = 3
	for _, p := range []string{"/", "/s/wrong", "/admin", "/s/", "/robots.txt", "/assets/app.js", "/.well-known/security.txt"} {
		rec := e.get(p, "curl/8", "")
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), "404") || strings.Contains(rec.Body.String(), "vless") {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body.String())
		}
	}
	// Scanner noise must not burn the miss budget: a burst of dotted and deep paths bans no one.
	for i := 0; i < 10; i++ {
		for _, p := range []string{"/robots.txt", "/favicon.ico", "/assets/app.js", "/.well-known/x"} {
			if rec := e.get(p, "curl/8", ""); rec.Code != 404 {
				t.Fatalf("%s: %d", p, rec.Code)
			}
		}
	}
	short, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, "vasya-phone")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("scanner noise banned the address: short link got %d", rec.Code)
	}
	// Too many token-looking misses ban short own links, which could be guessed.
	for i := 0; i < 3; i++ {
		e.get("/s/wrong"+strconv.Itoa(i), "curl/8", "")
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 404 {
		t.Fatalf("banned IP got %d for a short link", rec.Code)
	}
	// A random link cannot be guessed: it works from a banned address (a NAT of many people).
	long, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, strings.Repeat("Ab3", 14))
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(service.DefaultSubPrefix+long.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("banned IP got %d for a long link", rec.Code)
	}
}

// Links at the domain root (the Remnawave layout, https://sub.example.com/<token>): the token
// is the whole path, and scanner noise at the root must not burn the miss budget.
func TestRootPrefixSubscription(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingSubPrefix, "/"); err != nil {
		t.Fatal(err)
	}
	if p := e.svc.SubPrefix(e.ctx); p != "/" {
		t.Fatalf("SubPrefix %q", p)
	}
	url, err := e.svc.SubscriptionURL(e.ctx, e.user)
	if err != nil || !strings.HasSuffix(url, "/"+e.user.SubToken) {
		t.Fatalf("url %q err %v", url, err)
	}
	if rec := e.get("/"+e.user.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("root link: %d", rec.Code)
	}
	if rec := e.get("/"+e.user.SubToken+"/json", "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("root link with a format: %d", rec.Code)
	}
	// Crawler noise at the root: 404, but it does not count towards the ban.
	e.h.MaxMisses = 3
	for i := 0; i < 10; i++ {
		for _, p := range []string{"/robots.txt", "/favicon.ico", "/.well-known/x", "/assets/app.js", "/"} {
			if rec := e.get(p, "curl/8", ""); rec.Code != 404 {
				t.Fatalf("%s: %d", p, rec.Code)
			}
		}
	}
	short, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, "vasya-phone")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get("/"+short.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("scanner noise banned the address: short link got %d", rec.Code)
	}
	// Token-looking misses still ban (the ban needs one more than MaxMisses).
	for i := 0; i < 4; i++ {
		e.get("/guess"+strconv.Itoa(i), "curl/8", "")
	}
	if rec := e.get("/"+short.SubToken, "Happ/3", "hw-1"); rec.Code != 404 {
		t.Fatalf("banned IP got %d for a short link", rec.Code)
	}
}

// Apps updating through the tunnel all come from our node's address: their old links never get
// it banned (that took every subscription fetched through the tunnel down).
func TestNodeAddressNeverBanned(t *testing.T) {
	e := newEnv(t)
	e.h.MaxMisses = 3
	e.svc.IPs().SetIgnored([]string{"192.0.2.1"}) // httptest's client address
	for i := 0; i < 10; i++ {
		e.get("/s/old-link-"+strconv.Itoa(i), "KeqDroid/1.0", "")
	}
	short, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, "vasya-phone")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("our node's address got %d", rec.Code)
	}
}

// An address over the user's limit of addresses at once gets the servers the first time; once
// the nodes report it over the limit, its subscription shows the limit (the HWID-limit header
// tells the app why) while the user's other address keeps getting the servers.
func TestIPLimitStub(t *testing.T) {
	e := newEnv(t)
	tr := e.svc.IPs()
	tr.Confirm = 0
	tr.SetLimits(1, nil)
	email := strconv.FormatInt(e.user.ID, 10)
	if links := links(t, e.get(e.path(), "v2rayNG/1.9", "hw-1")); len(links) == 0 {
		t.Fatal("first fetch got no servers")
	}
	tr.Report(1, map[string][]string{email: {"198.51.100.1"}})
	if blocks, _ := tr.Report(1, map[string][]string{email + ".c2": {"198.51.100.1", "192.0.2.1"}}); len(blocks[e.user.ID]) != 1 {
		t.Fatalf("blocks %v", blocks)
	}
	rec := e.get(e.path(), "v2rayNG/1.9", "hw-1")
	ls := links(t, rec)
	if len(ls) != 1 || !strings.Contains(ls[0], StubUUID) || !strings.Contains(ls[0], url.PathEscape("лимит подключений: 2/1")) ||
		rec.Header().Get("x-hwid-max-devices-reached") != "true" {
		t.Fatalf("stub %v %v", ls, rec.Header())
	}
	other := httptest.NewRequest(http.MethodGet, e.path(), nil)
	other.Header.Set("User-Agent", "v2rayNG/1.9")
	other.Header.Set("x-hwid", "hw-1")
	other.RemoteAddr = "198.51.100.1:5000"
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, other)
	if ls := links(t, w); len(ls) == 0 || strings.Contains(ls[0], StubUUID) {
		t.Fatalf("the admitted address got %v", ls)
	}
}

// With no device limit an app without HWID is let in and keeps its native format with the usual
// headers, without registering a device; an explicit format or user client type still wins.
func TestNoDeviceLimitGivesLinksWithoutHWID(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDLimit, "0"); err != nil {
		t.Fatal(err)
	}
	rec := e.get(e.path(), "FlClashX/0.9", "")
	if body := rec.Body.String(); !strings.Contains(body, "proxies:") || strings.Contains(body, StubUUID) {
		t.Fatalf("an app without HWID must keep its native Mihomo format:\n%.300s", body)
	}
	h := rec.Header()
	if !strings.HasPrefix(h.Get("Subscription-Userinfo"), "upload=") || h.Get("Profile-Update-Interval") == "" || h.Get("Profile-Title") == "" {
		t.Fatalf("headers missing: %v", h)
	}
	if h.Get("x-hwid-active") != "true" || h.Get("x-hwid-not-supported") != "" {
		t.Fatalf("hwid headers: %v", h)
	}
	if devs, _ := e.svc.Devices(e.ctx, e.user.ID); len(devs) != 0 {
		t.Fatalf("a device without HWID registered: %+v", devs)
	}
	if body := e.get(e.path()+"/mihomo", "FlClashX/0.9", "").Body.String(); !strings.Contains(body, "proxies:") {
		t.Fatalf("an explicit format lost:\n%.200s", body)
	}
	if body := e.get(e.path(), "FlClashX/0.9", "hw-1").Body.String(); !strings.Contains(body, "proxies:") {
		t.Fatalf("an app with HWID lost its format:\n%.200s", body)
	}
	if body := e.get(e.path(), "Mozilla/5.0", "", "Accept", "text/html").Body.String(); !strings.Contains(body, "<html") {
		t.Fatal("a browser must still get the page")
	}

	// A limit of the user's own: 0 there, the default elsewhere.
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDLimit, "2"); err != nil {
		t.Fatal(err)
	}
	if body := e.get(e.path(), "Happ/3", "").Body.String(); !strings.Contains(body, StubUUID) {
		t.Fatal("with a device limit an app without HWID must get the stub in Happ JSON")
	}
	if ls := links(t, e.get(e.path()+"/base64", "Happ/3", "")); !strings.Contains(ls[0], StubUUID) {
		t.Fatal("with a device limit an app without HWID must get the stub")
	}
	zero := int64(0)
	if _, err := e.svc.SetUserDetails(e.ctx, actor, e.user.ID, service.UserDetailsInput{HWIDLimit: &zero}); err != nil {
		t.Fatal(err)
	}
	var happCfgs []map[string]any
	if err := json.Unmarshal(e.get(e.path(), "Happ/3", "").Body.Bytes(), &happCfgs); err != nil || len(happCfgs) != 2 || strings.Contains(e.get(e.path(), "Happ/3", "").Body.String(), StubUUID) {
		t.Fatalf("the user's own limit 0 must let Happ JSON in: %v", err)
	}
	if ls := links(t, e.get(e.path()+"/base64", "Happ/3", "")); len(ls) != 2 || strings.Contains(ls[0], StubUUID) {
		t.Fatalf("the user's own limit 0 must let it in: %v", ls)
	}
	mihomo := "mihomo"
	if _, err := e.svc.SetUserDetails(e.ctx, actor, e.user.ID, service.UserDetailsInput{ClientType: &mihomo}); err != nil {
		t.Fatal(err)
	}
	if body := e.get(e.path(), "Happ/3", "").Body.String(); !strings.Contains(body, "proxies:") {
		t.Fatalf("the user's own format lost:\n%.200s", body)
	}
}

func TestMissBanSurvivesMinuteWindow(t *testing.T) {
	e := newEnv(t)
	e.h.MaxMisses = 2
	short, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, "vasya-phone")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e.get("/s/wrong"+strconv.Itoa(i), "curl/8", "")
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 404 {
		t.Fatalf("expected ban 404, got %d", rec.Code)
	}
	// Simulate >1 minute passing since windowStart while bannedUntil is still ~1 hour away:
	// an out-of-prefix probe must NOT wipe bannedUntil.
	e.h.mu.Lock()
	for _, c := range e.h.misses {
		c.windowStart = time.Now().Add(-2 * time.Minute)
	}
	e.h.mu.Unlock()
	req := httptest.NewRequest(http.MethodDelete, "/probe", nil)
	e.h.ServeHTTP(httptest.NewRecorder(), req)
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 404 {
		t.Fatalf("ban was cleared after minute window: got %d, want 404", rec.Code)
	}
}

func TestLongTokenMissesSoftRateLimitAndPreValidation(t *testing.T) {
	e := newEnv(t)
	e.h.MaxMisses = 2
	e.h.MaxMissRate = 5

	short, err := e.svc.SetSubToken(context.Background(), actor, e.user.ID, "vasya-phone")
	if err != nil {
		t.Fatal(err)
	}
	// Long unknown tokens (>MaxMisses) must NOT set bannedUntil or ban short links.
	for i := 0; i < 4; i++ {
		longMiss := strings.Repeat("Z9a", 14) + strconv.Itoa(i)
		if rec := e.get(service.DefaultSubPrefix+longMiss, "curl/8", ""); rec.Code != 404 {
			t.Fatalf("long miss %d: got %d", i, rec.Code)
		}
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("long-token misses banned short own link: got %d", rec.Code)
	}

	// Exceeding MaxMissRate triggers soft 1-minute flood cut-off before DB lookup.
	e.get(service.DefaultSubPrefix+strings.Repeat("Q8b", 15), "curl/8", "")
	if !e.h.missRateLimited("192.0.2.1") {
		t.Fatal("expected IP to be soft rate-limited after MaxMissRate misses")
	}
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 404 {
		t.Fatalf("expected 404 while soft rate-limited, got %d", rec.Code)
	}

	// Once the 1-minute soft window rolls over, there is NO hour-long bannedUntil from long tokens.
	e.h.mu.Lock()
	for _, c := range e.h.misses {
		c.anyStart = time.Now().Add(-2 * time.Minute)
	}
	e.h.mu.Unlock()
	if rec := e.get(service.DefaultSubPrefix+short.SubToken, "Happ/3", "hw-1"); rec.Code != 200 {
		t.Fatalf("expected recovery after soft window without bannedUntil, got %d", rec.Code)
	}
}

func TestFirstConfigUsernameAcrossFormatsAndToggle(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDLimit, "0"); err != nil {
		t.Fatal(err)
	}

	// Default: enabled -> first config carries " · alice", second does not.
	wB64 := e.get(e.path(), "v2rayNG/2.2.6", "h1")
	if wB64.Code != 200 {
		t.Fatalf("base64 HTTP %d: %s", wB64.Code, wB64.Body.String())
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(wB64.Body.String()))
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected >=2 links, got %d", len(lines))
	}
	u0, err := url.Parse(lines[0])
	if err != nil {
		t.Fatal(err)
	}
	u1, err := url.Parse(lines[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u0.Fragment, " · alice") {
		t.Fatalf("first link fragment missing username: %q", u0.Fragment)
	}
	if strings.Contains(u1.Fragment, "alice") {
		t.Fatalf("second link fragment must not contain username: %q", u1.Fragment)
	}

	// Happ JSON: first config remarks has " · alice", second does not.
	wHapp := e.get(e.path(), "Happ/4.8.0", "h2")
	var happCfgs []map[string]any
	if err := json.Unmarshal(wHapp.Body.Bytes(), &happCfgs); err != nil || len(happCfgs) < 2 {
		t.Fatalf("happ JSON err=%v len=%d", err, len(happCfgs))
	}
	if r0, _ := happCfgs[0]["remarks"].(string); !strings.HasSuffix(r0, " · alice") {
		t.Fatalf("happ[0].remarks = %q, want suffix ' · alice'", r0)
	}
	if r1, _ := happCfgs[1]["remarks"].(string); strings.Contains(r1, "alice") {
		t.Fatalf("happ[1].remarks must not contain alice: %q", r1)
	}

	// Mihomo YAML: first proxy name has " · alice".
	wMihomo := e.get(e.path()+"/mihomo", "clash-verge/v2.2.3", "")
	var mDoc map[string]any
	if err := yaml.Unmarshal(wMihomo.Body.Bytes(), &mDoc); err != nil {
		t.Fatalf("mihomo YAML: %v", err)
	}
	proxies := mDoc["proxies"].([]any)
	if name, _ := proxies[0].(map[string]any)["name"].(string); !strings.HasSuffix(name, " · alice") {
		t.Fatalf("mihomo proxies[0].name = %q, want suffix ' · alice'", name)
	}

	// Karing JSON: first proxy outbound tag has " · alice".
	wKaring := e.get(e.path(), "karing/1.2.26", "h3")
	var kDoc map[string]any
	if err := json.Unmarshal(wKaring.Body.Bytes(), &kDoc); err != nil {
		t.Fatalf("karing JSON: %v", err)
	}
	kSel := kDoc["outbounds"].([]any)[0].(map[string]any)["outbounds"].([]any)
	if tag, _ := kSel[0].(string); !strings.HasSuffix(tag, " · alice") {
		t.Fatalf("karing first proxy tag = %q, want suffix ' · alice'", tag)
	}

	// Toggle off via SubBasics -> username is no longer appended.
	off := false
	basics := e.svc.SubBasicsGet(e.ctx)
	basics.FirstConfigUsername = &off
	if err := e.svc.SetSubBasics(e.ctx, actor, basics); err != nil {
		t.Fatal(err)
	}
	wOff := e.get(e.path(), "v2rayNG/2.2.6", "h1")
	rawOff, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(wOff.Body.String()))
	linesOff := strings.Split(strings.TrimSpace(string(rawOff)), "\n")
	u0Off, _ := url.Parse(linesOff[0])
	if strings.Contains(u0Off.Fragment, "alice") {
		t.Fatalf("disabled toggle still appended username: %q", u0Off.Fragment)
	}

	// Re-enable and verify refusal stub does NOT receive username.
	on := true
	basics.FirstConfigUsername = &on
	if err := e.svc.SetSubBasics(e.ctx, actor, basics); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetUserEnabled(e.ctx, actor, e.user.ID, false); err != nil {
		t.Fatal(err)
	}
	wDis := e.get(e.path(), "v2rayNG/2.2.6", "h1")
	rawDis, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(wDis.Body.String()))
	if strings.Contains(string(rawDis), "alice") {
		t.Fatalf("refusal stub must not contain username: %s", rawDis)
	}
}
