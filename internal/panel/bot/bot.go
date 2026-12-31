package bot

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

// Config configures the bot.
type Config struct {
	Service   *service.Service
	DataDir   string           // panel data directory (backups)
	Version   string           // goes into backups
	Connected func(int64) bool // live node sessions (reconciler)
	Log       *slog.Logger
	API       string        // Bot API endpoint; tests use a fake one
	Poll      time.Duration // long poll timeout (default 25 s)
	Tick      time.Duration // alert/backup check interval (default 20 s)
	Now       func() time.Time
}

// Status is what the web panel shows about the bot.
type Status struct {
	Running  bool   `json:"running"`
	Paused   bool   `json:"paused,omitempty"`
	Username string `json:"username,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Bot is the Telegram bot.
type Bot struct {
	cfg Config
	svc *service.Service
	log *slog.Logger

	mu       sync.Mutex
	status   Status
	api      *client
	pending  map[int64]pendingInput  // chat -> what the next text message means
	userList map[int64]userListState // chat -> current search query and status filter in /users
	menuSet  map[int64]string        // chat -> Mini App URL its menu button opens
	loginMsg map[int64]int64         // chat -> the latest sign-in link message (the older one is deleted)
	quickMu  sync.Mutex              // one quick-buttons check-and-send at a time
	backupMu sync.Mutex              // serializes VACUUM INTO and local backup file writes
	wake     chan struct{}           // immediate re-check of bot.token / bot.paused

	alerts  alertState
	backup  backupState
	watchSt watchState
}

type pendingInput struct {
	kind   string // "newuser" | "search" | "note" | "limit"
	msg    int64  // the prompt message, edited/deleted when done
	userID int64  // target user for "note" / "limit"
}

type userListState struct {
	search string
	filter string // "" | "online" | "soon" | "limited" | "expired"
}

// New creates the bot. It does nothing until Run.
func New(cfg Config) *Bot {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.API == "" {
		cfg.API = DefaultAPI
	}
	if cfg.Poll == 0 {
		cfg.Poll = 25 * time.Second
	}
	if cfg.Tick == 0 {
		cfg.Tick = 20 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Bot{cfg: cfg, svc: cfg.Service, log: cfg.Log, pending: map[int64]pendingInput{}, userList: map[int64]userListState{}, wake: make(chan struct{}, 1)}
}

// SyncNow triggers an immediate check of bot.token and bot.paused (for migration handoff).
func (b *Bot) SyncNow() {
	if b == nil || b.wake == nil {
		return
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Status reports whether the bot is connected to Telegram.
func (b *Bot) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *Bot) setStatus(s Status) {
	b.mu.Lock()
	b.status = s
	b.mu.Unlock()
}

func (b *Bot) client() *client {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.api
}

// Run runs the bot until ctx ends. It follows bot.token and bot.paused: no token or paused =
// idle, a new token or resume = restart with it.
func (b *Bot) Run(ctx context.Context) error {
	start := func(tok string) func() {
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.runWith(rctx, tok)
		}()
		return func() { cancel(); <-done }
	}
	cur, curPaused, stop := "", false, func() {}
	defer func() { stop() }()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		rawTok := b.svc.BotToken(ctx)
		paused := b.svc.BotPaused(ctx)
		want := rawTok
		if paused {
			want = ""
		}
		if want != cur || paused != curPaused {
			stop()
			stop, cur, curPaused = func() {}, want, paused
			b.setStatus(Status{Paused: paused && rawTok != ""})
			if want != "" {
				stop = start(want)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-b.wake:
		case <-t.C:
		}
	}
}

// runWith runs one bot session with a token until ctx ends, retrying on errors.
func (b *Bot) runWith(ctx context.Context, token string) {
	api := newClient(b.cfg.API, token)
	defer func() {
		b.mu.Lock()
		b.api = nil
		b.status = Status{}
		b.mu.Unlock()
	}()
	var me *User
	for {
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		var err error
		me, err = api.getMe(callCtx)
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == 401 {
			b.setStatus(Status{Error: "Telegram не принял токен (401): проверьте его в @BotFather"})
			b.log.Error("telegram bot: invalid token (401)")
			<-ctx.Done()
			return
		}
		b.setStatus(Status{Error: err.Error()})
		b.log.Warn("telegram bot: cannot start", "err", err)
		if !sleep(ctx, 30*time.Second) {
			return
		}
	}
	// A leftover webhook from another integration blocks long-polling (getUpdates) with 409 Conflict.
	{
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := api.deleteWebhook(callCtx); err != nil && ctx.Err() == nil {
			b.log.Warn("telegram deleteWebhook", "err", err)
		}
		cancel()
	}
	b.mu.Lock()
	b.api = api
	b.status = Status{Running: true, Username: me.Username}
	b.mu.Unlock()
	b.log.Info("telegram bot started", "username", me.Username)
	{
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_ = api.setCommands(callCtx, [][2]string{
			{"menu", "Главное меню"}, {"users", "Пользователи"}, {"new", "Новый пользователь: /new имя"},
			{"find", "Найти пользователя: /find имя"}, {"nodes", "Ноды"}, {"login", "Ссылка входа в веб-панель"},
			{"sessions", "Кто вошёл в веб-панель"}, {"summary", "Сводка за сутки"}, {"firewall", "Файрвол: разблокировать, выключить"},
			{"backup", "Бэкап сейчас"}, {"help", "Что умеет бот"},
		})
		cancel()
	}
	b.loadAlerts(ctx)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		b.watch(ctx)
	}()
	defer wg.Wait()

	var offset int64
	for ctx.Err() == nil {
		ups, err := api.getUpdates(ctx, offset, int(b.cfg.Poll/time.Second))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ae *apiError
			if errors.As(err, &ae) && ae.Code == 401 {
				b.setStatus(Status{Error: "Telegram не принял токен (401): проверьте его в @BotFather"})
				b.log.Error("telegram bot: invalid token (401)")
				<-ctx.Done()
				return
			}
			if errors.As(err, &ae) && ae.Code == 409 && strings.Contains(strings.ToLower(ae.Description), "webhook") {
				callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				_ = api.deleteWebhook(callCtx)
				cancel()
			}
			b.log.Warn("telegram getUpdates", "err", err)
			if !sleep(ctx, 5*time.Second) {
				return
			}
			continue
		}
		b.setStatus(Status{Running: true, Username: me.Username})
		for _, u := range ups {
			offset = u.UpdateID + 1
			b.handle(ctx, api, u)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// watch runs the periodic jobs (node alerts, apply errors, the panel address, the nightly
// backup, the daily summary, expiring API tokens) and passes sign-ins on as they happen.
func (b *Bot) watch(ctx context.Context) {
	t := time.NewTicker(b.cfg.Tick)
	defer t.Stop()
	for {
		b.checkNodes(ctx)
		b.checkApply(ctx)
		if api := b.client(); api != nil && b.svc.BotNotifyBilling(ctx) {
			if err := b.svc.DeliverPayments(ctx, func(chat int64, text string) error {
				_, err := b.sendNotify(ctx, api, chat, text, nil, false)
				return err
			}); err != nil {
				b.log.Warn("payment reminder delivery", "err", err)
			}
		}
		b.checkWebURL(ctx)
		b.checkExpiringTokens(ctx)
		b.maybeBackup(ctx)
		b.maybeSummary(ctx)
		b.setMenuButtons(ctx)
		b.ensureQuickKeys(ctx)
		b.dropLoginNotices(ctx)
		if !b.nextTick(ctx, t.C) {
			return
		}
	}
}

// nextTick waits for the next tick, passing sign-ins on to the admins meanwhile.
func (b *Bot) nextTick(ctx context.Context, tick <-chan time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case n := <-b.svc.Notices():
			switch {
			case n.Kind == "login" && n.Session != nil:
				b.onLogin(ctx, n.Session)
			case n.Kind == "ended":
				b.dropLoginNotices(ctx)
			case n.Kind == "login-blocked":
				b.onLoginBlocked(ctx, n)
			case n.Kind == "ip-limit":
				b.onIPLimit(ctx, n)
			case n.Kind == "billing":
				if b.svc.BotNotifyBilling(ctx) {
					b.toAdminsNotify(ctx, n.Text, nil, false)
				}
			case n.Kind == "integrations":
				if b.svc.BotNotifyIntegrations(ctx) {
					b.toAdminsNotify(ctx, n.Text, b.integrationsKB(ctx), false)
				}
			case n.Kind == "node-state":
				b.checkNodes(ctx)
			}
		case <-tick:
			return true
		}
	}
}

// setMenuButtons gives every admin's chat a «Панель» button that opens it as a Mini App, and
// keeps it in step with the panel address.
func (b *Bot) setMenuButtons(ctx context.Context) {
	api := b.client()
	url, err := b.svc.WebURL(ctx)
	if api == nil || err != nil || url == "" {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	label := b.tr(ctx, "Панель", "Panel")
	key := url + "|" + label
	b.mu.Lock()
	if b.menuSet == nil {
		b.menuSet = map[int64]string{}
	}
	var todo []int64
	for _, a := range admins {
		if b.menuSet[a.ID] != key {
			todo = append(todo, a.ID)
		}
	}
	b.mu.Unlock()
	for _, id := range todo {
		if err := api.setMenuButton(ctx, id, label, url); err == nil {
			b.mu.Lock()
			b.menuSet[id] = key
			b.mu.Unlock()
		}
	}
}

func (b *Bot) handle(ctx context.Context, api *client, u Update) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("telegram bot: handler panic", "panic", r)
		}
	}()
	switch {
	case u.CallbackQuery != nil:
		q := u.CallbackQuery
		if q.Message == nil || q.Message.Chat.Type != "private" || !b.svc.IsBotAdmin(ctx, q.From.ID) {
			api.answer(ctx, q.ID, "", false)
			return
		}
		b.onCallback(ctx, api, q)
	case u.Message != nil && u.Message.From != nil:
		m := u.Message
		if m.Chat.Type != "private" {
			return // groups are ignored: the bot is for admins in private chats only
		}
		if !b.svc.IsBotAdmin(ctx, m.From.ID) {
			b.onStranger(ctx, api, m)
			return
		}
		b.onMessage(ctx, api, m)
	}
}

// onStranger handles a message from someone who is not an admin: only "/start CODE" binds;
// everything else is ignored silently, so the bot does not reveal what it is.
func (b *Bot) onStranger(ctx context.Context, api *client, m *Message) {
	fields := strings.Fields(m.Text)
	if len(fields) == 0 {
		return
	}
	cmd, _, _ := strings.Cut(fields[0], "@")
	if !strings.EqualFold(cmd, "/start") {
		return
	}
	if len(fields) < 2 {
		b.log.Info("telegram bind: /start without code ignored", "id", m.From.ID, "username", m.From.Username)
		return
	}
	code := fields[1]
	name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
	bound, reason, err := b.svc.BindBotAdminReason(ctx, code, service.BotAdmin{ID: m.From.ID, Name: name, Username: m.From.Username})
	if errors.Is(err, service.ErrBindCodeBurned) {
		b.log.Warn("telegram bot: " + err.Error())
		return
	}
	if err != nil {
		b.log.Error("telegram bind", "err", err)
		return
	}
	if !bound {
		b.log.Warn("telegram bind rejected", "id", m.From.ID, "username", m.From.Username, "reason", reason)
		return
	}
	b.log.Info("telegram admin bound", "id", m.From.ID, "username", m.From.Username)
	welcome := b.tr(ctx,
		"✅ Готово, <b>"+esc(name)+"</b>: вы администратор панели.\nУведомления о нодах и ночные бэкапы будут приходить сюда.",
		"✅ Done, <b>"+esc(name)+"</b>: you are now a panel administrator.\nNode alerts and nightly backups will be delivered here.")
	_, _ = api.send(ctx, m.Chat.ID, welcome, nil)
	b.sendQuickKeys(ctx, api, m.Chat.ID, false)
	b.sendMenu(ctx, api, m.Chat.ID)
}

func (b *Bot) isEN(ctx context.Context) bool { return b.svc.BotLang(ctx) == "en" }

func (b *Bot) tr(ctx context.Context, ru, en string) string {
	if b.isEN(ctx) {
		return en
	}
	return ru
}

func (b *Bot) isQuiet(ctx context.Context) bool {
	return inQuietHours(b.cfg.Now(), b.svc.BotQuietHours(ctx), b.loc(ctx))
}

func (b *Bot) sendNotify(ctx context.Context, api *client, chat int64, text string, kb Keyboard, critical bool) (*Message, error) {
	silent := b.isQuiet(ctx) && (!critical || !b.svc.BotQuietCritical(ctx))
	return api.sendOpt(ctx, chat, text, kb, silent)
}

// SendTestNotification sends a test message to every bound Telegram admin (used by POST /api/bot/test).
func (b *Bot) SendTestNotification(ctx context.Context) error {
	api := b.client()
	if api == nil {
		return fmt.Errorf("the bot is not running")
	}
	admins, err := b.svc.BotAdmins(ctx)
	if err != nil {
		return err
	}
	if len(admins) == 0 {
		return fmt.Errorf("no admins are bound to the bot")
	}
	nowStr := b.fmtTime(ctx, b.cfg.Now().Unix(), "02.01.2006 15:04:05")
	qh := b.svc.BotQuietHours(ctx)
	qhLine := b.tr(ctx, "выключены", "off")
	if qh != "" {
		qhLine = qh
	}
	text := b.tr(ctx,
		fmt.Sprintf("🔔 <b>Тестовое уведомление</b>\nБот на связи (%s).\nТихие часы: %s.", nowStr, esc(qhLine)),
		fmt.Sprintf("🔔 <b>Test notification</b>\nBot is online (%s).\nQuiet hours: %s.", nowStr, esc(qhLine)),
	)
	var lastErr error
	for _, a := range admins {
		if _, err := api.send(ctx, a.ID, text, Keyboard{row(btn(b.tr(ctx, "☰ Меню", "☰ Menu"), "menu"))}); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

func esc(s string) string { return html.EscapeString(s) }

func actorOf(id int64) service.Actor { return service.Actor{Kind: "bot", ID: fmt.Sprint(id)} }
