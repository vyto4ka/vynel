package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// Subscription look and response headers (docs/USER_GUIDE.md §5). Stored as JSON settings so
// they are edited in the web panel and need no migrations.
const (
	SettingSubKaringDNS     = "sub.karing_dns"        // JSON resolvers for proxy node hostnames only
	SettingSubHeaders       = "sub.headers"           // JSON []SubHeader; empty = DefaultSubHeaders
	SettingSubPage          = "sub.page"              // JSON SubPage; empty = DefaultSubPage
	SettingSubAnnounce      = "sub.announce"          // text shown by apps (announce header) and on the page
	SettingSubAnnounceURL   = "sub.announce_url"      // link of the announcement
	SettingSubPageURL       = "sub.page_url"          // profile-web-page-url; empty = the subscription page itself
	SettingSubRules         = "sub.ua_rules"          // JSON []SubRule; empty = DefaultSubRules
	SettingSubKeqDroidLinks = "sub.keqdroid_links_v1" // "1" once untouched KeqDroid xray default moved to base64
	SettingSubKeqDroidMacOS = "sub.keqdroid_macos_v1" // "1" once untouched KeqDroid app platforms gained macos
	SettingSubHappKeqwrtV1  = "sub.happ_keqwrt_v1"    // "1" once untouched rules split out Happ JSON and added keqwrt
	SettingSubFirstUsername = "sub.first_username"    // "false" disables appending username to the first config remark (default: true)
)

// SubRule maps a User-Agent to a subscription format; the first enabled match wins.
type SubRule struct {
	Pattern string `json:"pattern"` // regexp on the User-Agent
	Format  string `json:"format"`  // base64 | mihomo | singbox | karing | happ | xray | html
	Enabled bool   `json:"enabled"`
	Note    string `json:"note,omitempty"`
	// Template is the client's own config to put the servers into (Mihomo YAML, sing-box JSON,
	// Happ JSON or Xray JSON, as in Remnawave); "" = the panel's own, with the subscription routing.
	Template string `json:"template,omitempty"`
}

// SubFormats are the formats a rule may pick.
var SubFormats = []string{"base64", "mihomo", "singbox", "karing", "happ", "xray", "html"}

const (
	legacyXrayAppsPattern = `(?i)happ|v2raytun|v2rayn|v2rayng|streisand|hiddify|incy|shadowrocket|nekobox|nekoray|v2box|foxray`
	xrayAppsPattern       = `(?i)v2raytun|v2rayn|v2rayng|streisand|hiddify|incy|shadowrocket|nekobox|nekoray|v2box|foxray`
)

// DefaultSubRules are the built-in rules (docs/ARCHITECTURE.md §8.3).
func DefaultSubRules() []SubRule {
	return []SubRule{
		{Pattern: `(?i)keqdroid|keqdis`, Format: "base64", Enabled: true, Note: "KeqDroid"},
		{Pattern: `(?i)keqwrt`, Format: "base64", Enabled: true, Note: "keqwrt"},
		{Pattern: `(?i)\bhapp\b`, Format: "happ", Enabled: true, Note: "Happ"},
		{Pattern: `(?i)karing`, Format: "karing", Enabled: true, Note: "Karing"},
		{Pattern: `(?i)clash|mihomo|stash|flclash|koala`, Format: "mihomo", Enabled: true, Note: "Clash / Mihomo"},
		{Pattern: `(?i)sing-?box|\bSF[AIMT]\b`, Format: "singbox", Enabled: true, Note: "sing-box"},
		{Pattern: xrayAppsPattern, Format: "base64", Enabled: true, Note: "Xray-приложения"},
	}
}

const oldKeqdroidNote = "KeqDroid лучше всего читает ссылки vless://"

// oldRuleNotes are notes of the built-in rules before they became client names (the
// «Клиенты» switcher shows them): saved ones are renamed, the admin's own are left alone.
var oldRuleNotes = map[string]string{
	oldKeqdroidNote: "KeqDroid",
	"KeqDroid: полный конфиг Xray с маршрутами и DNS":               "KeqDroid",
	"Karing сам собирает sing-box из ссылок; XHTTP ему не отдаётся": "Karing",
	"Clash-клиенты":             "Clash / Mihomo",
	"sing-box и его приложения": "sing-box",
	"Приложения на ядре Xray":   "Xray-приложения",
}

// migrateKeqDroidRule moves an untouched KeqDroid rule saved with the previous Xray JSON default
// to base64 VLESS links once (guarded by SettingSubKeqDroidLinks so later admin choices stick).
// Karing's unchanged built-in links rule moves to its import format with remote rule sets.
// The built-in rules' old notes become short client names.
func migrateKeqDroidRule(ctx context.Context, q store.DBTX) error {
	migrated, _, err := store.GetSetting(ctx, q, SettingSubKeqDroidLinks)
	if err != nil {
		return err
	}
	raw, ok, err := store.GetSetting(ctx, q, SettingSubRules)
	if err != nil {
		return err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		if migrated != "1" {
			return store.SetSetting(ctx, q, SettingSubKeqDroidLinks, "1")
		}
		return nil
	}
	var rs []SubRule
	if json.Unmarshal([]byte(raw), &rs) != nil {
		return nil
	}
	changed := false
	for i := range rs {
		if rs[i].Pattern == `(?i)karing` && rs[i].Format == "base64" && rs[i].Template == "" &&
			(rs[i].Note == "Karing" || rs[i].Note == "Karing сам собирает sing-box из ссылок; XHTTP ему не отдаётся") {
			rs[i].Format, changed = "karing", true
		}
		if migrated != "1" && rs[i].Pattern == `(?i)keqdroid|keqdis` && rs[i].Format == "xray" && strings.TrimSpace(rs[i].Template) == "" &&
			(rs[i].Note == "KeqDroid" || rs[i].Note == "KeqDroid: полный конфиг Xray с маршрутами и DNS" || rs[i].Note == oldKeqdroidNote) {
			rs[i].Format, changed = "base64", true
		}
		if name, ok := oldRuleNotes[rs[i].Note]; ok {
			rs[i].Note, changed = name, true
		}
	}
	if changed {
		b, _ := json.Marshal(rs)
		if err := store.SetSetting(ctx, q, SettingSubRules, string(b)); err != nil {
			return err
		}
	}
	if migrated != "1" {
		return store.SetSetting(ctx, q, SettingSubKeqDroidLinks, "1")
	}
	return nil
}

