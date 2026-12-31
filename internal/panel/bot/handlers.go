package bot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

const pageSize = 8

var statusIcon = map[string]string{
	store.StatusActive: "🟢", store.StatusLimited: "🟣", store.StatusExpired: "🟠", store.StatusDisabled: "⚪️",
}

var statusTextRU = map[string]string{
	store.StatusActive: "активен", store.StatusLimited: "трафик исчерпан", store.StatusExpired: "истёк", store.StatusDisabled: "отключён",
}

var statusTextEN = map[string]string{
	store.StatusActive: "active", store.StatusLimited: "traffic limited", store.StatusExpired: "expired", store.StatusDisabled: "disabled",
}

var resetTextRU = map[string]string{"no": "не сбрасывается", "day": "сброс каждый день", "week": "сброс каждую неделю", "month": "сброс каждый месяц"}
var resetTextEN = map[string]string{"no": "no reset", "day": "daily reset", "week": "weekly reset", "month": "monthly reset"}

func (b *Bot) statusLabel(ctx context.Context, st string) string {
	if b.isEN(ctx) {
		return statusTextEN[st]
	}
	return statusTextRU[st]
}

func (b *Bot) resetLabel(ctx context.Context, r string) string {
	if b.isEN(ctx) {
		return resetTextEN[r]
	}
	return resetTextRU[r]
}

func (b *Bot) gb(ctx context.Context, n int64) string {
	if b.isEN(ctx) {
		switch {
		case n >= 1<<40:
			return fmt.Sprintf("%.2f TB", float64(n)/(1<<40))
		case n >= 1<<30:
			return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
		case n >= 1<<20:
			return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
		}
		return fmt.Sprintf("%d KB", n>>10)
	}
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.2f ТБ", float64(n)/(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.1f ГБ", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f МБ", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d КБ", n>>10)
}

func (b *Bot) loc(ctx context.Context) *time.Location { return b.svc.BotLocation(ctx) }

func (b *Bot) fmtTime(ctx context.Context, ts int64, layout string) string {
	return time.Unix(ts, 0).In(b.loc(ctx)).Format(layout)
}

func (b *Bot) ago(ctx context.Context, now time.Time, ts *int64) string {
	if ts == nil {
		return b.tr(ctx, "никогда", "never")
	}
	d := now.Sub(time.Unix(*ts, 0))
	if b.isEN(ctx) {
		switch {
		case d < 3*time.Minute:
			return "now"
		case d < time.Hour:
			return fmt.Sprintf("%d min ago", int(d.Minutes()))
		case d < 48*time.Hour:
			return fmt.Sprintf("%d h ago", int(d.Hours()))
		}
		return fmt.Sprintf("%d d ago", int(d.Hours()/24))
	}
	switch {
	case d < 3*time.Minute:
		return "сейчас"
	case d < time.Hour:
		return fmt.Sprintf("%d мин назад", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d ч назад", int(d.Hours()))
	}
	return fmt.Sprintf("%d дн назад", int(d.Hours()/24))
}

func (b *Bot) duration(ctx context.Context, d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	if b.isEN(ctx) {
		switch {
		case m < 1:
			return "under a minute"
		case m < 60:
			return fmt.Sprintf("%d min", m)
		case m < 48*60:
			return fmt.Sprintf("%d h %d min", m/60, m%60)
		}
		return fmt.Sprintf("%d d %d h", m/(24*60), m/60%24)
	}
	switch {
	case m < 1:
		return "меньше минуты"
	case m < 60:
		return fmt.Sprintf("%d мин", m)
	case m < 48*60:
		return fmt.Sprintf("%d ч %d мин", m/60, m%60)
	}
	return fmt.Sprintf("%d дн %d ч", m/(24*60), m/60%24)
}

func (b *Bot) getUserListState(chat int64) userListState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.userList == nil {
		return userListState{}
	}
	return b.userList[chat]
}

func (b *Bot) setUserListState(chat int64, st userListState) {
	b.mu.Lock()
	if b.userList == nil {
		b.userList = map[int64]userListState{}
	}
	b.userList[chat] = st
	b.mu.Unlock()
}

// ---- messages ----

func (b *Bot) onMessage(ctx context.Context, api *client, m *Message) {
	text := strings.TrimSpace(m.Text)
	chat := m.Chat.ID
	if b.onQuickKey(ctx, api, m) {
		return
	}
	if strings.HasPrefix(text, "/") {
		b.mu.Lock()
		delete(b.pending, chat)
		b.mu.Unlock()
		cmd, arg, _ := strings.Cut(text, " ")
		cmd, _, _ = strings.Cut(cmd, "@")
		arg = strings.TrimSpace(arg)
		switch cmd {
		case "/start":
			b.sendQuickKeys(ctx, api, chat, true)
			b.sendMenu(ctx, api, chat)
		case "/menu":
			b.sendMenu(ctx, api, chat)
		case "/users":
			b.setUserListState(chat, userListState{})
			b.showUsers(ctx, api, chat, 0, 0)
		case "/find":
			if arg == "" {
				b.ask(ctx, api, chat, "search", b.tr(ctx, "🔎 Кого найти? Напишите часть имени или заметки.", "🔎 Search users: send part of a username or note."))
				return
			}
			b.setUserListState(chat, userListState{search: arg})
			b.showUsers(ctx, api, chat, 0, 0)
		case "/new":
			if arg == "" {
				b.ask(ctx, api, chat, "newuser", b.tr(ctx, "➕ Имя нового пользователя? Латиница, цифры и _ . - @, например <code>vasya</code>.", "➕ New username? Letters, digits and _ . - @, e.g. <code>vasya</code>."))
				return
			}
			b.newUser(ctx, api, chat, 0, arg)
		case "/nodes":
			b.showNodes(ctx, api, chat, 0)
		case "/stats", "/summary":
			b.showSummary(ctx, api, chat, 0)
		case "/login":
			b.sendLoginLink(ctx, api, m.From.ID, chat)
		case "/backup":
			b.backupNow(ctx, api, chat)
		case "/sessions":
			b.showSessions(ctx, api, chat, 0, "")
		case "/firewall":
			b.showFirewall(ctx, api, chat, 0, "")
		default:
			b.help(ctx, api, chat)
		}
		return
	}
	b.mu.Lock()
	p, ok := b.pending[chat]
	delete(b.pending, chat)
	b.mu.Unlock()
	// The answer comes below what was typed: the question above it goes, so the chat reads top
	// to bottom.
	if ok {
		_ = api.deleteMessage(ctx, chat, p.msg)
	}
	switch {
	case ok && p.kind == "newuser":
		b.newUser(ctx, api, chat, 0, text)
	case ok && p.kind == "search":
		b.setUserListState(chat, userListState{search: text})
		b.showUsers(ctx, api, chat, 0, 0)
	case ok && p.kind == "note":
		note := text
		if note == "-" {
			note = ""
		}
		if _, err := b.svc.SetUserDetails(ctx, actorOf(m.From.ID), p.userID, service.UserDetailsInput{Note: &note}); err != nil {
			b.showUser(ctx, api, chat, 0, p.userID, b.tr(ctx, "Не получилось: ", "Failed: ")+esc(errText(err)))
			return
		}
		b.showUser(ctx, api, chat, 0, p.userID, b.tr(ctx, "✅ Заметка обновлена", "✅ Note updated"))
	case ok && p.kind == "limit":
		gbVal, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(text), ",", "."), 64)
		if err != nil || gbVal < 0 || gbVal > 1_000_000 {
			b.showUser(ctx, api, chat, 0, p.userID, b.tr(ctx, "⚠️ Укажите число ГБ (например <code>150</code> или <code>0</code> для безлимита).", "⚠️ Enter a number in GB (e.g. <code>150</code> or <code>0</code> for unlimited)."))
			return
		}
		bytesVal := int64(gbVal * float64(1<<30))
		if _, err := b.svc.SetUserTrafficLimit(ctx, actorOf(m.From.ID), p.userID, &bytesVal); err != nil {
			b.showUser(ctx, api, chat, 0, p.userID, b.tr(ctx, "Не получилось: ", "Failed: ")+esc(errText(err)))
			return
		}
		b.showUser(ctx, api, chat, 0, p.userID, b.tr(ctx, "✅ Лимит обновлён", "✅ Traffic limit updated"))
	default:
		// Plain text is a search: the quickest way to open someone's card.
		b.setUserListState(chat, userListState{search: text})
		b.showUsers(ctx, api, chat, 0, 0)
	}
}

