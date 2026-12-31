package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/node/firewall"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// ---- sign-ins (docs/STEALTH.md §3.3) ----

var methodNamesRU = map[string]string{
	service.LoginPassword: "по паролю",
	service.LoginLink:     "по ссылке из бота",
	service.LoginTelegram: "из Telegram",
}

var methodNamesEN = map[string]string{
	service.LoginPassword: "by password",
	service.LoginLink:     "by bot link",
	service.LoginTelegram: "via Telegram",
}

func (b *Bot) methodName(ctx context.Context, method string) string {
	if b.isEN(ctx) {
		if v, ok := methodNamesEN[method]; ok {
			return v
		}
		return method
	}
	if v, ok := methodNamesRU[method]; ok {
		return v
	}
	return method
}

// browser shortens a User-Agent to "Chrome · Windows".
func browser(ua string) string {
	l := strings.ToLower(ua)
	pick := func(pairs ...string) string {
		for i := 0; i+1 < len(pairs); i += 2 {
			if strings.Contains(l, pairs[i]) {
				return pairs[i+1]
			}
		}
		return ""
	}
	b := pick("telegram", "Telegram", "edg/", "Edge", "opr/", "Opera", "yabrowser", "Яндекс", "firefox", "Firefox", "chrome", "Chrome", "safari", "Safari")
	o := pick("android", "Android", "iphone", "iPhone", "ipad", "iPad", "windows", "Windows", "mac os", "macOS", "linux", "Linux")
	switch {
	case b != "" && o != "":
		return b + " · " + o
	case b+o != "":
		return b + o
	case ua == "":
		return "unknown"
	}
	return truncate(ua, 60)
}

func (b *Bot) sessionLine(ctx context.Context, w *store.WebSession, labels map[string]string) string {
	br := browser(w.UserAgent)
	if br == "unknown" && !b.isEN(ctx) {
		br = "неизвестно"
	}
	method := b.methodName(ctx, w.Method)
	if strings.HasPrefix(w.Actor, "bot:") {
		lbl := service.ResolveBotActorLabel(w.Actor, labels)
		return fmt.Sprintf("%s (%s) · %s · <code>%s</code>", method, esc(lbl), esc(br), esc(w.IP))
	}
	return fmt.Sprintf("%s · %s · <code>%s</code>", method, esc(br), esc(w.IP))
}

