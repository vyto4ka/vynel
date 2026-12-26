package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// Telegram bot settings (docs/ARCHITECTURE.md §10). The bot is admin-only: it answers bound
// admins and nobody else.
const (
	SettingBotToken             = "bot.token"              // BotFather token (secret)
	SettingBotAdmins            = "bot.admins"             // JSON []BotAdmin
	settingBotBindCode          = "bot.bind_code"          // "<code>|<unix expiry>" (secret)
	SettingBotBackupTime        = "bot.backup_time"        // HH:MM, empty = no nightly backups
	SettingBotTimezone          = "bot.timezone"           // IANA name for times in messages and the backup schedule
	SettingBotAlerts            = "bot.alerts"             // "false" = no node down/up messages
	SettingBotAlertDelay        = "bot.alert_delay"        // seconds a node must be away before an alert (default 60)
	SettingBotAlertState        = "bot.alert_state"        // JSON: messages being edited (survives restarts)
	SettingBotSummaryTime       = "bot.summary_time"       // HH:MM of the daily summary, "off" = none
	SettingBotSummaryLast       = "bot.summary_last"       // date of the last summary
	SettingBotQuickKeys         = "bot.quick_keys"         // JSON {admin id: version} of the quick buttons each admin has
	SettingBotMiniAppFullscreen = "bot.miniapp_fullscreen" // "true" = request Telegram Mini App fullscreen mode
	SettingBotPaused            = "bot.paused"             // "true" = bot long-polling paused (e.g. migration standby/handoff)
	// SettingBackupPassword encrypts backups (Telegram, download, local copies) when set (secret).
	SettingBackupPassword = "backup.password"
)

// Defaults of the bot settings.
const (
	DefaultBackupTime  = "23:00"
	DefaultSummaryTime = "10:00"
	DefaultTimezone    = "Europe/Moscow"
	BindCodeTTL        = 15 * time.Minute
	LoginLinkTTL       = time.Minute
)

func init() {
	secretSettings[SettingBotToken] = true
	secretSettings[settingBotBindCode] = true
	secretSettings[SettingBackupPassword] = true
}

// BackupPassword is the password backups are encrypted with ("" = they are not).
func (s *Service) BackupPassword(ctx context.Context) string {
	v, _ := s.Setting(ctx, SettingBackupPassword, "")
	return v
}

// SetBackupPassword turns backup encryption on (a password) or off (""). The audit log never
// shows the password.
func (s *Service) SetBackupPassword(ctx context.Context, actor Actor, password string) error {
	if password != "" && len([]rune(password)) < 8 {
		return invalid("пароль бэкапа — не короче 8 символов")
	}
	return s.setSecret(ctx, actor, SettingBackupPassword, password)
}

// BotAdmin is a Telegram account allowed to use the bot.
type BotAdmin struct {
	ID       int64  `json:"id"` // Telegram user id (= private chat id)
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	BoundAt  int64  `json:"boundAt"`
}

// BotToken returns the bot token ("" = no bot).
func (s *Service) BotToken(ctx context.Context) string {
	t, _ := s.settingFresh(ctx, SettingBotToken, "")
	return strings.TrimSpace(t)
}

// BotPaused reports whether the Telegram bot is paused (standby or handed off to a new server).
func (s *Service) BotPaused(ctx context.Context) bool {
	if paused, err := store.WritesPaused(ctx, s.st.DB); err != nil || paused {
		return true
	}
	v, _ := s.settingFresh(ctx, SettingBotPaused, "")
	return strings.TrimSpace(v) == "true"
}

// SetBotPaused pauses or resumes the Telegram bot without deleting its token or bound admins.
func (s *Service) SetBotPaused(ctx context.Context, actor Actor, paused bool) error {
	val, action := "", "bot.resumed"
	if paused {
		val, action = "true", "bot.paused"
	}
	return s.mutate(ctx, change{actor: actor, action: action, entity: "setting", diff: map[string]any{"key": SettingBotPaused, "paused": paused}}, func(tx store.DBTX) error {
		return store.SetSetting(ctx, tx, SettingBotPaused, val)
	})
}

// SetBotToken stores the token after a format check (the bot checks it with Telegram).
func (s *Service) SetBotToken(ctx context.Context, actor Actor, token string) error {
	token = strings.TrimSpace(token)
	if token != "" {
		id, secret, ok := strings.Cut(token, ":")
		if _, err := strconv.ParseInt(id, 10, 64); err != nil || !ok || len(secret) < 20 {
			return invalid("this does not look like a bot token from @BotFather (123456789:AA…)")
		}
	}
	return s.setSecret(ctx, actor, SettingBotToken, token)
}