// migrateHappAndKeqwrtRules splits an untouched combined Xray-apps rule so Happ gets its own
// client entry in Happ JSON format and adds keqwrt (links) once, leaving custom admin rules alone.
func migrateHappAndKeqwrtRules(ctx context.Context, q store.DBTX) error {
	migrated, _, err := store.GetSetting(ctx, q, SettingSubHappKeqwrtV1)
	if err != nil || migrated == "1" {
		return err
	}
	raw, ok, err := store.GetSetting(ctx, q, SettingSubRules)
	if err != nil {
		return err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return store.SetSetting(ctx, q, SettingSubHappKeqwrtV1, "1")
	}
	var rs []SubRule
	if json.Unmarshal([]byte(raw), &rs) != nil {
		return store.SetSetting(ctx, q, SettingSubHappKeqwrtV1, "1")
	}
	hasKeqwrt, hasOwnHapp := false, false
	keqIdx, legacyIdx := -1, -1
	for i, r := range rs {
		re, err := regexp.Compile(r.Pattern)
		if err == nil && re.MatchString("keqwrt/0.2.2 (Xray)") {
			hasKeqwrt = true
		}
		if r.Pattern == `(?i)keqdroid|keqdis` && keqIdx < 0 {
			keqIdx = i
		}
		isLegacyCombined := r.Pattern == legacyXrayAppsPattern && r.Format == "base64" &&
			strings.TrimSpace(r.Template) == "" && (r.Note == "Xray-приложения" || r.Note == "Приложения на ядре Xray")
		if isLegacyCombined && legacyIdx < 0 {
			legacyIdx = i
			continue
		}
		if err == nil && re.MatchString("Happ/4.8.0") {
			hasOwnHapp = true
		}
	}
	changed := false
	if legacyIdx >= 0 {
		rs[legacyIdx].Pattern = xrayAppsPattern
		changed = true
		if !hasOwnHapp {
			insertAt := legacyIdx
			if keqIdx >= 0 && keqIdx < legacyIdx {
				insertAt = keqIdx + 1
			}
			rs = slices.Insert(rs, insertAt, SubRule{Pattern: `(?i)\bhapp\b`, Format: "happ", Enabled: true, Note: "Happ"})
			if legacyIdx >= insertAt {
				legacyIdx++
			}
		}
	}
	// Only add keqwrt automatically when updating a standard rule set (with KeqDroid or Xray-приложения),
	// so focused single-rule lists are not bloated with extra entries.
	if !hasKeqwrt && (keqIdx >= 0 || legacyIdx >= 0) {
		insertAt := 0
		if keqIdx >= 0 {
			insertAt = keqIdx + 1
		}
		rs = slices.Insert(rs, insertAt, SubRule{Pattern: `(?i)keqwrt`, Format: "base64", Enabled: true, Note: "keqwrt"})
		changed = true
	}
	if changed {
		b, _ := json.Marshal(rs)
		if err := store.SetSetting(ctx, q, SettingSubRules, string(b)); err != nil {
			return err
		}
	}
	return store.SetSetting(ctx, q, SettingSubHappKeqwrtV1, "1")
}

// migrateKeqDroidMacOS adds macOS to an untouched saved KeqDroid entry in sub.page once
// (guarded by SettingSubKeqDroidMacOS so later admin edits to platforms are preserved).
func migrateKeqDroidMacOS(ctx context.Context, q store.DBTX) error {
	migrated, _, err := store.GetSetting(ctx, q, SettingSubKeqDroidMacOS)
	if err != nil || migrated == "1" {
		return err
	}
	raw, ok, err := store.GetSetting(ctx, q, SettingSubPage)
	if err != nil {
		return err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return store.SetSetting(ctx, q, SettingSubKeqDroidMacOS, "1")
	}
	var p SubPage
	if json.Unmarshal([]byte(raw), &p) != nil {
		return store.SetSetting(ctx, q, SettingSubKeqDroidMacOS, "1")
	}
	changed := false
	for i := range p.Apps {
		if p.Apps[i].ID == "keqdroid" && slices.Equal(p.Apps[i].Platforms, []string{"android", "windows", "linux"}) {
			p.Apps[i].Platforms = []string{"android", "windows", "macos", "linux"}
			changed = true
		}
	}
	if changed {
		b, _ := json.Marshal(p)
		if err := store.SetSetting(ctx, q, SettingSubPage, string(b)); err != nil {
			return err
		}
	}
	return store.SetSetting(ctx, q, SettingSubKeqDroidMacOS, "1")
}

// SubRules returns the configured User-Agent rules (the defaults until changed).
func (s *Service) SubRules(ctx context.Context) ([]SubRule, error) {
	raw, err := s.Setting(ctx, SettingSubRules, "")
	if err != nil || strings.TrimSpace(raw) == "" {
		return DefaultSubRules(), err
	}
	var rs []SubRule
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		return DefaultSubRules(), nil
	}
	return rs, nil
}

