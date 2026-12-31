package bot

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

// Quick buttons under the input field: the sign-in link and the main menu, reachable from
// anywhere. Telegram pins buttons there only as a reply keyboard, whose button sends its text;
// the bot deletes that message at once, so nothing stays in the chat. (A Mini App button there
// gets no user data from Telegram, so it cannot sign in.)

const (
	keyLogin   = "🔑 Вход"
	keyMenu    = "☰ Меню"
	keyLoginEN = "🔑 Sign in"
	keyMenuEN  = "☰ Menu"
	// quickKeysVersion changes when the buttons do: every admin gets them again.
	quickKeysVersion = "1"
)

const quickKeysTextRU = "⌨️ Внизу закреплены кнопки: <b>" + keyLogin + "</b> — ссылка входа в панель, <b>" + keyMenu +
	"</b> — главное меню. Нажатие не оставляет сообщений в чате.\n\nБез всяких сообщений: кнопка «Панель» слева от поля ввода → «Открыть в браузере»."

const quickKeysTextEN = "⌨️ Pinned buttons below: <b>" + keyLoginEN + "</b> — panel sign-in link, <b>" + keyMenuEN +
	"</b> — main menu. Tapping them leaves no messages in chat.\n\nWithout messages: tap the «Panel» button next to the input field."

// sendQuickKeys gives an admin the quick buttons and remembers it: again when force (/start),
// else only if the admin does not have this version yet. The check, the message and the note
// are one step, so the watcher and a new binding cannot both send them.
func (b *Bot) sendQuickKeys(ctx context.Context, api *client, chat int64, force bool) {
	b.quickMu.Lock()
	defer b.quickMu.Unlock()
	sent := b.quickKeysSent(ctx)
	id := strconv.FormatInt(chat, 10)
	if !force && sent[id] == quickKeysVersion {
		return
	}
	keys := [][]string{{keyLogin, keyMenu}}
	text := quickKeysTextRU
	placeholder := "Имя пользователя — найти"
	if b.isEN(ctx) {
		keys = [][]string{{keyLoginEN, keyMenuEN}}
		text = quickKeysTextEN
		placeholder = "Username — search"
	}
	if _, err := api.sendQuickKeys(ctx, chat, text, keys, placeholder); err != nil {
		return
	}
	sent[id] = quickKeysVersion
	raw, _ := json.Marshal(sent)
	_ = b.svc.SetSetting(ctx, service.Actor{Kind: "bot"}, service.SettingBotQuickKeys, string(raw))
}

func (b *Bot) quickKeysSent(ctx context.Context) map[string]string {
	raw, _ := b.svc.Setting(ctx, service.SettingBotQuickKeys, "")
	sent := map[string]string{}
	_ = json.Unmarshal([]byte(raw), &sent)
	return sent
}

// ensureQuickKeys gives the quick buttons to every admin who does not have this version yet
// (once: after binding or after an update that changed them).
func (b *Bot) ensureQuickKeys(ctx context.Context) {
	api := b.client()
	if api == nil {
		return
	}
	admins, _ := b.svc.BotAdmins(ctx)
	for _, a := range admins {
		b.sendQuickKeys(ctx, api, a.ID, false)
	}
}

// onQuickKey handles a quick button: the message it sent goes, the action is done.
func (b *Bot) onQuickKey(ctx context.Context, api *client, m *Message) bool {
	isLogin := m.Text == keyLogin || m.Text == keyLoginEN
	isMenu := m.Text == keyMenu || m.Text == keyMenuEN
	if !isLogin && !isMenu {
		return false
	}
	_ = api.deleteMessage(ctx, m.Chat.ID, m.MessageID)
	b.mu.Lock()
	delete(b.pending, m.Chat.ID)
	b.mu.Unlock()
	if isLogin {
		b.sendLoginLink(ctx, api, m.From.ID, m.Chat.ID)
	} else {
		b.sendMenu(ctx, api, m.Chat.ID)
	}
	return true
}
