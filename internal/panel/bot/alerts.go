package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// ---- node alerts ----
//
// A node that is away longer than bot.alert_delay gets ONE message per admin. While it stays
// down the message is edited (since when, for how long, last check); when it is back the same
// message turns into "back up, was down N min" with network vs full outage classification and
// a short reply makes the phone ring.

const (
	editEvery    = time.Minute     // Telegram rate limits: one edit per alert per minute is plenty
	helloWaitMax = 5 * time.Second // brief wait between TCP connect and Hello outage classification
)

type nodeAlert struct {
	DownSince   int64           `json:"downSince"` // first check that saw the node away
	LastSeen    int64           `json:"lastSeen"`  // last contact before it went away
	Messages    map[int64]int64 `json:"messages"`  // admin chat -> message id; empty = not sent yet
	lastEdit    time.Time
	waitHelloAt time.Time
}

type alertState struct {
	nodes  map[int64]*nodeAlert // node id -> alert
	loaded bool
}

func (b *Bot) loadAlerts(ctx context.Context) {
	b.alerts.nodes = map[int64]*nodeAlert{}
	raw, _ := b.svc.Setting(ctx, service.SettingBotAlertState, "")
	if raw != "" {
		var m map[string]*nodeAlert
		if json.Unmarshal([]byte(raw), &m) == nil {
			for k, v := range m {
				if id, err := strconv.ParseInt(k, 10, 64); err == nil && v != nil {
					if v.Messages == nil {
						v.Messages = map[int64]int64{}
					}
					b.alerts.nodes[id] = v
				}
			}
		}
	}
	b.alerts.loaded = true
}

func (b *Bot) saveAlerts(ctx context.Context) {
	m := map[string]*nodeAlert{}
	for id, a := range b.alerts.nodes {
		m[strconv.FormatInt(id, 10)] = a
	}
	raw, _ := json.Marshal(m)
	_ = b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, service.SettingBotAlertState, string(raw))
}

func (b *Bot) alertDelay(ctx context.Context) time.Duration {
	v, _ := b.svc.Setting(ctx, service.SettingBotAlertDelay, "60")
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		n = 60
	}
	return time.Duration(n) * time.Second
}