// CheckSubRules validates rules (also used for unsaved tests).
func CheckSubRules(rs []SubRule) error {
	for i := range rs {
		r := &rs[i]
		r.Pattern = strings.TrimSpace(r.Pattern)
		if r.Pattern == "" {
			return invalid("строка %d: пустой User-Agent", i+1)
		}
		if _, err := regexp.Compile(r.Pattern); err != nil {
			return invalid("строка %d, User-Agent %q — неверное регулярное выражение: %v", i+1, r.Pattern, err)
		}
		if !slices.Contains(SubFormats, r.Format) {
			return invalid("строка %d: неизвестный формат %q", i+1, r.Format)
		}
		if strings.TrimSpace(r.Template) == "" {
			r.Template = ""
		} else if err := CheckClientTemplate(r.Format, r.Template); err != nil {
			return InField(fmt.Sprintf("строка %d (%s), «Свой шаблон»", i+1, firstNonEmpty(r.Note, r.Pattern)), err)
		}
	}
	return nil
}

// SetSubRules validates and stores the rules; nil restores the defaults.
func (s *Service) SetSubRules(ctx context.Context, actor Actor, rs []SubRule) error {
	if rs == nil {
		return s.SetSetting(ctx, actor, SettingSubRules, "")
	}
	if err := CheckSubRules(rs); err != nil {
		return err
	}
	b, _ := json.Marshal(rs)
	return s.SetSetting(ctx, actor, SettingSubRules, string(b))
}

// SubHeader is one response header of subscriptions. Value may contain {variables}
// (see SubVariables); a header whose value renders empty is not sent.
type SubHeader struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Base64  bool   `json:"base64"`  // send "base64:<value in base64>": UTF-8 text survives every client
	Clients string `json:"clients"` // regexp on the User-Agent; empty = every client
	Enabled bool   `json:"enabled"`
	Note    string `json:"note,omitempty"`
}

// SubApp is a button on the subscription page. Link may contain {url}, {url_enc}, {url_b64},
// {title_url}.
type SubApp struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Link      string            `json:"link"`
	Download  string            `json:"download"`            // where to get the app (optional)
	Downloads map[string]string `json:"downloads,omitempty"` // per-OS download links (ios, android, windows, macos, linux)
	Platforms []string          `json:"platforms"`           // android, ios, windows, macos, linux
	Enabled   bool              `json:"enabled"`
	Note      string            `json:"note,omitempty"`
}

// DownloadForOS returns the OS-specific download link when set, falling back to Download.
func (a SubApp) DownloadForOS(osName string) string {
	if osName != "" && len(a.Downloads) > 0 {
		if u := strings.TrimSpace(a.Downloads[osName]); u != "" {
			return u
		}
	}
	return strings.TrimSpace(a.Download)
}

// SubPage is the look of the subscription page opened in a browser.
type SubPage struct {
	Heading          string   `json:"heading"`      // empty = sub.title
	Description      string   `json:"description"`  // under the heading
	Instructions     string   `json:"instructions"` // how to connect
	Footer           string   `json:"footer"`
	Theme            string   `json:"theme"`  // auto | dark | light
	Accent           string   `json:"accent"` // #rrggbb
	ShowQR           bool     `json:"showQr"`
	ShowTraffic      bool     `json:"showTraffic"`
	ShowChart        *bool    `json:"showChart,omitempty"`
	ShowDevices      *bool    `json:"showDevices,omitempty"`
	ShowInstructions *bool    `json:"showInstructions,omitempty"`
	ShowLocations    *bool    `json:"showLocations,omitempty"`
	LogoURL          string   `json:"logoUrl,omitempty"`
	InviteTemplate   string   `json:"inviteTemplate,omitempty"`
	Apps             []SubApp `json:"apps"`
}

// ShowChartEnabled reports whether the daily traffic chart is shown on the subscription page (default: true).
func (p SubPage) ShowChartEnabled() bool {
	return p.ShowChart == nil || *p.ShowChart
}

// ShowDevicesEnabled reports whether the devices block is shown on the subscription page (default: true).
func (p SubPage) ShowDevicesEnabled() bool {
	return p.ShowDevices == nil || *p.ShowDevices
}

// ShowInstructionsEnabled reports whether the setup instructions block is shown on the subscription page (default: true).
func (p SubPage) ShowInstructionsEnabled() bool {
	return p.ShowInstructions == nil || *p.ShowInstructions
}

// ShowLocationsEnabled reports whether the available locations list is shown on the subscription page (default: false).
func (p SubPage) ShowLocationsEnabled() bool {
	return p.ShowLocations != nil && *p.ShowLocations
}

// SubBasics are the plain subscription settings used by headers and the page.
type SubBasics struct {
	KaringDNS           []string `json:"karingDns"`
	Title               string   `json:"title"`
	UpdateHours         int      `json:"updateHours"`
	SupportURL          string   `json:"supportUrl"`
	Announce            string   `json:"announce"`
	AnnounceURL         string   `json:"announceUrl"`
	PageURL             string   `json:"pageUrl"`
	FirstConfigUsername *bool    `json:"firstConfigUsername,omitempty"`
}

// FirstUsernameEnabled reports whether the user's username is appended to the first config remark (default: true).
func (b SubBasics) FirstUsernameEnabled() bool {
	return b.FirstConfigUsername == nil || *b.FirstConfigUsername
}

// SubVariable documents a {variable} for the UI.
type SubVariable struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Example     string `json:"example"`
}