// onLogin tells admins that someone signed into the panel, with a button to throw them out.
func (b *Bot) onLogin(ctx context.Context, w *store.WebSession) {
	api := b.client()
	if api == nil || !b.svc.BotNotifyLogin(ctx) {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	labels := make(map[string]string, len(admins))
	for _, a := range admins {
		labels[strconv.FormatInt(a.ID, 10)] = service.BotAdminDisplayName(a)
	}
	hint := b.tr(ctx, "Не вы? Завершите сессию и смените пароль.", "Not you? End the session and change your password.")
	if b.svc.LoginMode(ctx) != service.ModePassword {
		hint = b.tr(ctx, "Не вы? Завершите сессию и проверьте список администраторов бота.", "Not you? End the session and check the bot admins list.")
	}
	text := fmt.Sprintf(b.tr(ctx, "🔐 <b>Вход в панель</b> %s\n%s\n\n<i>%s</i>", "🔐 <b>Panel sign-in</b> %s\n%s\n\n<i>%s</i>"),
		b.fmtTime(ctx, w.CreatedAt, "02.01 15:04"), b.sessionLine(ctx, w, labels), hint)
	kb := Keyboard{row(
		btn(b.tr(ctx, "⛔ Завершить эту сессию", "⛔ End this session"), "sx:"+w.ID),
		btn(b.tr(ctx, "Все сессии", "All sessions"), "ss"),
	)}
	notifySelf := b.svc.BotNotifyLoginSelf(ctx)
	for _, a := range admins {
		if !notifySelf && w.Actor == "bot:"+strconv.FormatInt(a.ID, 10) {
			continue
		}
		if m, err := b.sendNotify(ctx, api, a.ID, text, kb, false); err == nil {
			// Deleted when the session ends (sign-out, inactivity, another IP, closed page).
			_ = b.svc.RememberLoginNotice(ctx, w.ID, a.ID, m.MessageID)
		}
	}
}

// onLoginBlocked tells every admin that an address kept failing to sign in and is refused for
// a while: someone may be guessing the password.
func (b *Bot) onLoginBlocked(ctx context.Context, n service.Notice) {
	api := b.client()
	if api == nil || !b.svc.BotNotifyLogin(ctx) {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	text := fmt.Sprintf(b.tr(ctx,
		"🚫 <b>Вход в панель закрыт для адреса</b> <code>%s</code>\n%d неудачных попыток подряд, следующая — после %s.\n\n<i>Это не вы? Кто-то подбирает пароль или старую ссылку входа.</i>",
		"🚫 <b>Panel login blocked for IP</b> <code>%s</code>\n%d failed attempts in a row, next try after %s.\n\n<i>Not you? Someone may be brute-forcing the password or an old login link.</i>"),
		esc(n.IP), n.Fails, b.fmtTime(ctx, n.Until.Unix(), "15:04"))
	kb := Keyboard{row(
		btn(b.tr(ctx, "🧱 Файрвол", "🧱 Firewall"), "fw"),
		btn(b.tr(ctx, "🔐 Сессии", "🔐 Sessions"), "ss"),
	)}
	for _, a := range admins {
		_, _ = b.sendNotify(ctx, api, a.ID, text, kb, false)
	}
}

// dropLoginNotices deletes the sign-in messages of sessions that have ended. It runs when a
// session ends and on every tick (sessions that simply expired, a bot that was down).
func (b *Bot) dropLoginNotices(ctx context.Context) {
	api := b.client()
	if api == nil {
		return
	}
	ns, err := b.svc.EndedLoginNotices(ctx)
	if err != nil {
		b.log.Warn("ended sign-in messages", "err", err)
	}
	for _, n := range ns {
		if err := api.deleteMessage(ctx, n[0], n[1]); err != nil {
			b.log.Warn("delete sign-in message", "chat", n[0], "err", err)
		}
	}
}

func (b *Bot) showSessions(ctx context.Context, api *client, chat, msg int64, notice string) {
	ws, err := b.svc.WebSessions(ctx)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Не получилось: ", "Failed: ")+esc(errText(err)), nil)
		return
	}
	labels := b.svc.BotAdminLabels(ctx)
	var sb strings.Builder
	if notice != "" {
		sb.WriteString(notice + "\n\n")
	}
	fmt.Fprintf(&sb, b.tr(ctx, "<b>Сессии веб-панели</b> · %d\n", "<b>Web panel sessions</b> · %d\n"), len(ws))
	var kb Keyboard
	now := b.cfg.Now()
	for i, w := range ws {
		fmt.Fprintf(&sb, b.tr(ctx, "\n%d. %s\n   вход %s, активность %s", "\n%d. %s\n   signed in %s, active %s"),
			i+1, b.sessionLine(ctx, w, labels), b.fmtTime(ctx, w.CreatedAt, "02.01 15:04"), b.ago(ctx, now, &w.LastSeenAt))
		if i < 8 {
			kb = append(kb, row(btn(fmt.Sprintf(b.tr(ctx, "⛔ Завершить %d", "⛔ End %d"), i+1), "sx:"+w.ID)))
		}
	}
	if len(ws) == 0 {
		sb.WriteString(b.tr(ctx, "\nНикто не вошёл.", "\nNo active sessions."))
	}
	if !b.svc.PasswordLoginEnabled(ctx) {
		sb.WriteString(b.tr(ctx, "\n\nВход по паролю выключен: войти можно только через бота.", "\n\nPassword login is off: sign in via Telegram only."))
	}
	if len(ws) > 0 {
		kb = append(kb, row(btn(b.tr(ctx, "⛔ Завершить все", "⛔ End all"), "sxa")))
	}
	kb = append(kb, row(btn(b.tr(ctx, "🔄 Обновить", "🔄 Refresh"), "ss"), btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu")))
	b.show(ctx, api, chat, msg, sb.String(), kb)
}

// ---- watched state: apply errors, expiring tokens, and the panel address ----

type watchState struct {
	nodeErrs       map[int64]string // last apply error seen per node
	webURL         string
	summaryOn      string            // date of the last daily summary
	tokenWarnDay   map[string]string // tokenID -> "YYYY-MM-DD" of last expiry warning
	tokenWarnReady bool
}

// checkApply reports nodes that fail to apply their config, once per new error, and when they
// recover. Errors present at start are taken as known (no repeat after every panel restart).
func (b *Bot) checkApply(ctx context.Context) {
	api := b.client()
	if api == nil {
		return
	}
	statuses, err := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	if err != nil {
		return
	}
	seed := b.watchSt.nodeErrs == nil
	if seed {
		b.watchSt.nodeErrs = map[int64]string{}
	}
	notifyApply := b.svc.BotNotifyApply(ctx)
	admins, _ := b.svc.BotAdmins(ctx)
	for _, ns := range statuses {
		n := ns.Node
		prev, cur := b.watchSt.nodeErrs[n.ID], n.LastError
		b.watchSt.nodeErrs[n.ID] = cur
		if seed || prev == cur || !n.Enabled || !notifyApply {
			continue
		}
		name := xrayconf.CountryFlag(n.Country) + " " + esc(n.Name) + " (" + n.Code + ")"
		var text string
		var kb Keyboard
		if cur != "" {
			text = fmt.Sprintf(b.tr(ctx,
				"⚠️ <b>Нода %s не применила конфигурацию</b>\n\n<code>%s</code>\n\nНода работает на прежней конфигурации. Проверка: «Ноды» → 🔍 в панели.",
				"⚠️ <b>Node %s failed to apply config</b>\n\n<code>%s</code>\n\nThe node stays on its previous config. Check Nodes in the panel."),
				name, esc(truncate(cur, 600)))
			kb = b.nodeAlertKB(ctx, n)
		} else {
			text = fmt.Sprintf(b.tr(ctx, "✅ Нода %s применила конфигурацию", "✅ Node %s applied config"), name)
			kb = Keyboard{row(btn(b.tr(ctx, "🛰 Ноды", "🛰 Nodes"), "nodes"))}
		}
		for _, a := range admins {
			_, _ = b.sendNotify(ctx, api, a.ID, text, kb, false)
		}
	}
}

// checkExpiringTokens warns admins at most once a day per active API token expiring within 7 days.
func (b *Bot) checkExpiringTokens(ctx context.Context) {
	api := b.client()
	if api == nil || !b.svc.BotNotifyIntegrations(ctx) {
		return
	}
	tokens, err := b.svc.APITokens(ctx)
	if err != nil || len(tokens) == 0 {
		return
	}
	if !b.watchSt.tokenWarnReady {
		b.watchSt.tokenWarnDay = map[string]string{}
		if raw, err := b.svc.Setting(ctx, service.SettingBotTokenWarnLast, ""); err == nil && raw != "" {
			_ = json.Unmarshal([]byte(raw), &b.watchSt.tokenWarnDay)
		}
		b.watchSt.tokenWarnReady = true
	}
	now := b.cfg.Now()
	nowUnix := now.Unix()
	day := now.In(b.loc(ctx)).Format("2006-01-02")
	cutoff := nowUnix + 7*86400
	var due []*store.APIToken
	activeIDs := map[string]bool{}
	for _, t := range tokens {
		key := strconv.FormatInt(t.ID, 10)
		activeIDs[key] = true
		if t.RevokedAt != nil || t.ExpiresAt == nil {
			continue
		}
		if *t.ExpiresAt <= nowUnix || *t.ExpiresAt > cutoff {
			continue
		}
		if b.watchSt.tokenWarnDay[key] == day {
			continue
		}
		due = append(due, t)
	}
	if len(due) == 0 {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	kb := b.integrationsKB(ctx)
	changed := false
	for _, t := range due {
		daysLeft := int(time.Unix(*t.ExpiresAt, 0).Sub(now).Hours()/24) + 1
		if daysLeft < 1 {
			daysLeft = 1
		}
		text := fmt.Sprintf(b.tr(ctx,
			"🔑 <b>Истекает API-токен «%s»</b> (<code>%s…</code>)\nДействует до %s (осталось ~%d дн).\n\n<i>Перевыпустите токен или продлите срок в разделе «API».</i>",
			"🔑 <b>API token «%s» expires soon</b> (<code>%s…</code>)\nValid until %s (~%d d left).\n\n<i>Rotate or extend it in the API section.</i>"),
			esc(t.Name), esc(t.Prefix), b.fmtTime(ctx, *t.ExpiresAt, "02.01.2006 15:04"), daysLeft)
		sentAny := false
		for _, a := range admins {
			if _, err := b.sendNotify(ctx, api, a.ID, text, kb, false); err == nil {
				sentAny = true
			}
		}
		if sentAny || len(admins) == 0 {
			b.watchSt.tokenWarnDay[strconv.FormatInt(t.ID, 10)] = day
			changed = true
		}
	}
	if changed {
		for k := range b.watchSt.tokenWarnDay {
			if !activeIDs[k] {
				delete(b.watchSt.tokenWarnDay, k)
			}
		}
		raw, _ := json.Marshal(b.watchSt.tokenWarnDay)
		_ = b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, service.SettingBotTokenWarnLast, string(raw))
	}
}

func (b *Bot) integrationsKB(ctx context.Context) Keyboard {
	if base, err := b.svc.WebURL(ctx); err == nil && base != "" {
		return Keyboard{row(Button{Text: b.tr(ctx, "📱 Открыть API", "📱 Open API"), WebApp: &WebApp{URL: base + "#/api"}})}
	}
	return nil
}

// checkWebURL sends a fresh login button when the panel moves (secret path, port, domain).
func (b *Bot) checkWebURL(ctx context.Context) {
	api := b.client()
	if api == nil {
		return
	}
	url, err := b.svc.WebURL(ctx)
	if err != nil || url == "" {
		return
	}
	if b.watchSt.webURL == "" {
		b.watchSt.webURL = url
		return
	}
	if url == b.watchSt.webURL {
		return
	}
	b.watchSt.webURL = url
	admins, _ := b.svc.BotAdmins(ctx)
	text := b.tr(ctx,
		"🧭 <b>Панель переехала</b>\nНовый адрес: <code>"+esc(url)+"</code>\nСтарые закладки больше не откроются.",
		"🧭 <b>Panel address changed</b>\nNew URL: <code>"+esc(url)+"</code>\nOld bookmarks will no longer work.")
	kb := Keyboard{
		row(btn(b.tr(ctx, "🔑 Войти", "🔑 Sign in"), "login")),
		row(Button{Text: b.tr(ctx, "📱 Открыть в Telegram", "📱 Open in Telegram"), WebApp: &WebApp{URL: url}}),
	}
	for _, a := range admins {
		_, _ = b.sendNotify(ctx, api, a.ID, text, kb, false)
	}
}

// ---- daily summary ----

// maybeSummary sends the daily summary once a day at bot.summary_time.
func (b *Bot) maybeSummary(ctx context.Context) {
	at, _ := b.svc.Setting(ctx, service.SettingBotSummaryTime, service.DefaultSummaryTime)
	at = strings.TrimSpace(at)
	if at == "" || at == "off" {
		return
	}
	hm, err := time.Parse("15:04", at)
	if err != nil {
		return
	}
	now := b.cfg.Now().In(b.loc(ctx))
	day := now.Format("2006-01-02")
	if b.watchSt.summaryOn == "" {
		b.watchSt.summaryOn, _ = b.svc.Setting(ctx, service.SettingBotSummaryLast, "")
	}
	due := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if b.watchSt.summaryOn == day || now.Before(due) || now.Sub(due) > 2*time.Hour {
		return
	}
	b.watchSt.summaryOn = day
	_ = b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, service.SettingBotSummaryLast, day)
	api := b.client()
	if api == nil {
		return
	}
	text, kb, err := b.summaryView(ctx)
	if err != nil {
		b.log.Error("daily summary", "err", err)
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	for _, a := range admins {
		_, _ = b.sendNotify(ctx, api, a.ID, text, kb, false)
	}
}

// summaryView builds the 24h summary text and inline keyboard with quick jumps to expiring/limited users.
func (b *Bot) summaryView(ctx context.Context) (string, Keyboard, error) {
	st, err := b.svc.Statistics(ctx, "24h")
	if err != nil {
		return "", nil, err
	}
	var sb strings.Builder
	sb.WriteString(b.tr(ctx, "☀️ <b>Сводка за сутки</b>\n\n", "☀️ <b>24h summary</b>\n\n"))
	delta := ""
	if st.PrevTotal > 0 {
		d := float64(st.Total-st.PrevTotal) / float64(st.PrevTotal) * 100
		delta = fmt.Sprintf(b.tr(ctx, " (%+.0f%% к прошлым суткам)", " (%+.0f%% vs previous 24h)"), d)
	}
	fmt.Fprintf(&sb, b.tr(ctx, "📶 Трафик: <b>%s</b>%s\n", "📶 Traffic: <b>%s</b>%s\n"), b.gb(ctx, st.Total), delta)
	fmt.Fprintf(&sb, b.tr(ctx, "👥 Активных: <b>%d</b> · пик онлайна %d\n", "👥 Active: <b>%d</b> · peak online %d\n"), st.ActiveUsers, st.PeakOnline)
	if len(st.TopUsers) > 0 {
		var top []string
		for i, u := range st.TopUsers {
			if i == 3 {
				break
			}
			top = append(top, fmt.Sprintf("%s %s", esc(u.Username), b.gb(ctx, u.Bytes)))
		}
		sb.WriteString(b.tr(ctx, "🏆 Больше всех: ", "🏆 Top users: ") + strings.Join(top, ", ") + "\n")
	}

	// Who runs out in the next three days, and who already ran out.
	users, err := b.svc.Users(ctx, store.UserFilter{})
	if err != nil {
		return "", nil, err
	}
	now := b.cfg.Now().Unix()
	var soon []string
	var quick []*store.User
	seenQuick := map[int64]bool{}
	limited := 0
	sort.Slice(users, func(i, j int) bool { return exp(users[i]) < exp(users[j]) })
	for _, u := range users {
		if u.Status == store.StatusLimited {
			limited++
			if len(quick) < 4 && !seenQuick[u.ID] {
				quick = append(quick, u)
				seenQuick[u.ID] = true
			}
		}
		if u.Status == store.StatusActive && u.ExpireAt != nil && *u.ExpireAt-now < 3*86400 {
			soon = append(soon, fmt.Sprintf("%s (%s)", esc(u.Username), b.fmtTime(ctx, *u.ExpireAt, "02.01")))
			if len(quick) < 4 && !seenQuick[u.ID] {
				quick = append(quick, u)
				seenQuick[u.ID] = true
			}
		}
	}
	if len(soon) > 0 {
		if len(soon) > 8 {
			soon = append(soon[:8], fmt.Sprintf(b.tr(ctx, "и ещё %d", "and %d more"), len(soon)-8))
		}
		sb.WriteString(b.tr(ctx, "⏳ Заканчиваются за 3 дня: ", "⏳ Expiring within 3 days: ") + strings.Join(soon, ", ") + "\n")
	}
	if limited > 0 {
		fmt.Fprintf(&sb, b.tr(ctx, "🚫 Исчерпали трафик: %d\n", "🚫 Traffic exhausted: %d\n"), limited)
	}

	statuses, err := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	if err != nil {
		return "", nil, err
	}
	up, all := 0, 0
	var bad []string
	for _, ns := range statuses {
		if !ns.Node.Enabled {
			continue
		}
		all++
		if ns.State() == service.NodeInSync {
			up++
		} else {
			bad = append(bad, xrayconf.CountryFlag(ns.Node.Country)+" "+esc(ns.Node.Name))
		}
	}
	fmt.Fprintf(&sb, b.tr(ctx, "\n🛰 Ноды: %d из %d в порядке", "\n🛰 Nodes: %d of %d healthy"), up, all)
	if len(bad) > 0 {
		sb.WriteString(b.tr(ctx, " · проблемы: ", " · issues: ") + strings.Join(bad, ", "))
	}

	var kb Keyboard
	for i := 0; i < len(quick); i += 2 {
		var r []Button
		for j := i; j < i+2 && j < len(quick); j++ {
			u := quick[j]
			r = append(r, btn(statusIcon[u.Status]+" "+truncate(u.Username, 20), "u:"+strconv.FormatInt(u.ID, 10)))
		}
		kb = append(kb, r)
	}
	kb = append(kb, row(btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"), btn(b.tr(ctx, "🛰 Ноды", "🛰 Nodes"), "nodes")))
	return sb.String(), kb, nil
}

func exp(u *store.User) int64 {
	if u.ExpireAt == nil {
		return 1 << 62
	}
	return *u.ExpireAt
}

// ---- firewall of the panel's server ----

// showFirewall: what the scanner trap banned and a way out when the admin locked himself out
// (the bot keeps working: it talks to Telegram from the server).
func (b *Bot) showFirewall(ctx context.Context, api *client, chat, msg int64, notice string) {
	conf, _ := firewall.LoadConf()
	loaded := firewall.Present(ctx)
	var sb strings.Builder
	if notice != "" {
		sb.WriteString(notice + "\n\n")
	}
	sb.WriteString(b.tr(ctx, "🧱 <b>Файрвол сервера панели</b>\n", "🧱 <b>Panel server firewall</b>\n"))
	switch {
	case conf.Enabled && loaded:
		sb.WriteString(b.tr(ctx, "включён: открыты только SSH и то, что обслуживает vynel\n", "enabled: only SSH and vynel ports are open\n"))
	case conf.Enabled:
		sb.WriteString(b.tr(ctx, "включён, но правила ещё не загружены\n", "enabled, rules not loaded yet\n"))
	default:
		sb.WriteString(b.tr(ctx, "выключен\n", "disabled\n"))
	}
	var kb Keyboard
	if loaded {
		if conf.NoDDoS {
			sb.WriteString(b.tr(ctx, "Защита от DDoS на открытых портах: выключена (<code>--no-ddos</code>)\n", "DDoS protection on open ports: off (<code>--no-ddos</code>)\n"))
		} else {
			sb.WriteString(b.tr(ctx, "Защита от DDoS: включена (SYN/UDP/соединения + фильтр стелс-сканов)\n", "DDoS protection: on (SYN/UDP/conn + stealth scan filter)\n"))
		}
		if len(conf.Trusted) > 0 {
			fmt.Fprintf(&sb, b.tr(ctx, "Постоянный белый список: <b>%d</b>\n", "Permanent allowlist: <b>%d</b>\n"), len(conf.Trusted))
		}
		banned := firewall.Banned(ctx)
		fmt.Fprintf(&sb, b.tr(ctx, "\nЗаблокировано сканеров: <b>%d</b> (на 30 мин)\n", "\nBlocked scanners: <b>%d</b> (30 min)\n"), len(banned))
		shown := 0
		for _, e := range banned {
			f := strings.Fields(e)
			if len(f) == 0 {
				continue
			}
			if shown == 10 {
				fmt.Fprintf(&sb, b.tr(ctx, "… и ещё %d\n", "… and %d more\n"), len(banned)-shown)
				break
			}
			sb.WriteString("<code>" + esc(f[0]) + "</code>\n")
			shown++
		}
		sb.WriteString(b.tr(ctx,
			"\n<i>Свои не блокируются на всех портах: вошедшие по SSH, в веб-панель, подключённые к VPN, ноды и постоянный белый список. Если заблокировало вас до входа — «Разблокировать всех».</i>",
			"\n<i>Trusted peers are never blocked (SSH, web panel, VPN clients, nodes, allowlist). If you were blocked before sign-in, tap «Unblock all».</i>"))
		if len(banned) > 0 {
			kb = append(kb, row(btn(b.tr(ctx, "🔓 Разблокировать всех", "🔓 Unblock all"), "fwu")))
		}
	}
	if conf.Enabled {
		kb = append(kb, row(btn(b.tr(ctx, "⛔ Выключить файрвол", "⛔ Disable firewall"), "fwoff")))
	} else {
		kb = append(kb, row(btn(b.tr(ctx, "🧱 Включить файрвол", "🧱 Enable firewall"), "fwon")))
	}
	kb = append(kb, row(btn(b.tr(ctx, "🔄 Обновить", "🔄 Refresh"), "fw"), btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu")))
	b.show(ctx, api, chat, msg, sb.String(), kb)
}

func (b *Bot) firewallAction(ctx context.Context, api *client, chat, msg int64, action string) string {
	switch action {
	case "fwu":
		if err := firewall.Unblock(ctx, "all"); err != nil {
			return errText(err)
		}
		b.showFirewall(ctx, api, chat, msg, b.tr(ctx, "🔓 Все блокировки сняты", "🔓 All bans cleared"))
		return b.tr(ctx, "Разблокировано", "Unblocked")
	case "fwoff":
		b.confirm(ctx, api, chat, msg, b.tr(ctx,
			"⛔ Выключить файрвол на сервере панели? Откроются все порты, блокировки снимутся.",
			"⛔ Disable firewall on the panel server? All ports will open and bans will be cleared."), "fwoff!", "fw")
	case "fwoff!", "fwon":
		conf, _ := firewall.LoadConf()
		conf.Enabled = action == "fwon"
		if err := firewall.SaveConf(conf); err != nil {
			return errText(err)
		}
		if !conf.Enabled {
			_ = firewall.Remove(ctx)
		}
		b.log.Warn("firewall switched from telegram", "on", conf.Enabled)
		msgOn := b.tr(ctx, "🧱 Включён: правила загрузятся за 15 секунд", "🧱 Enabled: rules will load within 15 seconds")
		msgOff := b.tr(ctx, "⛔ Выключен", "⛔ Disabled")
		b.showFirewall(ctx, api, chat, msg, map[bool]string{true: msgOn, false: msgOff}[conf.Enabled])
	}
	return ""
}

// toAdminsNotify sends a ready message to every admin respecting quiet hours.
func (b *Bot) toAdminsNotify(ctx context.Context, text string, kb Keyboard, critical bool) {
	api := b.client()
	if api == nil || text == "" {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	for _, a := range admins {
		_, _ = b.sendNotify(ctx, api, a.ID, text, kb, critical)
	}
}

// onIPLimit tells the admins that a user connects from more addresses than allowed: the extra
// ones are blocked on the nodes (at most one message per user in a few hours).
func (b *Bot) onIPLimit(ctx context.Context, n service.Notice) {
	api := b.client()
	if api == nil || !b.svc.BotNotifyIPLimit(ctx) {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	addrs := make([]string, 0, len(n.Addrs))
	for _, a := range n.Addrs {
		addrs = append(addrs, "<code>"+esc(a)+"</code>")
	}
	text := fmt.Sprintf(b.tr(ctx,
		"🌐 <b>%s</b> подключается с %d адресов при лимите %d\nЗаблокированы: %s\n\n<i>Лишние адреса не пускаются, пока не освободится место; подписка с них показывает «лимит».</i>",
		"🌐 <b>%s</b> connects from %d IPs (limit %d)\nBlocked: %s\n\n<i>Extra IPs are blocked until a slot frees up; subscription shows limit exceeded.</i>"),
		esc(n.User), n.Count, n.Limit, strings.Join(addrs, ", "))
	var kb Keyboard
	if u, err := b.svc.UserByUsername(ctx, n.User); err == nil && u != nil {
		id := strconv.FormatInt(u.ID, 10)
		kb = Keyboard{row(
			btn(b.tr(ctx, "👤 Карточка", "👤 Card"), "u:"+id),
			btn(b.tr(ctx, "📱 Устройства", "📱 Devices"), "dev:"+id),
			btn(b.tr(ctx, "⏸ Отключить", "⏸ Disable"), "ue:"+id+":0"),
		)}
	}
	for _, a := range admins {
		_, _ = b.sendNotify(ctx, api, a.ID, text, kb, false)
	}
}
