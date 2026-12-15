package bot

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

type backupTransport func(*http.Request) (*http.Response, error)

func (f backupTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNightlyBackupRetriesArchiveAndPendingRecipients(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(ctx, ":memory:")
	check(err)
	defer st.Close()
	svc := service.New(st)
	check(svc.EnsureDefaults(ctx))
	check(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotBackupTime, "23:57"))
	check(svc.SetSetting(ctx, service.ActorCLI, service.SettingBotAdmins, `[{"id":11},{"id":22}]`))

	type delivery struct {
		chat, name string
		data       []byte
	}
	var sent []delivery
	failedUploads := 0
	api := newClient("http://telegram.invalid", "test")
	api.http.Transport = backupTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/bottest/sendDocument" {
			return nil, errors.New("unexpected Telegram request")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			return nil, err
		}
		defer func() { check(r.MultipartForm.RemoveAll()) }()
		f, header, err := r.FormFile("document")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		chat := r.FormValue("chat_id")
		sent = append(sent, delivery{chat, header.Filename, data})
		answer := `{"ok":true}`
		if chat == "22" && failedUploads < 2 {
			failedUploads++
			answer = `{"ok":false,"error_code":503,"description":"try again"}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(answer))}, nil
	})
	now := time.Date(2026, 1, 1, 23, 57, 0, 0, svc.BotLocation(ctx))
	dir := filepath.Join(t.TempDir(), "data")
	check(os.WriteFile(dir, []byte("blocked"), 0o600))
	newBot := func() *Bot {
		b := New(Config{Service: svc, DataDir: dir, Now: func() time.Time { return now }})
		b.api = api
		return b
	}
	b := newBot()
	b.maybeBackup(ctx)
	check(os.Remove(dir))
	check(os.Mkdir(dir, 0o700))
	backups := filepath.Join(dir, "backups")
	check(os.WriteFile(backups, []byte("blocked"), 0o600))
	now = now.Add(time.Minute)
	b.maybeBackup(ctx)
	if len(sent) != 0 || b.backup.lastDay != "" {
		t.Fatalf("failed local backup changed delivery state: %+v", b.backup)
	}
	check(os.Remove(backups))
	now = now.Add(time.Second)
	b.maybeBackup(ctx)
	if len(sent) != 0 {
		t.Fatal("retried within the backoff interval")
	}
	now = now.Add(59 * time.Second)
	b.maybeBackup(ctx)
	if len(sent) != 2 || b.backup.lastDay != "" {
		t.Fatalf("partial delivery: sent=%d completed=%q", len(sent), b.backup.lastDay)
	}
	onDisk, err := os.ReadFile(filepath.Join(backups, sent[0].name))
	check(err)
	if !bytes.Equal(onDisk, sent[0].data) {
		t.Fatal("the locally retained backup differs from the delivered archive")
	}

	now = now.Add(time.Minute) // Jan 2 at midnight, still within Jan 1's scheduled window.
	b = newBot()               // The retry must reload the archive and receipts after restart.
	b.maybeBackup(ctx)
	if len(sent) != 3 || sent[2].name != sent[1].name || !bytes.Equal(sent[2].data, sent[1].data) {
		t.Fatal("restart did not retry the same archive for the remaining recipient")
	}
	const password = "test password"
	check(svc.SetBackupPassword(ctx, service.ActorCLI, password))
	now = now.Add(time.Minute)
	b.maybeBackup(ctx)
	now = now.Add(time.Minute)
	b.maybeBackup(ctx)

	var chats []string
	for _, delivery := range sent {
		chats = append(chats, delivery.chat)
	}
	if !slices.Equal(chats, []string{"11", "22", "22", "22"}) {
		t.Fatalf("unexpected delivery attempts: %v", chats)
	}
	final := sent[len(sent)-1]
	if !strings.HasSuffix(final.name, ".age") {
		t.Fatal("a retry after enabling encryption sent a plaintext archive")
	}
	identity, err := age.NewScryptIdentity(password)
	check(err)
	decrypted, err := age.Decrypt(bytes.NewReader(final.data), identity)
	check(err)
	head := make([]byte, 2)
	_, err = io.ReadFull(decrypted, head)
	check(err)
	if !bytes.Equal(head, []byte{0x1f, 0x8b}) {
		t.Fatalf("decrypted retry is not a gzip archive: %x", head)
	}
	last, err := svc.Setting(ctx, backupLastKey, "")
	check(err)
	if last != "2026-01-01" {
		t.Fatalf("schedule completed on %q", last)
	}
}