// SubVariables are the variables header values and app links may use.
var SubVariables = []SubVariable{
	{"title", "Название подписки (Основное → Название)", "VPN"},
	{"username", "Имя пользователя", "vasya"},
	{"upload", "Отдано байт (всегда 0: учитывается общий трафик)", "0"},
	{"download", "Использовано байт за период", "1073741824"},
	{"total", "Лимит трафика в байтах, 0 — без лимита", "107374182400"},
	{"expire", "Окончание подписки, unix-время, 0 — бессрочно", "1767225600"},
	{"used", "Использовано, по-человечески", "1.0 ГБ"},
	{"limit", "Лимит, по-человечески", "100 ГБ"},
	{"expire_date", "Дата окончания", "01.01.2026"},
	{"days_left", "Дней до окончания", "30"},
	{"status", "Статус подписки", "активна"},
	{"update_hours", "Интервал обновления в часах", "12"},
	{"support_url", "Ссылка на поддержку", "https://t.me/support"},
	{"announce", "Объявление", "Профилактика в субботу"},
	{"announce_url", "Ссылка объявления", "https://t.me/news"},
	{"sub_url", "Ссылка подписки пользователя", "https://example.com/s/…"},
	{"page_url", "Страница для «открыть в браузере» (Основное → Страница)", "https://example.com/s/…"},
	{"url", "То же, что sub_url (для ссылок приложений)", "https://example.com/s/…"},
	{"url_enc", "Ссылка подписки, закодированная для ?url=", "https%3A%2F%2F…"},
	{"url_mihomo_enc", "Ссылка подписки с суффиксом /mihomo, закодированная для ?url=", "https%3A%2F%2F…%2Fmihomo"},
	{"url_b64", "Ссылка подписки в base64", "aHR0cHM6Ly9…"},
	{"title_url", "Название, закодированное для URL", "VPN"},
	{"title_query", "Название подписки для параметра URL", "VPN"},
	{"karing_dns", "DNS адресов серверов Karing (параметр URL)", "udp%3A%2F%2F8.8.8.8"},
	{"happ_routing", "Профиль маршрутизации Happ", "happ://routing/onadd/…"},
}

// SubHeaderPreset is a header from the catalog with a hint where it works.
type SubHeaderPreset struct {
	SubHeader
	Apps        string `json:"apps"` // which clients read it
	Description string `json:"description"`
}

// Clients matching in the catalog; the User-Agents come from the apps themselves.
const (
	uaHapp     = `(?i)\bhapp\b`
	uaIncy     = `(?i)\bincy\b`
	uaHappI    = `(?i)\b(happ|incy)\b`
	uaHappKeq  = `(?i)\b(happ|incy|keqdroid|keqdis)\b`
	uaV2T      = `(?i)v2raytun`
	uaClash    = `(?i)clash|mihomo|stash|flclash|koala`
	uaFlClashX = `(?i)flclashx`
)