// BotAdmins lists the bound admins.
func (s *Service) BotAdmins(ctx context.Context) ([]BotAdmin, error) {
	raw, err := s.settingFresh(ctx, SettingBotAdmins, "")
	if err != nil || raw == "" {
		return []BotAdmin{}, err
	}
	var out []BotAdmin
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []BotAdmin{}, nil
	}
	return out, nil
}

// IsBotAdmin reports whether a Telegram user is a bound admin.
func (s *Service) IsBotAdmin(ctx context.Context, id int64) bool {
	as, _ := s.BotAdmins(ctx)
	for _, a := range as {
		if a.ID == id {
			return true
		}
	}
	return false
}

func (s *Service) saveBotAdmins(ctx context.Context, actor Actor, as []BotAdmin) error {
	b, _ := json.Marshal(as)
	return s.SetSetting(ctx, actor, SettingBotAdmins, string(b))
}

// RemoveBotAdmin unbinds an admin.
func (s *Service) RemoveBotAdmin(ctx context.Context, actor Actor, id int64) error {
	as, err := s.BotAdmins(ctx)
	if err != nil {
		return err
	}
	out := as[:0]
	found := false
	for _, a := range as {
		if a.ID == id {
			found = true
			continue
		}
		out = append(out, a)
	}
	if !found {
		return ErrNotFound
	}
	return s.saveBotAdmins(ctx, actor, out)
}

// NewBindCode creates a one-time code that binds the Telegram account sending "/start CODE".
func (s *Service) NewBindCode(ctx context.Context, actor Actor) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(100_000_000))
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%08d", n.Int64())
	exp := s.now().Add(BindCodeTTL).Unix()
	return code, s.setSecret(ctx, actor, settingBotBindCode, code+"|"+strconv.FormatInt(exp, 10))
}

// Bind code anti-guessing limits: per-Telegram-ID lockout + 1/s throttle so one stranger cannot
// burn the admin's fresh code, plus a global distinct-ID cap against distributed guessing.
const (
	MaxBindFailuresPerID = 3
	MaxBindDistinctIDs   = 100
	BindThrottle         = time.Second
	maxTrackedBindIDs    = 4096
)

type bindClient struct {
	n     int
	first time.Time
	last  time.Time
	until time.Time
}

// ErrBindCodeBurned comes when many distinct accounts guess at once: the code is burnt.
var ErrBindCodeBurned = errors.New("too many wrong bind codes: the code was burnt, create a new one")

func (s *Service) pruneBindClientsLocked(now time.Time) {
	if len(s.bindByID) < maxTrackedBindIDs {
		return
	}
	var oldestID int64
	var oldestAt time.Time
	hasOldest := false
	for id, c := range s.bindByID {
		if !now.Before(c.until) && now.Sub(c.last) > BindCodeTTL {
			delete(s.bindByID, id)
			continue
		}
		if !hasOldest || c.last.Before(oldestAt) {
			oldestID, oldestAt, hasOldest = id, c.last, true
		}
	}
	if len(s.bindByID) >= maxTrackedBindIDs && hasOldest {
		delete(s.bindByID, oldestID)
	}
}

// BindBotAdmin consumes a bind code and binds the account. It returns false for a wrong,
// throttled or expired code; one account's wrong tries lock only that account out.
func (s *Service) BindBotAdmin(ctx context.Context, code string, a BotAdmin) (bool, error) {
	bound, _, err := s.BindBotAdminReason(ctx, code, a)
	return bound, err
}