func (b *Bot) checkNodes(ctx context.Context) {
	api := b.client()
	if api == nil || !b.alerts.loaded {
		return
	}
	if on, _ := b.svc.Setting(ctx, service.SettingBotAlerts, "true"); on == "false" {
		return
	}
	statuses, err := b.svc.NodeStatuses(ctx, b.cfg.Connected)
	if err != nil {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	now := b.cfg.Now()
	delay := b.alertDelay(ctx)
	changed := false
	seen := map[int64]bool{}
	for _, ns := range statuses {
		n := ns.Node
		seen[n.ID] = true
		st := ns.State()
		watched := n.Enabled && st != service.NodePending
		a := b.alerts.nodes[n.ID]
		down := watched && !ns.Connected
		switch {
		case down && a == nil:
			last := int64(0)
			if n.LastSeenAt != nil {
				last = *n.LastSeenAt
			}
			b.alerts.nodes[n.ID] = &nodeAlert{DownSince: now.Unix(), LastSeen: last, Messages: map[int64]int64{}}
			changed = true
		case down && len(a.Messages) == 0:
			if now.Sub(time.Unix(a.DownSince, 0)) >= delay {
				text := b.downText(ctx, n.Name, n.Code, n.Country, a, now)
				kb := b.nodeAlertKB(ctx, n)
				for _, ad := range admins {
					if m, err := b.sendNotify(ctx, api, ad.ID, text, kb, true); err == nil {
						a.Messages[ad.ID] = m.MessageID
					}
				}
				a.lastEdit = now
				changed = true
			}
		case down:
			a.waitHelloAt = time.Time{}
			if now.Sub(a.lastEdit) >= editEvery {
				text := b.downText(ctx, n.Name, n.Code, n.Country, a, now)
				kb := b.nodeAlertKB(ctx, n)
				for chat, msg := range a.Messages {
					_ = api.edit(ctx, chat, msg, text, kb)
				}
				a.lastEdit = now
			}
		case a != nil:
			// Back (or no longer watched): close the alert.
			upKB := Keyboard{row(btn(b.tr(ctx, "🛰 Ноды", "🛰 Nodes"), "nodes"))}
			if watched && len(a.Messages) > 0 {
				outage, oerr := b.svc.LatestNodeOutage(ctx, n.ID)
				if oerr == nil && outage.EndedAt == nil {
					if a.waitHelloAt.IsZero() {
						a.waitHelloAt = now
					}
					if now.Sub(a.waitHelloAt) < helloWaitMax {
						continue
					}
				}
				kind := store.OutageFull
				if oerr == nil && outage.EndedAt != nil && *outage.EndedAt >= a.DownSince-30 && outage.Kind == store.OutageNetwork {
					kind = store.OutageNetwork
				}
				text := b.upText(ctx, n.Name, n.Code, n.Country, a, now, kind)
				reply := b.upReplyText(ctx, n.Name, n.Country, kind)
				silent := b.isQuiet(ctx) && !b.svc.BotQuietCritical(ctx)
				for chat, msg := range a.Messages {
					_ = api.edit(ctx, chat, msg, text, upKB)
					_ = api.replyOpt(ctx, chat, msg, reply, silent)
				}
			} else if len(a.Messages) > 0 {
				text := b.upText(ctx, n.Name, n.Code, n.Country, a, now, store.OutageUnknown)
				for chat, msg := range a.Messages {
					_ = api.edit(ctx, chat, msg, text, upKB)
				}
			}
			delete(b.alerts.nodes, n.ID)
			changed = true
		}
	}
	for id := range b.alerts.nodes {
		if !seen[id] { // the node was deleted
			delete(b.alerts.nodes, id)
			changed = true
		}
	}
	if changed {
		b.saveAlerts(ctx)
	}
}

func (b *Bot) nodeAlertKB(ctx context.Context, n *store.Node) Keyboard {
	id := strconv.FormatInt(n.ID, 10)
	first := []Button{btn(b.tr(ctx, "🛰 Ноды", "🛰 Nodes"), "nodes")}
	if n.Enabled {
		first = append(first, btn(b.tr(ctx, "⏸ Отключить ноду", "⏸ Disable node"), "nd:"+id+":0"))
	}
	kb := Keyboard{first}
	if base, err := b.svc.WebURL(ctx); err == nil && base != "" {
		kb = append(kb, row(Button{Text: b.tr(ctx, "📱 Открыть ноду", "📱 Open node"), WebApp: &WebApp{URL: base + "#/nodes/" + id}}))
	}
	return kb
}

func (b *Bot) downText(ctx context.Context, name, code, country string, a *nodeAlert, now time.Time) string {
	since := time.Unix(a.DownSince, 0)
	var sb strings.Builder
	if b.isEN(ctx) {
		fmt.Fprintf(&sb, "🔴 <b>Node %s %s (%s) is unreachable</b>\n\n", xrayconf.CountryFlag(country), esc(name), code)
		fmt.Fprintf(&sb, "since %s (%s)\n", b.fmtTime(ctx, since.Unix(), "02.01 15:04"), b.duration(ctx, now.Sub(since)))
		if a.LastSeen > 0 {
			fmt.Fprintf(&sb, "last seen: %s\n", b.fmtTime(ctx, a.LastSeen, "02.01 15:04:05"))
		}
		fmt.Fprintf(&sb, "last check: %s\n\n", b.fmtTime(ctx, now.Unix(), "15:04:05"))
		sb.WriteString("<i>Outage type (network or full) will be determined after reconnect. On the node: journalctl -u vynel-node -e</i>")
		return sb.String()
	}
	fmt.Fprintf(&sb, "🔴 <b>Нода %s %s (%s) недоступна</b>\n\n", xrayconf.CountryFlag(country), esc(name), code)
	fmt.Fprintf(&sb, "с %s (уже %s)\n", b.fmtTime(ctx, since.Unix(), "02.01 15:04"), b.duration(ctx, now.Sub(since)))
	if a.LastSeen > 0 {
		fmt.Fprintf(&sb, "последняя связь: %s\n", b.fmtTime(ctx, a.LastSeen, "02.01 15:04:05"))
	}
	fmt.Fprintf(&sb, "последняя проверка: %s\n\n", b.fmtTime(ctx, now.Unix(), "15:04:05"))
	sb.WriteString("<i>Тип сбоя (сеть или полное падение) определится после восстановления связи. На ноде: journalctl -u vynel-node -e</i>")
	return sb.String()
}

func (b *Bot) upText(ctx context.Context, name, code, country string, a *nodeAlert, now time.Time, kind string) string {
	since := time.Unix(a.DownSince, 0)
	if b.isEN(ctx) {
		var cause string
		switch kind {
		case store.OutageNetwork:
			cause = "Outage type: <b>network outage</b> (agent stayed running)\n"
		case store.OutageFull:
			cause = "Outage type: <b>full outage</b> (agent or server restart)\n"
		}
		return fmt.Sprintf("🟢 <b>Node %s %s (%s) is back online</b>\n\n%sdowntime %s – %s (%s)",
			xrayconf.CountryFlag(country), esc(name), code, cause,
			b.fmtTime(ctx, since.Unix(), "02.01 15:04"),
			b.fmtTime(ctx, now.Unix(), "15:04"), b.duration(ctx, now.Sub(since)))
	}
	var cause string
	switch kind {
	case store.OutageNetwork:
		cause = "Тип сбоя: <b>падение по сети</b> (агент оставался в работе)\n"
	case store.OutageFull:
		cause = "Тип сбоя: <b>полное падение</b> (перезапуск агента или сервера)\n"
	}
	return fmt.Sprintf("🟢 <b>Нода %s %s (%s) снова в строю</b>\n\n%sбыла недоступна %s – %s (%s)",
		xrayconf.CountryFlag(country), esc(name), code, cause,
		b.fmtTime(ctx, since.Unix(), "02.01 15:04"),
		b.fmtTime(ctx, now.Unix(), "15:04"), b.duration(ctx, now.Sub(since)))
}

func (b *Bot) upReplyText(ctx context.Context, name, country, kind string) string {
	if b.isEN(ctx) {
		base := "🟢 " + xrayconf.CountryFlag(country) + " " + esc(name) + " is back online"
		switch kind {
		case store.OutageNetwork:
			return base + " · network outage (agent kept running)"
		case store.OutageFull:
			return base + " · full outage (agent/server restart)"
		default:
			return base
		}
	}
	base := "🟢 " + xrayconf.CountryFlag(country) + " " + esc(name) + " снова работает"
	switch kind {
	case store.OutageNetwork:
		return base + " · падение по сети (агент не останавливался)"
	case store.OutageFull:
		return base + " · полное падение (перезапуск агента/сервера)"
	default:
		return base
	}
}

// ---- backups ----

const (
	keepLocal       = 7
	backupRetryWait = time.Minute
	backupLastKey   = "bot.backup_last"
)

type backupState struct {
	loaded  bool
	lastDay string
	retryAt time.Time
	pending nightlyBackup
}

type nightlyBackup struct {
	Day     string         `json:"day"`
	Name    string         `json:"name"`
	Caption string         `json:"caption"`
	Sent    map[int64]bool `json:"sent"`
}

// maybeBackup sends the nightly backup once a day at bot.backup_time.
func (b *Bot) maybeBackup(ctx context.Context) {
	at, _ := b.svc.Setting(ctx, service.SettingBotBackupTime, service.DefaultBackupTime)
	at = strings.TrimSpace(at)
	if at == "" || at == "off" {
		return
	}
	hm, err := time.Parse("15:04", at)
	if err != nil {
		return
	}
	now := b.cfg.Now().In(b.loc(ctx))
	due := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if now.Before(due) {
		due = due.AddDate(0, 0, -1)
	}
	// Within two hours after the time: a restart around the scheduled minute does not skip a day.
	if now.Sub(due) > 2*time.Hour || now.Before(b.backup.retryAt) {
		return
	}
	day := due.Format("2006-01-02")
	if err := b.sendNightlyBackup(ctx, day); err != nil {
		b.backup.retryAt = b.cfg.Now().Add(backupRetryWait)
		b.log.Error("nightly backup", "err", err)
	}
}

func (b *Bot) sendNightlyBackup(ctx context.Context, day string) error {
	state := &b.backup
	if !state.loaded {
		raw, err := b.svc.Setting(ctx, backupLastKey, "")
		if err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &state.pending) != nil {
			state.lastDay = raw
		}
		state.loaded = true
	}
	if state.lastDay == day {
		return nil
	}
	api := b.client()
	if api == nil {
		return fmt.Errorf("the bot is not running")
	}
	admins, err := b.svc.BotAdmins(ctx)
	if err != nil {
		return err
	}
	pending := &state.pending
	if pending.Day != day {
		*pending = nightlyBackup{Day: day}
	}
	if pending.Sent == nil {
		pending.Sent = make(map[int64]bool)
	}
	var data []byte
	if pending.Name != "" && filepath.Base(pending.Name) == pending.Name && strings.HasPrefix(pending.Name, "vynel-backup-") &&
		(strings.HasSuffix(pending.Name, backup.EncryptedExt) || b.svc.BackupPassword(ctx) == "") {
		data, err = os.ReadFile(filepath.Join(b.cfg.DataDir, "backups", pending.Name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(data) == 0 {
		var meta *backup.Meta
		pending.Name, data, meta, err = b.createBackup(ctx, true)
		if err != nil {
			return err
		}
		pending.Caption = b.backupCaption(ctx, b.tr(ctx, "🌙 Ночной бэкап", "🌙 Nightly backup"), pending.Name, data, meta)
	}
	saveProgress := func() error {
		raw, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		return b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, backupLastKey, string(raw))
	}
	if err := saveProgress(); err != nil {
		return err
	}
	silent := b.isQuiet(ctx)
	var deliveryErr error
	for _, admin := range admins {
		if pending.Sent[admin.ID] {
			continue
		}
		if !bytes.HasPrefix(data, []byte("age-encryption.org/v1\n")) && b.svc.BackupPassword(ctx) != "" {
			pending.Name = ""
			return errors.New("backup encryption changed during delivery")
		}
		if err := api.sendDocumentOpt(ctx, admin.ID, pending.Name, data, pending.Caption, silent); err != nil {
			deliveryErr = err
			continue
		}
		pending.Sent[admin.ID] = true
		if err := saveProgress(); err != nil {
			return err
		}
	}
	if deliveryErr != nil {
		return deliveryErr
	}
	if err := b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, backupLastKey, day); err != nil {
		return err
	}
	state.lastDay = day
	state.pending = nightlyBackup{}
	return nil
}

// SendBackup sends a backup to every admin now (the web panel's button).
func (b *Bot) SendBackup(ctx context.Context) error {
	admins, err := b.svc.BotAdmins(ctx)
	if err != nil {
		return err
	}
	if len(admins) == 0 {
		return fmt.Errorf("no admins are bound to the bot")
	}
	return b.sendBackup(ctx, b.client(), admins, b.tr(ctx, "💾 Бэкап из веб-панели", "💾 Backup from web panel"))
}

// backupNow is the «Бэкап сейчас» button.
func (b *Bot) backupNow(ctx context.Context, api *client, chat int64) {
	if err := b.sendBackup(ctx, api, []service.BotAdmin{{ID: chat}}, b.tr(ctx, "💾 Бэкап", "💾 Backup")); err != nil {
		_, _ = api.send(ctx, chat, b.tr(ctx, "Бэкап не получился: ", "Backup failed: ")+esc(err.Error()), nil)
	}
}

// Backup writes a backup and keeps the last ones in <data>/backups. It is also used by the web
// panel («Скачать бэкап»).
func (b *Bot) Backup(ctx context.Context) (string, []byte, *backup.Meta, error) {
	return b.createBackup(ctx, false)
}

func (b *Bot) createBackup(ctx context.Context, nightly bool) (string, []byte, *backup.Meta, error) {
	b.backupMu.Lock()
	defer b.backupMu.Unlock()
	var buf bytes.Buffer
	meta, err := backup.Create(ctx, b.svc.Store(), b.cfg.DataDir, b.cfg.Version, &buf)
	if err != nil {
		return "", nil, nil, err
	}
	name := filepath.Base(backup.FileName(meta, b.loc(ctx)))
	if nightly {
		name = strings.TrimSuffix(name, ".tar.gz") + "-nightly.tar.gz"
	}
	data := buf.Bytes()
	if pw := b.svc.BackupPassword(ctx); pw != "" {
		// Encryption is on: Telegram, the download and the local copy all get the age file.
		if data, err = backup.Encrypt(data, pw); err != nil {
			return "", nil, nil, err
		}
		name += backup.EncryptedExt
	}
	dir := filepath.Join(b.cfg.DataDir, "backups")
	if err := writeLocalBackup(dir, name, data); err == nil {
		pruneBackups(dir, keepLocal)
	} else if nightly {
		return "", nil, nil, fmt.Errorf("write local backup: %w", err)
	}
	return name, data, meta, nil
}

func writeLocalBackup(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".backup-*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(data)
	if err = errors.Join(writeErr, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

func pruneBackups(dir string, keep int) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var archives []os.FileInfo
	for _, e := range es {
		name := strings.TrimSuffix(e.Name(), backup.EncryptedExt)
		if !e.Type().IsRegular() || !strings.HasPrefix(name, "vynel-backup-") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		if info, err := e.Info(); err == nil {
			archives = append(archives, info)
		}
	}
	sort.SliceStable(archives, func(i, j int) bool {
		return archives[i].ModTime().After(archives[j].ModTime())
	})
	for i := keep; i < len(archives); i++ {
		_ = os.Remove(filepath.Join(dir, archives[i].Name()))
	}
}

func (b *Bot) sendBackup(ctx context.Context, api *client, to []service.BotAdmin, title string) error {
	if api == nil {
		return fmt.Errorf("the bot is not running")
	}
	name, data, meta, err := b.Backup(ctx)
	if err != nil {
		return err
	}
	caption := b.backupCaption(ctx, title, name, data, meta)
	var lastErr error
	for _, a := range to {
		if err := api.sendDocument(ctx, a.ID, name, data, caption); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

func (b *Bot) backupCaption(ctx context.Context, title, name string, data []byte, meta *backup.Meta) string {
	if b.isEN(ctx) {
		return fmt.Sprintf("%s · %s\n%d users, %d nodes, %s\n\nRestore: <code>vynel restore %s</code> or installer with <code>--restore</code>",
			title, b.fmtTime(ctx, meta.CreatedAt, "02.01.2006 15:04"), meta.Users, meta.Nodes, b.gb(ctx, int64(len(data))), esc(name))
	}
	return fmt.Sprintf("%s · %s\n%d пользователей, %d нод, %s\n\nВосстановить: <code>vynel restore %s</code> или установщик с <code>--restore</code>",
		title, b.fmtTime(ctx, meta.CreatedAt, "02.01.2006 15:04"), meta.Users, meta.Nodes, b.gb(ctx, int64(len(data))), esc(name))
}