// SubHeaderCatalog lists the headers popular clients understand. The first ones are the
// defaults (enabled); the rest are switched on when needed.
var SubHeaderCatalog = []SubHeaderPreset{
	{SubHeader{Name: "Subscription-Userinfo", Value: "upload={upload}; download={download}; total={total}; expire={expire}", Enabled: true},
		"все: Happ, v2RayTun, Hiddify, KeqDroid, Clash, Streisand, Shadowrocket, Karing…", "Трафик и дата окончания в приложении"},
	{SubHeader{Name: "Profile-Title", Value: "{title}", Base64: true, Enabled: true},
		"Happ, v2RayTun, Hiddify, KeqDroid, INCY, Streisand, Karing", "Название подписки в приложении"},
	{SubHeader{Name: "Profile-Update-Interval", Value: "{update_hours}", Enabled: true},
		"все", "Как часто приложение само обновляет подписку, часов"},
	{SubHeader{Name: "Support-Url", Value: "{support_url}", Enabled: true},
		"Happ, v2RayTun, Hiddify, KeqDroid, INCY", "Кнопка «поддержка» в приложении"},
	{SubHeader{Name: "Profile-Web-Page-Url", Value: "{page_url}", Enabled: true},
		"Happ, v2RayTun, Hiddify, KeqDroid, Clash Verge, FlClash", "Кнопка «открыть в браузере»"},
	{SubHeader{Name: "Announce", Value: "{announce}", Base64: true, Enabled: true},
		"Happ, v2RayTun, KeqDroid, INCY", "Объявление вверху приложения (Основное → Объявление)"},
	{SubHeader{Name: "Announce-Url", Value: "{announce_url}", Enabled: true},
		"Happ, v2RayTun", "Ссылка при нажатии на объявление"},
	{SubHeader{Name: "Content-Disposition", Value: "attachment; filename*=UTF-8''{title_url}", Clients: uaClash, Enabled: true},
		"Clash, Mihomo, FlClash, Stash", "Имя профиля в Clash-клиентах"},

	{SubHeader{Name: "Update-Always", Value: "true", Clients: uaV2T},
		"v2RayTun", "Обновлять подписку при каждом открытии приложения"},
	{SubHeader{Name: "Network-Filter", Value: "true", Clients: uaV2T},
		"v2RayTun", "Фильтровать серверы с метками LTE / WiFi по типу сети"},
	{SubHeader{Name: "Hide-Settings", Value: "1", Clients: uaHappI},
		"Happ, INCY", "Скрыть настройки серверов (адрес, ключи) от пользователя"},
	{SubHeader{Name: "Routing", Value: "happ://routing/onadd/…", Clients: `(?i)\b(happ|incy|keqdroid|keqdis)\b|v2raytun`},
		"Happ, INCY, KeqDroid 0.34+, v2RayTun", "Свой профиль вместо маршрутов панели. Выключенная строка отключает автоматический Routing"},
	{SubHeader{Name: "Routing-Enable", Value: "true", Clients: uaHapp},
		"Happ", "Включить присланную маршрутизацию"},
	{SubHeader{Name: "No-Limit-Xhttp-Enabled", Value: "1", Clients: uaHappI},
		"Happ, INCY (iOS)", "Снимает ограничения XHTTP на iOS и снижает риск OOM NetworkExtension"},
	{SubHeader{Name: "ProviderID", Value: "", Clients: uaHappI},
		"Happ, INCY", "ID провайдера из кабинета Happ: открывает расширенные заголовки"},
	{SubHeader{Name: "Notification-Subs-Expire", Value: "1", Clients: uaHappKeq},
		"Happ, INCY, KeqDroid", "Напоминать об окончании подписки"},
	{SubHeader{Name: "Sub-Expire", Value: "1", Clients: uaHapp},
		"Happ", "Показывать плашку, когда подписка истекает"},
	{SubHeader{Name: "Sub-Expire-Button-Link", Value: "{support_url}", Clients: uaHapp},
		"Happ", "Куда ведёт кнопка на плашке об окончании (продление)"},
	{SubHeader{Name: "Sub-Info-Text", Value: "", Clients: uaHapp},
		"Happ", "Текст информационной плашки"},
	{SubHeader{Name: "Sub-Info-Color", Value: "blue", Clients: uaHapp},
		"Happ", "Цвет плашки: blue, green, red"},
	{SubHeader{Name: "Sub-Info-Button-Text", Value: "", Clients: uaHapp},
		"Happ", "Текст кнопки на плашке"},
	{SubHeader{Name: "Sub-Info-Button-Link", Value: "", Clients: uaHapp},
		"Happ", "Ссылка кнопки на плашке"},
	{SubHeader{Name: "Subscription-Always-Hwid-Enable", Value: "1", Clients: uaHapp},
		"Happ", "Всегда отправлять HWID (нужно для лимита устройств)"},
	{SubHeader{Name: "Ping-Type", Value: "proxy", Clients: uaHapp},
		"Happ", "Как мерить пинг: proxy, proxy-head, tcp, icmp"},
	{SubHeader{Name: "Subscription-Autoconnect", Value: "1", Clients: uaHapp},
		"Happ", "Подключаться сразу после добавления подписки"},
	{SubHeader{Name: "Subscription-Autoconnect-Type", Value: "lowestdelay", Clients: uaHapp},
		"Happ", "К какому серверу: lastused или lowestdelay"},
	{SubHeader{Name: "Color-Profile", Value: "", Clients: uaHapp},
		"Happ", "Цветовая тема приложения (JSON из документации Happ)"},
	{SubHeader{Name: "Fallback-Url", Value: "", Clients: uaHappKeq},
		"Happ, INCY, KeqDroid", "Запасной адрес подписки, если основной недоступен"},
	{SubHeader{Name: "New-Url", Value: "", Clients: uaHappKeq},
		"Happ, INCY, KeqDroid", "Переезд: приложение заменит адрес подписки на этот"},
	{SubHeader{Name: "New-Domain", Value: "", Clients: uaHappKeq},
		"Happ, INCY, KeqDroid", "Переезд домена подписки без смены пути и токена"},
	{SubHeader{Name: "Socks-Auth-Mode", Value: "", Clients: uaHapp},
		"Happ", "Пароль на локальный SOCKS (чтобы другие приложения не узнали адрес сервера)"},
	{SubHeader{Name: "Per-App-Proxy-Mode", Value: "bypass", Clients: uaHapp},
		"Happ", "Раздельное туннелирование: on (только список) или bypass (кроме списка)"},
	{SubHeader{Name: "Per-App-Proxy-List", Value: "", Clients: uaHapp},
		"Happ", "Список приложений через запятую (com.example.app)"},
	{SubHeader{Name: "Tun-Mode", Value: "", Clients: uaHapp},
		"Happ", "Режим TUN (значение из документации Happ)"},
	{SubHeader{Name: "flclashx-view", Value: "card", Clients: uaFlClashX},
		"FlClashX", "Режим отображения профиля во FlClashX: card или compact"},
	{SubHeader{Name: "flclashx-servicename", Value: "{title}", Clients: uaFlClashX},
		"FlClashX", "Название сервиса на карточке во FlClashX"},
	{SubHeader{Name: "flclashx-newdomain", Value: "", Clients: uaFlClashX},
		"FlClashX", "Переезд домена подписки во FlClashX"},
}

// DefaultSubHeaders are the headers sent when none are configured.
func DefaultSubHeaders() []SubHeader {
	var out []SubHeader
	for _, p := range SubHeaderCatalog {
		if p.Enabled {
			out = append(out, p.SubHeader)
		}
	}
	return out
}