// BindBotAdminReason is BindBotAdmin plus a short machine-readable rejection reason (for server
// logs only; never reply to strangers with it).
func (s *Service) BindBotAdminReason(ctx context.Context, code string, a BotAdmin) (bool, string, error) {
	raw, err := s.settingFresh(ctx, settingBotBindCode, "")
	if err != nil {
		return false, "store_error", err
	}
	want, expStr, _ := strings.Cut(raw, "|")
	exp, _ := strconv.ParseInt(expStr, 10, 64)
	code = strings.TrimSpace(code)
	now := s.now()
	if want == "" {
		return false, "no_code", nil
	}
	if now.Unix() > exp {
		return false, "expired", nil
	}

	s.bindMu.Lock()
	if s.bindByID == nil {
		s.bindByID = map[int64]*bindClient{}
	}
	if s.bindFor != raw {
		// A brand-new bind code was generated by the admin: reset prior per-ID lockouts as well as
		// distinct-ID counters so an admin who mistyped or hit an expired code is unblocked at once.
		s.bindFor = raw
		s.bindDistinct = map[int64]bool{}
		s.bindByID = map[int64]*bindClient{}
	}
	st := s.bindByID[a.ID]
	if st != nil {
		if now.Before(st.until) {
			s.bindMu.Unlock()
			return false, "locked_out", nil
		}
		if !st.last.IsZero() && now.Sub(st.last) < BindThrottle {
			s.bindMu.Unlock()
			return false, "throttled", nil
		}
	} else {
		s.pruneBindClientsLocked(now)
		st = &bindClient{}
		s.bindByID[a.ID] = st
	}
	st.last = now
	s.bindMu.Unlock()

	if len(code) != len(want) || subtle.ConstantTimeCompare([]byte(code), []byte(want)) != 1 {
		s.bindMu.Lock()
		if st.n == 0 || now.Sub(st.first) > BindCodeTTL {
			st.n, st.first = 0, now
		}
		st.n++
		if st.n >= MaxBindFailuresPerID {
			st.until = now.Add(BindCodeTTL)
		}
		if s.bindDistinct == nil {
			s.bindDistinct = map[int64]bool{}
		}
		burn := false
		if len(s.bindDistinct) < MaxBindDistinctIDs || s.bindDistinct[a.ID] {
			s.bindDistinct[a.ID] = true
			burn = len(s.bindDistinct) >= MaxBindDistinctIDs
		}
		s.bindMu.Unlock()
		if burn {
			if err := s.setSecret(ctx, Actor{Kind: "bot"}, settingBotBindCode, ""); err != nil {
				return false, "burned", err
			}
			return false, "burned", ErrBindCodeBurned
		}
		return false, "mismatch", nil
	}

	s.bindMu.Lock()
	delete(s.bindByID, a.ID)
	s.bindMu.Unlock()

	actor := Actor{Kind: "bot", ID: strconv.FormatInt(a.ID, 10)}
	if err := s.setSecret(ctx, actor, settingBotBindCode, ""); err != nil {
		return false, "store_error", err
	}
	as, err := s.BotAdmins(ctx)
	if err != nil {
		return false, "store_error", err
	}
	a.BoundAt = now.Unix()
	out := []BotAdmin{a}
	for _, x := range as {
		if x.ID != a.ID {
			out = append(out, x)
		}
	}
	return true, "", s.saveBotAdmins(ctx, actor, out)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// CreateLoginToken issues a one-time web login token valid for LoginLinkTTL, opening path ("" =
// the fixed panel path). Only its hash is stored.
func (s *Service) CreateLoginToken(ctx context.Context, actor Actor, path string) (string, time.Time, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	exp := s.now().Add(LoginLinkTTL)
	issuer := actor.Kind + ":" + actor.ID
	err := s.mutate(ctx, change{actor: actor, action: "web.login_link", entity: "web"},
		func(q store.DBTX) error { return store.AddLoginToken(ctx, q, hashToken(tok), issuer, path, exp.Unix()) })
	return tok, exp, err
}

// UseLoginToken consumes a login token. It returns who issued it and the path it opens;
// ErrNotFound for an unknown, used or expired token, or one for another path.
func (s *Service) UseLoginToken(ctx context.Context, tok, path string) (string, error) {
	if len(tok) < 20 || len(tok) > 100 {
		return "", ErrNotFound
	}
	if s.LoginMode(ctx) == ModeMiniApp {
		return "", ErrNotFound
	}
	var issuer string
	err := s.mutate(ctx, change{actor: Actor{Kind: "web"}, action: "web.login_link_used", entity: "web"},
		func(q store.DBTX) error {
			var p string
			var err error
			issuer, p, err = store.UseLoginToken(ctx, q, hashToken(tok), s.now().Unix())
			if err == nil && p != path {
				return ErrNotFound // a link opens its own path only
			}
			return err
		})
	return issuer, err
}

// LoginLink is the panel URL with a fresh one-time token. The token is in the #fragment: browsers
// never send it to the server with the page request, so link previews cannot use it up and it
// does not end up in access logs. The page posts it to the API.
func (s *Service) LoginLink(ctx context.Context, actor Actor) (string, time.Time, error) {
	base, err := s.WebURL(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if base == "" {
		return "", time.Time{}, invalid("the panel has no domain (sub.domain / web.domain)")
	}
	if s.LoginMode(ctx) == ModeMiniApp {
		return "", time.Time{}, invalid("вход только через Telegram Mini App: ссылки выключены (вернуть: vynel admin web mode link)")
	}
	path := ""
	if s.SessionPaths(ctx) {
		r, err := randomString(16)
		if err != nil {
			return "", time.Time{}, err
		}
		path = "/" + r + "/"
		fixed, _ := s.WebPath(ctx)
		base = strings.TrimSuffix(base, fixed) + path
	}
	tok, exp, err := s.CreateLoginToken(ctx, actor, path)
	if err != nil {
		return "", time.Time{}, err
	}
	return base + "#/magic/" + tok, exp, nil
}

// BotLocation is the timezone for bot messages and the backup schedule.
func (s *Service) BotLocation(ctx context.Context) *time.Location {
	name, _ := s.Setting(ctx, SettingBotTimezone, DefaultTimezone)
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}