func (b *Bot) ask(ctx context.Context, api *client, chat int64, kind, prompt string) {
	b.askForUser(ctx, api, chat, kind, 0, prompt, "menu")
}

func (b *Bot) askForUser(ctx context.Context, api *client, chat int64, kind string, userID int64, prompt, cancelCB string) {
	m, err := api.send(ctx, chat, prompt, Keyboard{row(btn(b.tr(ctx, "Отмена", "Cancel"), cancelCB))})
	if err != nil {
		return
	}
	b.mu.Lock()
	b.pending[chat] = pendingInput{kind: kind, msg: m.MessageID, userID: userID}
	b.mu.Unlock()
}

func (b *Bot) help(ctx context.Context, api *client, chat int64) {
	text := b.tr(ctx, `<b>Что умеет бот</b>
/menu — сводка и меню
/users — пользователи; просто напишите имя, чтобы найти
/new vasya — новый пользователь по шаблону
/nodes — ноды и их состояние
/login — ссылка входа в веб-панель (1 минута, один раз); то же — кнопка «🔑 Вход» внизу
/sessions — кто вошёл в веб-панель, завершить сессию
/summary, /stats — сводка за сутки
/firewall — файрвол: кто заблокирован, разблокировать, выключить
/backup — бэкап сейчас
Кнопка «Панель» у поля ввода открывает панель прямо в Telegram.

Сам бот присылает: бэкап каждый вечер, сводку каждое утро, сообщение о каждом входе в панель, о недоступной ноде (оно обновляется, пока нода не вернётся) и об ошибке применения конфигурации.`,
		`<b>Bot commands</b>
/menu — overview and menu
/users — users; or just type a name to search
/new vasya — create a user from template
/nodes — nodes and their status
/login — one-time web panel login link (valid 1 min)
/sessions — active web sessions, end a session
/summary, /stats — 24h summary
/firewall — server firewall status and unblock
/backup — backup now
Tap «Panel» next to the input field to open the Mini App inside Telegram.`)
	_, _ = api.send(ctx, chat, text, Keyboard{row(btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"))})
}

// ---- callbacks ----

// show sends a new message or edits the one the button was pressed on.
func (b *Bot) show(ctx context.Context, api *client, chat, msg int64, text string, kb Keyboard) {
	if msg != 0 {
		if err := api.edit(ctx, chat, msg, text, kb); err == nil {
			return
		}
	}
	_, _ = api.send(ctx, chat, text, kb)
}

func (b *Bot) showSummary(ctx context.Context, api *client, chat, msg int64) {
	text, kb, err := b.summaryView(ctx)
	if err != nil {
		text = b.tr(ctx, "Не получилось: ", "Failed: ") + esc(errText(err))
		kb = Keyboard{row(btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"))}
	}
	b.show(ctx, api, chat, msg, text, kb)
}

func (b *Bot) onCallback(ctx context.Context, api *client, q *CallbackQuery) {
	chat, msg := q.Message.Chat.ID, q.Message.MessageID
	parts := strings.Split(q.Data, ":")
	arg := func(i int) int64 {
		if i >= len(parts) {
			return 0
		}
		n, _ := strconv.ParseInt(parts[i], 10, 64)
		return n
	}
	actor := actorOf(q.From.ID)
	toast := ""
	defer func() { api.answer(ctx, q.ID, toast, false) }()
	b.mu.Lock()
	delete(b.pending, chat)
	b.mu.Unlock()

	switch parts[0] {
	case "menu":
		b.showMenu(ctx, api, chat, msg)
	case "sum":
		b.showSummary(ctx, api, chat, msg)
	case "ulr": // reset list search & filter
		b.setUserListState(chat, userListState{})
		b.showUsers(ctx, api, chat, msg, 0)
	case "ul": // list page with preserved search & filter: ul:<page>
		b.showUsers(ctx, api, chat, msg, int(arg(1)))
	case "uf": // filter users: uf:<all|online|soon|limited|expired>
		f := ""
		if len(parts) > 1 && parts[1] != "all" {
			f = parts[1]
		}
		st := b.getUserListState(chat)
		if f == "" && st.filter == "" && st.search != "" {
			st.search = ""
		}
		st.filter = f
		b.setUserListState(chat, st)
		b.showUsers(ctx, api, chat, msg, 0)
	case "find":
		b.ask(ctx, api, chat, "search", b.tr(ctx, "🔎 Кого найти? Напишите часть имени или заметки.", "🔎 Search users: send part of a username or note."))
	case "nu":
		b.ask(ctx, api, chat, "newuser", b.tr(ctx, "➕ Имя нового пользователя? Латиница, цифры и _ . - @, например <code>vasya</code>.", "➕ New username? Letters, digits and _ . - @, e.g. <code>vasya</code>."))
	case "nt": // create with template: nt:<template id>:<name>
		name := strings.Join(parts[2:], ":")
		b.createUser(ctx, api, chat, msg, name, arg(1))
	case "u":
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "ux": // extend months: ux:<id>:<months>
		if _, err := b.svc.ExtendUser(ctx, actor, arg(1), int(arg(2)), 0); err != nil {
			toast = errText(err)
		} else {
			toast = fmt.Sprintf(b.tr(ctx, "Продлено на %d мес", "Extended by %d mo"), arg(2))
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "uxd": // extend days: uxd:<id>:<days>
		if _, err := b.svc.ExtendUser(ctx, actor, arg(1), 0, int(arg(2))); err != nil {
			toast = errText(err)
		} else {
			toast = fmt.Sprintf(b.tr(ctx, "Продлено на %d дн", "Extended by %d d"), arg(2))
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "ue": // enable/disable: ue:<id>:<0|1>
		if _, err := b.svc.SetUserEnabled(ctx, actor, arg(1), arg(2) == 1); err != nil {
			toast = errText(err)
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "ur":
		if _, err := b.svc.ResetUserTraffic(ctx, actor, arg(1)); err != nil {
			toast = errText(err)
		} else {
			toast = b.tr(ctx, "Трафик сброшен", "Traffic reset")
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "un": // edit note: un:<id>
		uid := arg(1)
		b.askForUser(ctx, api, chat, "note", uid, b.tr(ctx, "📝 Введите новую заметку (или <code>-</code>, чтобы очистить):", "📝 Send a new note (or <code>-</code> to clear):"), "u:"+strconv.FormatInt(uid, 10))
	case "ug": // groups menu: ug:<id>
		b.showUserGroups(ctx, api, chat, msg, arg(1))
	case "ugt": // toggle group: ugt:<userId>:<groupId>
		uid, gid := arg(1), arg(2)
		cur, err := b.svc.UserGroupIDs(ctx, uid)
		if err != nil {
			toast = errText(err)
		} else {
			var next []int64
			removed := false
			for _, id := range cur {
				if id == gid {
					removed = true
					continue
				}
				next = append(next, id)
			}
			if !removed {
				next = append(next, gid)
			}
			if _, err := b.svc.SetUserGroups(ctx, actor, uid, next); err != nil {
				toast = errText(err)
			}
		}
		b.showUserGroups(ctx, api, chat, msg, uid)
	case "lim": // limit menu
		b.showLimits(ctx, api, chat, msg, arg(1))
	case "limc": // custom limit input: limc:<id>
		uid := arg(1)
		b.askForUser(ctx, api, chat, "limit", uid, b.tr(ctx, "📶 Введите лимит трафика в ГБ (например <code>150</code>, или <code>0</code> — без лимита):", "📶 Enter traffic limit in GB (e.g. <code>150</code>, or <code>0</code> for unlimited):"), "u:"+strconv.FormatInt(uid, 10))
	case "ul2": // set limit: ul2:<id>:<GiB, 0 = unlimited>
		lim := arg(2) << 30
		if _, err := b.svc.SetUserTrafficLimit(ctx, actor, arg(1), &lim); err != nil {
			toast = errText(err)
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "dev":
		b.showDevices(ctx, api, chat, msg, arg(1))
	case "dd": // delete device: dd:<user>:<device>
		if err := b.svc.DeleteDevice(ctx, actor, arg(1), arg(2)); err != nil {
			toast = errText(err)
		} else {
			toast = b.tr(ctx, "Устройство отвязано", "Device removed")
		}
		b.showDevices(ctx, api, chat, msg, arg(1))
	case "rl": // new link: confirm first
		b.confirm(ctx, api, chat, msg, b.tr(ctx,
			"🔗 Выпустить новую ссылку подписки? Старая перестанет работать, пользователю нужно будет добавить новую.",
			"🔗 Reissue subscription link? The old link will stop working."), "rl!:"+parts[1], "u:"+parts[1])
	case "rl!":
		if _, err := b.svc.ReissueUser(ctx, actor, arg(1), true, false); err != nil {
			toast = errText(err)
		} else {
			toast = b.tr(ctx, "Новая ссылка выпущена", "New link issued")
		}
		b.showUser(ctx, api, chat, msg, arg(1), "")
	case "qr":
		b.sendQR(ctx, api, chat, arg(1))
	case "del":
		u, err := b.svc.User(ctx, arg(1))
		if err != nil {
			toast = errText(err)
			return
		}
		b.confirm(ctx, api, chat, msg, fmt.Sprintf(b.tr(ctx, "🗑 Удалить <b>%s</b>? Это нельзя отменить.", "🗑 Delete <b>%s</b>? This cannot be undone."), esc(u.Username)), "del!:"+parts[1], "u:"+parts[1])
	case "del!":
		if err := b.svc.DeleteUser(ctx, actor, arg(1)); err != nil {
			toast = errText(err)
			return
		}
		toast = b.tr(ctx, "Пользователь удалён", "User deleted")
		b.showUsers(ctx, api, chat, msg, 0)
	case "nodes":
		b.showNodes(ctx, api, chat, msg)
	case "n": // node card: n:<id>
		b.showNode(ctx, api, chat, msg, arg(1), "")
	case "nd": // toggle node confirm: nd:<id>:<0|1>
		nid := arg(1)
		on := arg(2) == 1
		n, err := b.svc.Node(ctx, nid)
		if err != nil {
			toast = errText(err)
			return
		}
		prompt := fmt.Sprintf(b.tr(ctx, "⏸ Отключить ноду <b>%s</b>? Она пропадёт из подписок пользователей.", "⏸ Disable node <b>%s</b>? It will be removed from user subscriptions."), esc(n.Name))
		if on {
			prompt = fmt.Sprintf(b.tr(ctx, "▶️ Включить ноду <b>%s</b>?", "▶️ Enable node <b>%s</b>?"), esc(n.Name))
		}
		s := strconv.FormatInt(nid, 10)
		b.confirm(ctx, api, chat, msg, prompt, fmt.Sprintf("nd!:%s:%d", s, arg(2)), "n:"+s)
	case "nd!": // toggle node confirmed: nd!:<id>:<0|1>
		nid := arg(1)
		on := arg(2) == 1
		n, err := b.svc.Node(ctx, nid)
		if err != nil {
			toast = errText(err)
			return
		}
		if _, err := b.svc.UpdateNode(ctx, actor, nid, service.NodeInput{Name: n.Name, Country: n.Country, Domain: n.Domain, Manual: n.Manual}, on); err != nil {
			toast = errText(err)
			b.showNode(ctx, api, chat, msg, nid, b.tr(ctx, "Не получилось: ", "Failed: ")+esc(errText(err)))
			return
		}
		if on {
			toast = b.tr(ctx, "Нода включена", "Node enabled")
		} else {
			toast = b.tr(ctx, "Нода отключена", "Node disabled")
		}
		b.showNode(ctx, api, chat, msg, nid, "")
	case "login":
		b.sendLoginLink(ctx, api, q.From.ID, chat)
	case "ss":
		b.showSessions(ctx, api, chat, msg, "")
	case "fw":
		b.showFirewall(ctx, api, chat, msg, "")
	case "fwu", "fwoff", "fwoff!", "fwon":
		toast = b.firewallAction(ctx, api, chat, msg, parts[0])
	case "sx": // end one session: sx:<id>
		n, err := b.svc.EndWebSessions(ctx, actor, parts[1], "")
		switch {
		case err != nil:
			toast = errText(err)
		case n == 0:
			toast = b.tr(ctx, "Сессия уже завершена", "Session already ended")
		default:
			toast = b.tr(ctx, "Сессия завершена", "Session ended")
		}
		b.showSessions(ctx, api, chat, msg, "")
	case "sxa":
		b.confirm(ctx, api, chat, msg, b.tr(ctx,
			"⛔ Завершить все сессии веб-панели? Войти снова можно будет кнопкой «Войти в панель».",
			"⛔ End all web panel sessions? You can sign in again with «Sign in»."), "sxa!", "ss")
	case "sxa!":
		n, err := b.svc.EndWebSessions(ctx, actor, "", "")
		if err != nil {
			toast = errText(err)
		}
		b.showSessions(ctx, api, chat, msg, fmt.Sprintf(b.tr(ctx, "Завершено сессий: %d", "Sessions ended: %d"), n))
	case "bk":
		toast = b.tr(ctx, "Готовлю бэкап…", "Creating backup…")
		go b.backupNow(context.WithoutCancel(ctx), api, chat)
	}
}

func errText(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, service.ErrInvalid.Error()+": ")
	if errors.Is(err, service.ErrNotFound) {
		return "Не найдено — возможно, уже удалено"
	}
	if len(s) > 180 {
		s = s[:180]
	}
	return s
}

func (b *Bot) confirm(ctx context.Context, api *client, chat, msg int64, text, yes, no string) {
	b.show(ctx, api, chat, msg, text, Keyboard{row(btn(b.tr(ctx, "Да", "Yes"), yes), btn(b.tr(ctx, "Нет", "No"), no))})
}

// ---- menu ----

func (b *Bot) menuText(ctx context.Context) string {
	o, err := b.svc.Overview(ctx)
	if err != nil {
		return "vynel"
	}
	total := 0
	for _, n := range o.UsersByStatus {
		total += n
	}
	nodes, _ := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	up, all := 0, 0
	for _, ns := range nodes {
		if !ns.Node.Enabled {
			continue
		}
		all++
		if ns.State() == service.NodeInSync {
			up++
		}
	}
	if b.isEN(ctx) {
		nodeLine := fmt.Sprintf("🛰 Nodes: %d of %d healthy", up, all)
		if up < all {
			nodeLine = fmt.Sprintf("⚠️ Nodes: %d of %d healthy", up, all)
		}
		return fmt.Sprintf("<b>vynel</b>\n\n👥 Users: %d (%d active) · online %d\n📶 Today %s · 30d %s\n%s",
			total, o.UsersByStatus[store.StatusActive], o.OnlineNow, b.gb(ctx, o.TodayBytes), b.gb(ctx, o.MonthBytes), nodeLine)
	}
	nodeLine := fmt.Sprintf("🛰 Ноды: %d из %d работают", up, all)
	if up < all {
		nodeLine = "⚠️ " + nodeLine[len("🛰 "):]
	}
	return fmt.Sprintf("<b>vynel</b>\n\n👥 Пользователи: %d (%d активных) · онлайн %d\n📶 Сегодня %s · за 30 дней %s\n%s",
		total, o.UsersByStatus[store.StatusActive], o.OnlineNow, b.gb(ctx, o.TodayBytes), b.gb(ctx, o.MonthBytes), nodeLine)
}

func (b *Bot) menuKeyboard(ctx context.Context) Keyboard {
	return Keyboard{
		row(btn(b.tr(ctx, "👥 Пользователи", "👥 Users"), "ulr"), btn(b.tr(ctx, "➕ Новый", "➕ New"), "nu")),
		row(btn(b.tr(ctx, "🔎 Найти", "🔎 Search"), "find"), btn(b.tr(ctx, "🛰 Ноды", "🛰 Nodes"), "nodes")),
		row(btn(b.tr(ctx, "☀️ Сводка", "☀️ Summary"), "sum"), btn(b.tr(ctx, "🔐 Сессии", "🔐 Sessions"), "ss")),
		row(btn(b.tr(ctx, "🔑 Войти в панель", "🔑 Sign in"), "login"), btn(b.tr(ctx, "🧱 Файрвол", "🧱 Firewall"), "fw")),
		row(btn(b.tr(ctx, "💾 Бэкап сейчас", "💾 Backup now"), "bk"), btn(b.tr(ctx, "🔄 Обновить", "🔄 Refresh"), "menu")),
	}
}

func (b *Bot) sendMenu(ctx context.Context, api *client, chat int64) {
	_, _ = api.send(ctx, chat, b.menuText(ctx), b.menuKeyboard(ctx))
}

func (b *Bot) showMenu(ctx context.Context, api *client, chat, msg int64) {
	b.show(ctx, api, chat, msg, b.menuText(ctx), b.menuKeyboard(ctx))
}

// ---- users ----

func (b *Bot) filterUsers(all []*store.User, filter string, now time.Time) []*store.User {
	if filter == "" {
		return all
	}
	nowUnix := now.Unix()
	onlineCutoff := now.Add(-service.OnlineWindow).Unix()
	soonCutoff := nowUnix + 7*86400
	out := make([]*store.User, 0, len(all))
	for _, u := range all {
		switch filter {
		case "online":
			if u.OnlineAt != nil && *u.OnlineAt >= onlineCutoff {
				out = append(out, u)
			}
		case "soon":
			if u.Status == store.StatusActive && u.ExpireAt != nil && *u.ExpireAt > nowUnix && *u.ExpireAt <= soonCutoff {
				out = append(out, u)
			}
		case "limited":
			if u.Status == store.StatusLimited {
				out = append(out, u)
			}
		case "expired":
			if u.Status == store.StatusExpired {
				out = append(out, u)
			}
		default:
			out = append(out, u)
		}
	}
	return out
}

func (b *Bot) showUsers(ctx context.Context, api *client, chat, msg int64, page int) {
	st := b.getUserListState(chat)
	all, err := b.svc.Users(ctx, store.UserFilter{Search: st.search})
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Ошибка: ", "Error: ")+esc(err.Error()), Keyboard{row(btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"))})
		return
	}
	now := b.cfg.Now()
	all = b.filterUsers(all, st.filter, now)
	if st.search != "" && st.filter == "" && len(all) == 1 && page == 0 {
		b.showUser(ctx, api, chat, msg, all[0].ID, "")
		return
	}
	pages := (len(all) + pageSize - 1) / pageSize
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = max(0, pages-1)
	}
	title := fmt.Sprintf(b.tr(ctx, "👥 <b>Пользователи</b>: %d", "👥 <b>Users</b>: %d"), len(all))
	if st.search != "" {
		title = fmt.Sprintf(b.tr(ctx, "🔎 «%s»: найдено %d", "🔎 «%s»: found %d"), esc(st.search), len(all))
	}
	if pages > 1 {
		title += fmt.Sprintf(b.tr(ctx, " · стр. %d/%d", " · p. %d/%d"), page+1, pages)
	}
	if len(all) == 0 {
		title += b.tr(ctx, "\n\nНикого нет.", "\n\nNo users.")
	}
	fbtn := func(key, ru, en string) Button {
		lbl := b.tr(ctx, ru, en)
		if st.filter == key || (key == "all" && st.filter == "") {
			lbl = "✓ " + lbl
		}
		return btn(lbl, "uf:"+key)
	}
	kb := Keyboard{
		row(fbtn("all", "Все", "All"), fbtn("online", "Онлайн", "Online"), fbtn("soon", "Скоро", "Soon")),
		row(fbtn("limited", "Лимит", "Limited"), fbtn("expired", "Истекли", "Expired")),
	}
	for _, u := range all[min(page*pageSize, len(all)):min((page+1)*pageSize, len(all))] {
		label := statusIcon[u.Status] + " " + u.Username
		if u.ExpireAt != nil {
			d := int(time.Unix(*u.ExpireAt, 0).Sub(now).Hours() / 24)
			if d >= 0 {
				label += fmt.Sprintf(b.tr(ctx, " · %d дн", " · %d d"), d)
			}
		}
		kb = append(kb, row(btn(label, "u:"+strconv.FormatInt(u.ID, 10))))
	}
	var nav []Button
	if page > 0 {
		nav = append(nav, btn(b.tr(ctx, "‹ Назад", "‹ Prev"), "ul:"+strconv.Itoa(page-1)))
	}
	if page+1 < pages {
		nav = append(nav, btn(b.tr(ctx, "Дальше ›", "Next ›"), "ul:"+strconv.Itoa(page+1)))
	}
	if len(nav) > 0 {
		kb = append(kb, nav)
	}
	if st.search != "" {
		kb = append(kb, row(btn(b.tr(ctx, "✖️ Сбросить поиск", "✖️ Clear search"), "ulr")))
	}
	kb = append(kb, row(btn(b.tr(ctx, "➕ Новый", "➕ New"), "nu"), btn(b.tr(ctx, "🔎 Найти", "🔎 Search"), "find"), btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu")))
	b.show(ctx, api, chat, msg, title, kb)
}

func (b *Bot) userText(ctx context.Context, u *store.User) string {
	now := b.cfg.Now()
	var sb strings.Builder
	fmt.Fprintf(&sb, "👤 <b>%s</b> — %s %s\n", esc(u.Username), statusIcon[u.Status], b.statusLabel(ctx, u.Status))
	if u.ExpireAt != nil {
		d := time.Unix(*u.ExpireAt, 0).Sub(now)
		left := b.tr(ctx, "истёк", "expired")
		if d > 0 {
			left = fmt.Sprintf(b.tr(ctx, "ещё %d дн", "%d d left"), int(d.Hours()/24))
		}
		fmt.Fprintf(&sb, b.tr(ctx, "📅 до %s (%s)\n", "📅 until %s (%s)\n"), b.fmtTime(ctx, *u.ExpireAt, "02.01.2006"), left)
	} else {
		sb.WriteString(b.tr(ctx, "📅 бессрочно\n", "📅 no expiry\n"))
	}
	limit := "∞"
	if u.TrafficLimitBytes != nil {
		limit = b.gb(ctx, *u.TrafficLimitBytes)
	}
	fmt.Fprintf(&sb, b.tr(ctx, "📶 %s из %s · %s\n", "📶 %s of %s · %s\n"), b.gb(ctx, u.TrafficUsedBytes), limit, b.resetLabel(ctx, u.ResetStrategy))
	devs, _ := b.svc.Devices(ctx, u.ID)
	lim := b.tr(ctx, "по умолчанию", "default")
	if u.HWIDLimit != nil {
		lim = strconv.FormatInt(*u.HWIDLimit, 10)
		if *u.HWIDLimit == 0 {
			lim = "∞"
		}
	} else if def, _ := b.svc.Setting(ctx, service.SettingHWIDLimit, "0"); def != "" {
		lim = def
	}
	if u.HWIDOff {
		sb.WriteString(b.tr(ctx, "📱 HWID не проверяется\n", "📱 HWID check off\n"))
	} else {
		fmt.Fprintf(&sb, b.tr(ctx, "📱 устройства: %d из %s\n", "📱 devices: %d of %s\n"), len(devs), lim)
	}
	if gs, _ := b.svc.UserGroupIDs(ctx, u.ID); len(gs) > 0 {
		names := []string{}
		all, _ := b.svc.Groups(ctx)
		for _, g := range all {
			if slices.Contains(gs, g.ID) {
				names = append(names, g.Name)
			}
		}
		fmt.Fprintf(&sb, "👥 %s\n", esc(strings.Join(names, ", ")))
	} else {
		sb.WriteString(b.tr(ctx, "👥 без групп — серверов в подписке не будет\n", "👥 no groups — subscription will be empty\n"))
	}
	if u.TelegramID != nil {
		fmt.Fprintf(&sb, "🆔 Telegram ID: <code>%d</code>\n", *u.TelegramID)
	}
	fmt.Fprintf(&sb, b.tr(ctx, "🕒 онлайн: %s\n", "🕒 online: %s\n"), b.ago(ctx, now, u.OnlineAt))
	if u.Note != "" {
		fmt.Fprintf(&sb, "📝 %s\n", esc(u.Note))
	}
	if url, err := b.svc.SubscriptionURL(ctx, u); err == nil {
		fmt.Fprintf(&sb, "\n🔗 <code>%s</code>", esc(url))
	}
	return sb.String()
}

func (b *Bot) showUser(ctx context.Context, api *client, chat, msg, id int64, notice string) {
	u, err := b.svc.User(ctx, id)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Пользователь не найден — возможно, удалён.", "User not found — may have been deleted."), Keyboard{row(btn(b.tr(ctx, "👥 К списку", "👥 Back to list"), "ulr"))})
		return
	}
	s := strconv.FormatInt(id, 10)
	toggle := btn(b.tr(ctx, "⏸ Отключить", "⏸ Disable"), "ue:"+s+":0")
	if u.Disabled {
		toggle = btn(b.tr(ctx, "▶️ Включить", "▶️ Enable"), "ue:"+s+":1")
	}
	text := b.userText(ctx, u)
	if notice != "" {
		text = notice + "\n\n" + text
	}
	b.show(ctx, api, chat, msg, text, Keyboard{
		row(btn(b.tr(ctx, "+7 дн", "+7d"), "uxd:"+s+":7"), btn(b.tr(ctx, "+1 мес", "+1m"), "ux:"+s+":1"), btn(b.tr(ctx, "+3 мес", "+3m"), "ux:"+s+":3"), btn(b.tr(ctx, "+6 мес", "+6m"), "ux:"+s+":6"), btn(b.tr(ctx, "+12 мес", "+12m"), "ux:"+s+":12")),
		row(toggle, btn(b.tr(ctx, "🔄 Сбросить трафик", "🔄 Reset traffic"), "ur:"+s)),
		row(btn(b.tr(ctx, "📱 Устройства", "📱 Devices"), "dev:"+s), btn(b.tr(ctx, "📶 Лимит", "📶 Limit"), "lim:"+s)),
		row(btn(b.tr(ctx, "👥 Группы", "👥 Groups"), "ug:"+s), btn(b.tr(ctx, "📝 Заметка", "📝 Note"), "un:"+s)),
		row(btn(b.tr(ctx, "🖼 QR-код", "🖼 QR"), "qr:"+s), btn(b.tr(ctx, "🔗 Новая ссылка", "🔗 Reissue link"), "rl:"+s)),
		row(btn(b.tr(ctx, "🗑 Удалить", "🗑 Delete"), "del:"+s), btn(b.tr(ctx, "👥 К списку", "👥 List"), "ulr")),
	})
}

func (b *Bot) showUserGroups(ctx context.Context, api *client, chat, msg, id int64) {
	u, err := b.svc.User(ctx, id)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Пользователь не найден.", "User not found."), Keyboard{row(btn(b.tr(ctx, "👥 К списку", "👥 List"), "ulr"))})
		return
	}
	groups, _ := b.svc.Groups(ctx)
	cur, _ := b.svc.UserGroupIDs(ctx, id)
	s := strconv.FormatInt(id, 10)
	text := fmt.Sprintf(b.tr(ctx, "👥 <b>Группы %s</b>\nНажмите на группу, чтобы добавить или убрать:", "👥 <b>Groups of %s</b>\nTap a group to toggle:"), esc(u.Username))
	var kb Keyboard
	for _, g := range groups {
		mark := "⬜️ "
		if slices.Contains(cur, g.ID) {
			mark = "✅ "
		}
		kb = append(kb, row(btn(mark+truncate(g.Name, 36), fmt.Sprintf("ugt:%s:%d", s, g.ID))))
	}
	if len(groups) == 0 {
		text += b.tr(ctx, "\n\nГрупп пока нет.", "\n\nNo groups yet.")
	}
	kb = append(kb, row(btn(b.tr(ctx, "« Назад", "« Back"), "u:"+s)))
	b.show(ctx, api, chat, msg, text, kb)
}

func (b *Bot) showLimits(ctx context.Context, api *client, chat, msg, id int64) {
	s := strconv.FormatInt(id, 10)
	unit := b.tr(ctx, "ГБ", "GB")
	var opts []Button
	for _, g := range []int64{50, 100, 200, 500, 1000} {
		opts = append(opts, btn(fmt.Sprintf("%d %s", g, unit), fmt.Sprintf("ul2:%s:%d", s, g)))
	}
	b.show(ctx, api, chat, msg, b.tr(ctx, "📶 Лимит трафика за период:", "📶 Traffic limit per period:"), Keyboard{
		opts[:3],
		opts[3:],
		row(btn(b.tr(ctx, "∞ без лимита", "∞ unlimited"), "ul2:"+s+":0"), btn(b.tr(ctx, "✏️ Свой лимит", "✏️ Custom"), "limc:"+s)),
		row(btn(b.tr(ctx, "« Назад", "« Back"), "u:"+s)),
	})
}

func (b *Bot) showDevices(ctx context.Context, api *client, chat, msg, id int64) {
	u, err := b.svc.User(ctx, id)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Пользователь не найден.", "User not found."), Keyboard{row(btn(b.tr(ctx, "👥 К списку", "👥 List"), "ulr"))})
		return
	}
	ds, _ := b.svc.Devices(ctx, id)
	s := strconv.FormatInt(id, 10)
	text := fmt.Sprintf(b.tr(ctx, "📱 <b>Устройства %s</b>: %d", "📱 <b>Devices of %s</b>: %d"), esc(u.Username), len(ds))
	if len(ds) == 0 {
		text += b.tr(ctx, "\n\nПоявятся после первого обновления подписки в приложении.", "\n\nDevices appear after the first subscription fetch in the app.")
	}
	var kb Keyboard
	for _, d := range ds {
		name := strings.TrimSpace(d.Model + " " + d.Platform + " " + d.OSVersion)
		if name == "" {
			name = b.tr(ctx, "устройство", "device")
		}
		last := d.LastSeen
		text += fmt.Sprintf("\n• %s — %s", esc(name), b.ago(ctx, b.cfg.Now(), &last))
		kb = append(kb, row(btn(b.tr(ctx, "✖️ Отвязать ", "✖️ Remove ")+truncate(name, 30), fmt.Sprintf("dd:%s:%d", s, d.ID))))
	}
	kb = append(kb, row(btn(b.tr(ctx, "« Назад", "« Back"), "u:"+s)))
	b.show(ctx, api, chat, msg, text, kb)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func (b *Bot) sendQR(ctx context.Context, api *client, chat, id int64) {
	u, err := b.svc.User(ctx, id)
	if err != nil {
		return
	}
	url, err := b.svc.SubscriptionURL(ctx, u)
	if err != nil {
		_, _ = api.send(ctx, chat, b.tr(ctx, "Нет ссылки: ", "No link: ")+esc(err.Error()), nil)
		return
	}
	png, err := qrcode.Encode(url, qrcode.Medium, 512)
	if err != nil {
		return
	}
	_ = api.sendPhoto(ctx, chat, "qr.png", png, b.tr(ctx, "Подписка ", "Subscription ")+"<b>"+esc(u.Username)+"</b>\n<code>"+esc(url)+"</code>")
}

// newUser starts creating a user: with one template it is created at once, otherwise the
// template is chosen with buttons.
func (b *Bot) newUser(ctx context.Context, api *client, chat, msg int64, name string) {
	name = strings.TrimSpace(name)
	tpls, err := b.svc.UserTemplates(ctx)
	if err != nil || len(tpls) <= 1 || len(name) > 50 {
		b.createUser(ctx, api, chat, msg, name, 0)
		return
	}
	var kb Keyboard
	for _, t := range tpls {
		label := t.Name
		if t.IsDefault {
			label += " ✓"
		}
		kb = append(kb, row(btn(label, fmt.Sprintf("nt:%d:%s", t.ID, name))))
	}
	kb = append(kb, row(btn(b.tr(ctx, "Отмена", "Cancel"), "menu")))
	b.show(ctx, api, chat, msg, fmt.Sprintf(b.tr(ctx, "➕ <b>%s</b>: выберите шаблон", "➕ <b>%s</b>: choose template"), esc(name)), kb)
}

func (b *Bot) createUser(ctx context.Context, api *client, chat, msg int64, name string, tplID int64) {
	u, err := b.svc.CreateUser(ctx, actorOf(chat), service.CreateUserInput{Username: name, TemplateID: tplID})
	if err != nil {
		text := b.tr(ctx, "Не получилось: ", "Failed: ") + esc(errText(err))
		if errors.Is(err, service.ErrConflict) {
			text = fmt.Sprintf(b.tr(ctx, "Пользователь <b>%s</b> уже есть.", "User <b>%s</b> already exists."), esc(name))
		}
		b.show(ctx, api, chat, msg, text, Keyboard{row(btn(b.tr(ctx, "➕ Другое имя", "➕ Another name"), "nu"), btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"))})
		return
	}
	b.showUser(ctx, api, chat, msg, u.ID, b.tr(ctx, "✅ Создан. Отправьте пользователю ссылку ниже или QR-код.", "✅ Created. Send the subscription link or QR code below."))
}

// ---- nodes ----

var nodeIcon = map[string]string{
	service.NodeInSync: "🟢", service.NodeSyncing: "🟡", service.NodeOffline: "🔴", service.NodePending: "⏳", service.NodeDisabled: "⚪️",
}

var nodeTextRU = map[string]string{
	service.NodeInSync: "работает", service.NodeSyncing: "применяет настройки", service.NodeOffline: "нет связи",
	service.NodePending: "ждёт подключения", service.NodeDisabled: "выключена",
}

var nodeTextEN = map[string]string{
	service.NodeInSync: "healthy", service.NodeSyncing: "applying config", service.NodeOffline: "offline",
	service.NodePending: "pending setup", service.NodeDisabled: "disabled",
}

func (b *Bot) nodeStateLabel(ctx context.Context, st string) string {
	if b.isEN(ctx) {
		return nodeTextEN[st]
	}
	return nodeTextRU[st]
}

func (b *Bot) showNodes(ctx context.Context, api *client, chat, msg int64) {
	ns, err := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Ошибка: ", "Error: ")+esc(err.Error()), nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(b.tr(ctx, "🛰 <b>Ноды</b>\n", "🛰 <b>Nodes</b>\n"))
	now := b.cfg.Now()
	var kb Keyboard
	for _, s := range ns {
		n := s.Node
		st := s.State()
		fmt.Fprintf(&sb, "\n%s <b>%s %s</b> (%s) — %s", nodeIcon[st], xrayconf.CountryFlag(n.Country), esc(n.Name), n.Code, b.nodeStateLabel(ctx, st))
		if m := s.Metrics; m != nil && st != service.NodeOffline {
			mem := 0.0
			if m.MemTotal > 0 {
				mem = 100 * float64(m.MemUsed) / float64(m.MemTotal)
			}
			fmt.Fprintf(&sb, b.tr(ctx, "\n    онлайн %d · CPU %.0f%% · RAM %.0f%% · сегодня %s", "\n    online %d · CPU %.0f%% · RAM %.0f%% · today %s"), m.Online, m.CPU, mem, b.gb(ctx, s.TodayBytes))
		}
		if st == service.NodeOffline {
			fmt.Fprintf(&sb, b.tr(ctx, "\n    последняя связь: %s", "\n    last seen: %s"), b.ago(ctx, now, n.LastSeenAt))
		}
		if len(n.Warnings) > 0 || n.LastError != "" {
			fmt.Fprintf(&sb, "\n    ⚠️ %s", esc(truncate(strings.TrimSpace(n.LastError+" "+strings.Join(n.Warnings, "; ")), 160)))
		}
		kb = append(kb, row(btn(fmt.Sprintf("%s %s %s", nodeIcon[st], xrayconf.CountryFlag(n.Country), truncate(n.Name, 28)), "n:"+strconv.FormatInt(n.ID, 10))))
	}
	if len(ns) == 0 {
		sb.WriteString(b.tr(ctx, "\nНод нет.", "\nNo nodes."))
	}
	kb = append(kb, row(btn(b.tr(ctx, "🔄 Обновить", "🔄 Refresh"), "nodes"), btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu")))
	b.show(ctx, api, chat, msg, sb.String(), kb)
}

func (b *Bot) showNode(ctx context.Context, api *client, chat, msg, id int64, notice string) {
	ns, err := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	if err != nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Ошибка: ", "Error: ")+esc(err.Error()), Keyboard{row(btn(b.tr(ctx, "« К нодам", "« Nodes"), "nodes"))})
		return
	}
	var found *service.NodeStatus
	for i := range ns {
		if ns[i].Node.ID == id {
			found = &ns[i]
			break
		}
	}
	if found == nil {
		b.show(ctx, api, chat, msg, b.tr(ctx, "Нода не найдена.", "Node not found."), Keyboard{row(btn(b.tr(ctx, "« К нодам", "« Nodes"), "nodes"))})
		return
	}
	n := found.Node
	st := found.State()
	var sb strings.Builder
	if notice != "" {
		sb.WriteString(notice + "\n\n")
	}
	fmt.Fprintf(&sb, "%s <b>%s %s</b> (%s) — %s\n", nodeIcon[st], xrayconf.CountryFlag(n.Country), esc(n.Name), n.Code, b.nodeStateLabel(ctx, st))
	if n.Domain != "" {
		fmt.Fprintf(&sb, "🌐 <code>%s</code>\n", esc(n.Domain))
	}
	if m := found.Metrics; m != nil && st != service.NodeOffline {
		mem := 0.0
		if m.MemTotal > 0 {
			mem = 100 * float64(m.MemUsed) / float64(m.MemTotal)
		}
		fmt.Fprintf(&sb, b.tr(ctx, "👥 Онлайн: <b>%d</b> · 📶 Сегодня: <b>%s</b>\n", "👥 Online: <b>%d</b> · 📶 Today: <b>%s</b>\n"), m.Online, b.gb(ctx, found.TodayBytes))
		fmt.Fprintf(&sb, "⚙️ CPU %.0f%% · RAM %.0f%% · load %.2f\n", m.CPU, mem, m.Load1)
	} else {
		fmt.Fprintf(&sb, b.tr(ctx, "📶 Сегодня: <b>%s</b>\n", "📶 Today: <b>%s</b>\n"), b.gb(ctx, found.TodayBytes))
	}
	if st == service.NodeOffline {
		fmt.Fprintf(&sb, b.tr(ctx, "🕒 Последняя связь: %s\n", "🕒 Last seen: %s\n"), b.ago(ctx, b.cfg.Now(), n.LastSeenAt))
	}
	if n.LastError != "" {
		fmt.Fprintf(&sb, b.tr(ctx, "\n⚠️ <b>Ошибка:</b>\n<code>%s</code>\n", "\n⚠️ <b>Last error:</b>\n<code>%s</code>\n"), esc(truncate(n.LastError, 400)))
	}
	if len(n.Warnings) > 0 {
		fmt.Fprintf(&sb, "\n⚠️ %s\n", esc(truncate(strings.Join(n.Warnings, "; "), 240)))
	}
	s := strconv.FormatInt(n.ID, 10)
	toggle := btn(b.tr(ctx, "⏸ Отключить", "⏸ Disable"), "nd:"+s+":0")
	if !n.Enabled {
		toggle = btn(b.tr(ctx, "▶️ Включить", "▶️ Enable"), "nd:"+s+":1")
	}
	kb := Keyboard{row(toggle)}
	if base, err := b.svc.WebURL(ctx); err == nil && base != "" {
		kb = append(kb, row(Button{Text: b.tr(ctx, "📱 Открыть в панели", "📱 Open in panel"), WebApp: &WebApp{URL: base + "#/nodes/" + s}}))
	}
	kb = append(kb, row(btn(b.tr(ctx, "🔄 Обновить", "🔄 Refresh"), "n:"+s), btn(b.tr(ctx, "« К нодам", "« Nodes"), "nodes")))
	b.show(ctx, api, chat, msg, sb.String(), kb)
}

// ---- web login ----

// sendLoginLink sends a one-time link into the web panel and blanks it out when it expires.
func (b *Bot) sendLoginLink(ctx context.Context, api *client, from, chat int64) {
	if b.svc.LoginMode(ctx) == service.ModeMiniApp {
		if base, err := b.svc.WebURL(ctx); err == nil && base != "" {
			text := b.tr(ctx,
				"📱 <b>Вход только через Telegram Mini App</b>\nСсылки для браузера отключены политикой входа. Откройте панель прямо в Telegram:",
				"📱 <b>Telegram Mini App login only</b>\nBrowser login links are disabled by the login policy. Open the panel inside Telegram:")
			_, _ = api.send(ctx, chat, text, Keyboard{row(Button{Text: b.tr(ctx, "📱 Открыть в Telegram", "📱 Open in Telegram"), WebApp: &WebApp{URL: base}})})
			return
		}
	}
	link, exp, err := b.svc.LoginLink(ctx, actorOf(from))
	if err != nil {
		_, _ = api.send(ctx, chat, b.tr(ctx, "Не получилось: ", "Failed: ")+esc(errText(err)), nil)
		return
	}
	text := fmt.Sprintf(b.tr(ctx, "🔑 <b>Вход в панель</b>\nСсылка работает до %s и только один раз.", "🔑 <b>Panel sign-in</b>\nValid until %s, single use."), b.fmtTime(ctx, exp.Unix(), "15:04:05"))
	kb := Keyboard{{{Text: b.tr(ctx, "Открыть в браузере", "Open in browser"), URL: link}}}
	if base, err := b.svc.WebURL(ctx); err == nil && base != "" {
		kb = append(kb, row(Button{Text: b.tr(ctx, "📱 Открыть в Telegram", "📱 Open in Telegram"), WebApp: &WebApp{URL: base}}))
	}
	m, err := api.send(ctx, chat, text, kb)
	if err != nil {
		return
	}
	// Only the newest link stays in the chat.
	b.mu.Lock()
	if b.loginMsg == nil {
		b.loginMsg = map[int64]int64{}
	}
	prev := b.loginMsg[chat]
	b.loginMsg[chat] = m.MessageID
	b.mu.Unlock()
	if prev != 0 {
		_ = api.deleteMessage(ctx, chat, prev)
	}
	b.log.Info("web login link issued via telegram", "admin", from)
	go func() {
		wait := time.Until(exp) + time.Second
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		expiredText := b.tr(ctx,
			"🔑 Ссылка входа истекла. Новая — кнопка «"+keyLogin+"» внизу",
			"🔑 Login link expired. Tap «"+keyLoginEN+"» below for a new one")
		_ = api.edit(context.WithoutCancel(ctx), chat, m.MessageID, expiredText, nil)
	}()
}