// SubAppCatalog lists known apps; the enabled ones form the default page.
var SubAppCatalog = []SubApp{
	{
		ID: "keqdroid", Name: "KeqDroid", Link: "keqdroid://install-config?url={url_enc}",
		Download:  "https://github.com/Lemonochka/keqdroid/releases/latest",
		Platforms: []string{"android", "windows", "macos", "linux"}, Enabled: true,
		Note: "Рекомендуем: маршруты, HWID, объявления",
	},
	{
		ID: "happ", Name: "Happ", Link: "happ://add/{url}",
		Download: "https://www.happ.su/",
		Downloads: map[string]string{
			"ios":     "https://apps.apple.com/app/happ-proxy-utility/id6504287215",
			"android": "https://play.google.com/store/apps/details?id=com.happproxy",
			"windows": "https://github.com/Happ-proxy/happ-desktop/releases/latest",
			"macos":   "https://github.com/Happ-proxy/happ-desktop/releases/latest",
			"linux":   "https://github.com/Happ-proxy/happ-desktop/releases/latest",
		},
		Platforms: []string{"android", "ios", "windows", "macos", "linux"}, Enabled: true,
	},
	{
		ID: "v2raytun", Name: "v2RayTun", Link: "v2raytun://import/{url}",
		Download: "https://v2raytun.com/",
		Downloads: map[string]string{
			"ios":     "https://apps.apple.com/app/v2raytun/id6476628951",
			"android": "https://play.google.com/store/apps/details?id=com.v2raytun.android",
			"macos":   "https://apps.apple.com/app/v2raytun/id6476628951",
			"windows": "https://v2raytun.com/",
		},
		Platforms: []string{"android", "ios", "windows", "macos"}, Enabled: true,
	},
	{
		ID: "hiddify", Name: "Hiddify", Link: "hiddify://import/{url}#{title_url}",
		Download: "https://github.com/hiddify/hiddify-app/releases/latest",
		Downloads: map[string]string{
			"ios":     "https://apps.apple.com/app/hiddify-proxy-vpn/id6596777532",
			"android": "https://play.google.com/store/apps/details?id=app.hiddify.com",
			"windows": "https://github.com/hiddify/hiddify-app/releases/latest",
			"macos":   "https://github.com/hiddify/hiddify-app/releases/latest",
			"linux":   "https://github.com/hiddify/hiddify-app/releases/latest",
		},
		Platforms: []string{"android", "ios", "windows", "macos", "linux"}, Enabled: true,
	},
	{
		ID: "streisand", Name: "Streisand", Link: "streisand://import/{url}#{title_url}",
		Download: "https://apps.apple.com/app/streisand/id6450534064",
		Downloads: map[string]string{
			"ios":   "https://apps.apple.com/app/streisand/id6450534064",
			"macos": "https://apps.apple.com/app/streisand/id6450534064",
		},
		Platforms: []string{"ios", "macos"}, Enabled: true,
	},
	{
		ID: "clash", Name: "Clash / Mihomo", Link: "clash://install-config?url={url_enc}",
		Download: "https://github.com/clash-verge-rev/clash-verge-rev/releases/latest",
		Downloads: map[string]string{
			"android": "https://github.com/MetaCubeX/ClashMetaForAndroid/releases/latest",
			"windows": "https://github.com/clash-verge-rev/clash-verge-rev/releases/latest",
			"macos":   "https://github.com/clash-verge-rev/clash-verge-rev/releases/latest",
			"linux":   "https://github.com/clash-verge-rev/clash-verge-rev/releases/latest",
		},
		Platforms: []string{"android", "windows", "macos", "linux"}, Enabled: true,
	},
	{
		ID: "v2rayng", Name: "v2rayNG", Link: "v2rayng://install-config?url={url_enc}&name={title_query}",
		Download: "https://github.com/2dust/v2rayNG/releases/latest",
		Downloads: map[string]string{
			"android": "https://github.com/2dust/v2rayNG/releases/latest",
		},
		Platforms: []string{"android"}, Enabled: true,
	},
	{
		ID: "v2rayn", Name: "v2rayN", Link: "",
		Download:  "https://github.com/2dust/v2rayN/releases/latest",
		Platforms: []string{"windows", "linux", "macos"},
	},
	{
		ID: "flclashx", Name: "FlClashX", Link: "flclashx://install-config?url={url_mihomo_enc}",
		Download:  "https://github.com/pluralplay/FlClashX/releases/latest",
		Platforms: []string{"android", "windows", "macos", "linux"},
	},
	{
		ID: "karing", Name: "Karing", Link: DefaultKaringLink,
		Download: "https://karing.app/",
		Downloads: map[string]string{
			"ios":     "https://apps.apple.com/app/karing/id6472431552",
			"android": "https://github.com/KaringX/karing/releases/latest",
			"windows": "https://github.com/KaringX/karing/releases/latest",
			"macos":   "https://apps.apple.com/app/karing/id6472431552",
			"linux":   "https://github.com/KaringX/karing/releases/latest",
		},
		Platforms: []string{"android", "ios", "windows", "macos", "linux"},
	},
	{
		ID: "singbox", Name: "sing-box", Link: "sing-box://import-remote-profile?url={url_enc}#{title_url}",
		Download: "https://sing-box.sagernet.org/",
		Downloads: map[string]string{
			"ios":     "https://apps.apple.com/app/sing-box-vt/id6673731168",
			"macos":   "https://apps.apple.com/app/sing-box-vt/id6673731168",
			"android": "https://play.google.com/store/apps/details?id=io.nekohasekai.sfa",
		},
		Platforms: []string{"android", "ios", "macos"},
	},
	{
		ID: "shadowrocket", Name: "Shadowrocket", Link: "sub://{url_b64}",
		Download: "https://apps.apple.com/app/shadowrocket/id932747118",
		Downloads: map[string]string{
			"ios": "https://apps.apple.com/app/shadowrocket/id932747118",
		},
		Platforms: []string{"ios"},
	},
}

func cloneSubApp(a SubApp) SubApp {
	a.Platforms = slices.Clone(a.Platforms)
	a.Downloads = maps.Clone(a.Downloads)
	return a
}

// DefaultSubPage is the page used when none is configured.
func DefaultSubPage() SubPage {
	apps := make([]SubApp, len(SubAppCatalog))
	for i, a := range SubAppCatalog {
		apps[i] = cloneSubApp(a)
	}
	return SubPage{
		Description:  "",
		Instructions: "",
		Theme:        "dark",
		Accent:       "#39c5bb",
		ShowQR:       true,
		ShowTraffic:  true,
		Apps:         apps,
	}
}

// SubHeaders returns the configured headers (the defaults until changed).
func (s *Service) SubHeaders(ctx context.Context) ([]SubHeader, error) {
	raw, err := s.Setting(ctx, SettingSubHeaders, "")
	if err != nil || strings.TrimSpace(raw) == "" {
		return DefaultSubHeaders(), err
	}
	var hs []SubHeader
	if err := json.Unmarshal([]byte(raw), &hs); err != nil {
		return DefaultSubHeaders(), nil
	}
	return hs, nil
}

var headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")

// reservedHeaders are set by the server itself.
var reservedHeaders = map[string]bool{
	"content-type": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"set-cookie": true, "cache-control": true, "date": true, "server": true, "keep-alive": true,
}

// SetSubHeaders validates and stores the headers; nil restores the defaults.
func (s *Service) SetSubHeaders(ctx context.Context, actor Actor, hs []SubHeader) error {
	if hs == nil {
		return s.SetSetting(ctx, actor, SettingSubHeaders, "")
	}
	if err := CheckSubHeaders(hs); err != nil {
		return err
	}
	b, _ := json.Marshal(hs)
	return s.SetSetting(ctx, actor, SettingSubHeaders, string(b))
}

// CheckSubHeaders validates and tidies headers; errors name the line of the table.
func CheckSubHeaders(hs []SubHeader) error {
	seen := map[string]bool{}
	for i := range hs {
		h := &hs[i]
		h.Name = strings.TrimSpace(h.Name)
		if !headerNameRe.MatchString(h.Name) {
			return invalid("строка %d, «Имя заголовка» %q: только латиница, цифры и -", i+1, h.Name)
		}
		if reservedHeaders[strings.ToLower(h.Name)] {
			return invalid("строка %d: заголовок %s сервер ставит сам", i+1, h.Name)
		}
		key := strings.ToLower(h.Name) + "|" + h.Clients
		if h.Enabled && seen[key] {
			return invalid("строка %d: заголовок %s уже есть для тех же приложений", i+1, h.Name)
		}
		seen[key] = h.Enabled || seen[key]
		h.Value = strings.NewReplacer("\r", "", "\n", " ").Replace(h.Value)
		if h.Clients != "" {
			if _, err := regexp.Compile(h.Clients); err != nil {
				return invalid("строка %d (%s), «Каким приложениям» — неверное регулярное выражение: %v", i+1, h.Name, err)
			}
		}
	}
	return nil
}

// SubPage returns the page config (the default until changed). Apps added to the catalog
// later are appended (disabled) so they show up in the editor.
func (s *Service) SubPage(ctx context.Context) (SubPage, error) {
	raw, err := s.Setting(ctx, SettingSubPage, "")
	if err != nil || strings.TrimSpace(raw) == "" {
		return DefaultSubPage(), err
	}
	p := DefaultSubPage()
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return DefaultSubPage(), nil
	}
	have := map[string]bool{}
	for i := range p.Apps {
		a := &p.Apps[i]
		// Upgrade only the exact former built-in link; custom links stay untouched.
		if a.ID == "karing" {
			a.Link = upgradeKaringLink(a.Link)
		}
		have[a.ID] = true
	}
	for _, a := range SubAppCatalog {
		if !have[a.ID] {
			next := cloneSubApp(a)
			next.Enabled = false
			p.Apps = append(p.Apps, next)
		}
	}
	return p, nil
}

var accentRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// SetSubPage validates and stores the page config; nil restores the default.
func (s *Service) SetSubPage(ctx context.Context, actor Actor, p *SubPage) error {
	if p == nil {
		return s.SetSetting(ctx, actor, SettingSubPage, "")
	}
	if err := CheckSubPage(p); err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	return s.SetSetting(ctx, actor, SettingSubPage, string(b))
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validHTTPSURL(s string) bool {
	if s == "" || hasControlRune(s) || strings.ContainsAny(s, " \t") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && strings.EqualFold(u.Scheme, "https") && u.Host != ""
}

func validDownloadURL(s string) bool {
	if s == "" || hasControlRune(s) {
		return false
	}
	low := strings.ToLower(s)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Host != ""
}

// CheckSubPage validates a page config (also used for unsaved previews).
func CheckSubPage(p *SubPage) error {
	switch p.Theme {
	case "":
		p.Theme = "dark"
	case "auto", "dark", "light":
	default:
		return invalid("«Страница», «Тема»: авто, тёмная или светлая")
	}
	if p.Accent == "" {
		p.Accent = "#39c5bb"
	}
	if !accentRe.MatchString(p.Accent) {
		return invalid("«Страница», «Акцентный цвет» %q: нужен цвет вида #39c5bb", p.Accent)
	}
	if hasControlRune(p.LogoURL) {
		return invalid("%s: нужна ссылка вида https://example.com", "logoUrl")
	}
	p.LogoURL = strings.TrimSpace(p.LogoURL)
	if p.LogoURL != "" && !validHTTPSURL(p.LogoURL) {
		return invalid("%s: нужна ссылка вида https://example.com", "logoUrl")
	}
	ids := map[string]bool{}
	for i := range p.Apps {
		a := &p.Apps[i]
		a.Name = strings.TrimSpace(a.Name)
		if a.Name == "" {
			return invalid("«Приложения», строка %d: пустое «Название»", i+1)
		}
		if a.ID == "" {
			a.ID = strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(a.Name, "-"))
		}
		if ids[a.ID] {
			a.ID += "-" + strconv.Itoa(i)
		}
		ids[a.ID] = true
		link := strings.ToLower(strings.TrimSpace(a.Link))
		if strings.HasPrefix(link, "javascript:") || strings.HasPrefix(link, "data:") {
			return invalid("«Приложения», строка %d (%s), «Ссылка «Добавить»»: такие ссылки запрещены", i+1, a.Name)
		}
		if hasControlRune(a.Download) {
			return invalid("«Приложения», строка %d (%s), «Где скачать»: ссылка должна начинаться с https://", i+1, a.Name)
		}
		a.Download = strings.TrimSpace(a.Download)
		if a.Download != "" && !validDownloadURL(a.Download) {
			return invalid("«Приложения», строка %d (%s), «Где скачать»: ссылка должна начинаться с https://", i+1, a.Name)
		}
		if len(a.Downloads) > 0 {
			clean := make(map[string]string, len(a.Downloads))
			for k, v := range a.Downloads {
				osKey := strings.ToLower(strings.TrimSpace(k))
				if hasControlRune(v) {
					return invalid("«Приложения», строка %d (%s), «Где скачать»: ссылка должна начинаться с https://", i+1, a.Name)
				}
				v = strings.TrimSpace(v)
				if v == "" {
					continue
				}
				switch osKey {
				case "ios", "android", "windows", "macos", "linux":
				default:
					continue
				}
				if !validDownloadURL(v) {
					return invalid("«Приложения», строка %d (%s), «Где скачать»: ссылка должна начинаться с https://", i+1, a.Name)
				}
				clean[osKey] = v
			}
			if len(clean) == 0 {
				a.Downloads = nil
			} else {
				a.Downloads = clean
			}
		}
	}
	return nil
}

// SubFirstUsernameEnabled reports whether the first server remark in a subscription includes the user's username.
func (s *Service) SubFirstUsernameEnabled(ctx context.Context) bool {
	v, _ := s.Setting(ctx, SettingSubFirstUsername, "true")
	return v != "false"
}

// SubBasicsGet reads the plain subscription settings.
func (s *Service) SubBasicsGet(ctx context.Context) SubBasics {
	b := SubBasics{KaringDNS: []string{}}
	if raw, err := s.Setting(ctx, SettingSubKaringDNS, ""); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &b.KaringDNS)
	}
	b.Title, _ = s.Setting(ctx, SettingSubTitle, "VPN")
	if strings.TrimSpace(b.Title) == "" {
		b.Title = "VPN"
	}
	h, _ := s.Setting(ctx, SettingSubUpdateHours, "12")
	b.UpdateHours, _ = strconv.Atoi(h)
	b.SupportURL, _ = s.Setting(ctx, SettingSubSupportURL, "")
	b.Announce, _ = s.Setting(ctx, SettingSubAnnounce, "")
	b.AnnounceURL, _ = s.Setting(ctx, SettingSubAnnounceURL, "")
	b.PageURL, _ = s.Setting(ctx, SettingSubPageURL, "")
	firstUser := s.SubFirstUsernameEnabled(ctx)
	b.FirstConfigUsername = &firstUser
	return b
}

// SetSubBasics stores the plain subscription settings (only the changed ones).
func (s *Service) SetSubBasics(ctx context.Context, actor Actor, b SubBasics) error {
	if err := CheckSubBasics(b); err != nil {
		return err
	}
	b.KaringDNS, _ = KaringOutboundDNS(b.KaringDNS)
	cur := s.SubBasicsGet(ctx)
	currentDNS, _ := json.Marshal(cur.KaringDNS)
	nextDNS, _ := json.Marshal(b.KaringDNS)
	set := func(key, old, val string) error {
		if old == val {
			return nil
		}
		return s.SetSetting(ctx, actor, key, val)
	}
	changes := []struct{ key, old, val string }{
		{SettingSubKaringDNS, string(currentDNS), string(nextDNS)},
		{SettingSubTitle, cur.Title, strings.TrimSpace(b.Title)},
		{SettingSubUpdateHours, strconv.Itoa(cur.UpdateHours), strconv.Itoa(b.UpdateHours)},
		{SettingSubSupportURL, cur.SupportURL, strings.TrimSpace(b.SupportURL)},
		{SettingSubAnnounce, cur.Announce, strings.TrimSpace(b.Announce)},
		{SettingSubAnnounceURL, cur.AnnounceURL, strings.TrimSpace(b.AnnounceURL)},
		{SettingSubPageURL, cur.PageURL, strings.TrimSpace(b.PageURL)},
	}
	if b.FirstConfigUsername != nil {
		changes = append(changes, struct{ key, old, val string }{
			SettingSubFirstUsername,
			strconv.FormatBool(cur.FirstUsernameEnabled()),
			strconv.FormatBool(*b.FirstConfigUsername),
		})
	}
	for _, x := range changes {
		if err := set(x.key, x.old, x.val); err != nil {
			return err
		}
	}
	return nil
}

// CheckSubBasics validates the plain subscription settings.
func CheckSubBasics(b SubBasics) error {
	if _, err := KaringOutboundDNS(b.KaringDNS); err != nil {
		return err
	}
	if b.UpdateHours < 0 || b.UpdateHours > 24*30 {
		return invalid("«Обновлять, часов»: от 0 до 720")
	}
	return nil
}

// CheckClientTemplate checks a client's own config for its format; errors name the line.
func CheckClientTemplate(format, text string) error {
	switch format {
	case "mihomo":
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
			return invalid("YAML: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		}
		if doc == nil {
			return invalid("пустой YAML")
		}
		if g, ok := doc["proxy-groups"]; ok {
			if _, ok := g.([]any); !ok {
				return invalid("proxy-groups должен быть списком")
			}
		}
		if p, ok := doc["proxies"]; ok && p != nil {
			if _, ok := p.([]any); !ok {
				return invalid("proxies должен быть списком")
			}
		}
	case "xray":
		_, err := ParseClientConfig(text)
		return err
	case "happ":
		_, err := ParseHappClientConfig(text)
		return err
	case "singbox":
		var doc any
		if err := json.Unmarshal([]byte(text), &doc); err != nil {
			var se *json.SyntaxError
			if errors.As(err, &se) {
				return invalid("строка %d: ошибка JSON: %v", strings.Count(text[:min(int(se.Offset), len(text))], "\n")+1, err)
			}
			return invalid("ошибка JSON: %v", err)
		}
		m, ok := doc.(map[string]any)
		if !ok {
			return invalid("нужен объект {…}")
		}
		if o, ok := m["outbounds"]; ok {
			if _, ok := o.([]any); !ok {
				return invalid("outbounds должен быть списком")
			}
		}
	default:
		return invalid("свой шаблон бывает у Mihomo, sing-box, Happ JSON и Xray JSON, у формата %q его нет", format)
	}
	return nil
}
