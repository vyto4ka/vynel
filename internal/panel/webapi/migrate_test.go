package webapi

import (
	"errors"
	"strings"
	"time"

	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vyto4ka/vynel/internal/migratetoken"
	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/panel/bot"
	"github.com/vyto4ka/vynel/internal/panel/ca"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestMigratePullAndCommitEndToEnd(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(srcDir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWebDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAdminPassword(ctx, service.ActorCLI, "admin", "password123"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetBotToken(ctx, service.ActorCLI, "123456789:AABBCCDDEEFFGGHHIIJJKKLL"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetupAllInOne(ctx, service.ActorCLI, service.SetupInput{
		NodeName: "NL", Country: "NL", Domain: "vpn.example.com", SubDomain: "sub.example.com",
		VPNIP: "198.51.100.10", SubIP: "198.51.100.11",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{
		Name: "DE", Country: "DE", Domain: "de.example.com",
	}); err != nil {
		t.Fatal(err)
	}
	oldCA, err := ca.LoadOrCreate(filepath.Join(srcDir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	// Seed a real ACME cert on source panel.
	certDir := filepath.Join(srcDir, "node", "web", "tls", "vpn.example.com")
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "fullchain.pem"), []byte("CERT-DATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "privkey.pem"), []byte("KEY-DATA"), 0o600); err != nil {
		t.Fatal(err)
	}

	var switchedAddr string
	srv := New(Config{
		Service: svc,
		DataDir: srcDir,
		Version: "v1.0.0-test",
		SwitchNodes: func(_ context.Context, addr string) (int, []string) {
			switchedAddr = addr
			return 2, []string{"DE2"}
		},
	})
	ts := httptest.NewTLSServer(srv)
	defer ts.Close()

	webPath, err := svc.WebPath(ctx)
	if err != nil || webPath == "" {
		t.Fatalf("web path: %q %v", webPath, err)
	}
	// Sign in as admin to issue a migration token via HTTP API.
	loginBody, _ := json.Marshal(map[string]string{"login": "admin", "password": "password123"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+webPath+"api/login", bytes.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeader, "1")
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: err=%v resp=%v", err, resp)
	}
	cookies := resp.Cookies()
	resp.Body.Close()

	createBody, _ := json.Marshal(map[string]any{
		"keepRemoteNodes": true,
		"includeCerts":    true,
		"url":             ts.URL + webPath,
	})
	req, _ = http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+webPath+"api/migrate/token", bytes.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeader, "1")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("create token failed: err=%v resp=%v", err, resp)
	}
	var created struct {
		Token  string                  `json:"token"`
		Status service.MigrationStatus `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !created.Status.Active || created.Token == "" {
		t.Fatalf("unexpected token response: %+v", created)
	}

	tok, err := migratetoken.Parse(created.Token)
	if err != nil {
		t.Fatalf("parse issued token: %v", err)
	}
	// Pin the httptest TLS certificate fingerprint and simulate DNS moved elsewhere while IP points
	// to the real source server (tests both TLS leaf pinning and IP fallback dialer).
	leafSum := sha256.Sum256(ts.Certificate().Raw)
	tok.CertSHA256 = hex.EncodeToString(leafSum[:])
	parsedTS, _ := url.Parse(ts.URL)
	tsHost, tsPort, _ := net.SplitHostPort(parsedTS.Host)
	tok.URL = "https://moved-dns.invalid:" + tsPort + webPath
	tok.IP = tsHost

	var calls atomic.Int32
	bodies := make(chan string, 3)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		bodies <- string(raw)
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	hook := &store.Webhook{Name: "pending", URL: receiver.URL, AllowPrivate: true, Enabled: true, Events: []string{"user.created"}}
	if err := store.CreateWebhook(ctx, st.DB, hook); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "before"}); err != nil {
		t.Fatal(err)
	}
	queued, err := store.DueDeliveries(ctx, st.DB, 10)
	if err != nil || len(queued) != 1 {
		t.Fatalf("before pull %v %v", queued, err)
	}
	legacy := httptest.NewRequest(http.MethodGet, "/api/migrate/pull", nil)
	legacy.Header.Set("Authorization", "Bearer "+tok.Secret)
	reject := httptest.NewRecorder()
	srv.migratePull(reject, legacy)
	if paused, err := store.WritesPaused(ctx, st.DB); err != nil || paused || reject.Code != http.StatusUpgradeRequired {
		t.Fatalf("legacy receiver: %d, paused=%v err=%v", reject.Code, paused, err)
	}
	outArchive := filepath.Join(t.TempDir(), "pulled.tar.gz")
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set(backup.MigrateHeader, "1") }))
	defer old.Close()
	if _, err := backup.PullMigration(ctx, tok, backup.PullOptions{URL: old.URL, OutPath: outArchive, HTTPClient: old.Client()}); err == nil {
		t.Fatal("accepted old source")
	}
	pullRes, err := backup.PullMigration(ctx, tok, backup.PullOptions{OutPath: outArchive})
	if err != nil {
		t.Fatalf("PullMigration: %v", err)
	}
	if pullRes.UsedIP != tsHost || pullRes.Meta == nil || !pullRes.Meta.KeepRemoteNodes || !pullRes.Meta.HasCerts {
		t.Fatalf("unexpected pull result: %+v", pullRes)
	}

	// Restore pulled snapshot into a fresh server directory.
	dstDir := t.TempDir()
	if _, _, err := backup.Restore(outArchive, dstDir, ""); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	newCA, err := ca.LoadOrCreate(filepath.Join(dstDir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	if newCA.Fingerprint() != oldCA.Fingerprint() {
		t.Fatal("CA fingerprint changed after pull migration with KeepRemoteNodes")
	}
	if b, err := os.ReadFile(filepath.Join(dstDir, "node", "web", "tls", "vpn.example.com", "fullchain.pem")); err != nil || string(b) != "CERT-DATA" {
		t.Fatalf("ACME cert not restored from pull archive: %q %v", b, err)
	}
	dstStore, err := store.Open(ctx, filepath.Join(dstDir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dstStore.Close()
	dstSvc := service.New(dstStore)
	if !dstSvc.BotPaused(ctx) {
		t.Fatal("expected restored snapshot to boot with bot paused")
	}

	if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "frozen"}); err == nil {
		t.Fatal("source accepted a write after pull")
	}
	if _, err := backup.Create(ctx, dstStore, dstDir, "test", io.Discard); err == nil {
		t.Fatal("standby archive bypassed handoff")
	}
	if _, err := dstSvc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "early"}); err == nil {
		t.Fatal("standby accepted a write")
	}
	if _, err := dstSvc.RetryDelivery(ctx, hook.ID, queued[0].ID); err == nil || calls.Load() != 0 {
		t.Fatal("standby claimed delivery")
	}
	if _, err := dstSvc.SetupAllInOne(ctx, service.ActorCLI, service.SetupInput{Domain: "new.example.test"}); err != nil {
		t.Fatalf("standby install: %v", err)
	}
	// Simulate a lost commit response: the source has committed but the destination cannot write yet.
	snapshot, recipient, _, err := store.Handoff(ctx, dstStore.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.CommitMigration(ctx, tok.Secret, service.MigrationTarget{Snapshot: snapshot, Recipient: recipient, NewIP: "203.0.113.99", GatewayAddr: "203.0.113.99:9443"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dstSvc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "lost"}); err == nil {
		t.Fatal("activated before confirmation")
	}
	// Commit handoff: pauses source bot, switches external nodes, and consumes the token.
	commitRes, err := backup.CommitMigration(ctx, tok, backup.CommitOptions{Destination: dstStore,
		NewIP:       "203.0.113.99",
		GatewayAddr: "203.0.113.99:9443",
	})
	if err != nil {
		t.Fatalf("CommitMigration: %v", err)
	}
	if !commitRes.OK || !commitRes.BotPaused || commitRes.NodesSwitched != 2 || len(commitRes.NodesFailed) != 1 || commitRes.NodesFailed[0] != "DE2" {
		t.Fatalf("unexpected commit result: %+v", commitRes)
	}
	if switchedAddr != "203.0.113.99:9443" {
		t.Fatalf("SwitchNodes got %q, want 203.0.113.99:9443", switchedAddr)
	}
	if !svc.BotPaused(ctx) {
		t.Fatal("source panel bot was not paused on commit")
	}

	if _, err := dstSvc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "after"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "retired"}); err == nil {
		t.Fatal("old panel kept writing")
	}
	events, err := store.ListAPIEvents(ctx, dstStore.DB, queued[0].EventID, []string{"user.created"}, 10)
	if err != nil || len(events) != 1 || events[0].ID <= queued[0].EventID {
		t.Fatalf("cursor not advanced: %v %v", events, err)
	}
	remaining, err := store.ListDeliveries(ctx, dstStore.DB, hook.ID, 10)
	if err != nil || len(remaining) != 2 || remaining[1].ID != queued[0].ID || remaining[1].State != "pending" {
		t.Fatalf("pending queue: %v %v", remaining, err)
	}
	if _, err := svc.RetryDelivery(ctx, hook.ID, queued[0].ID); err == nil || calls.Load() != 0 {
		t.Fatal("retired panel delivered webhook")
	}
	for i, row := range []*store.Delivery{queued[0], queued[0], remaining[0]} {
		sent, err := dstSvc.RetryDelivery(ctx, hook.ID, row.ID)
		if err != nil || sent.Status != []int{503, 204, 204}[i] || calls.Load() != int32(i+1) || <-bodies != row.Body {
			t.Fatalf("delivery %d: %+v, %v", i, sent, err)
		}
	}
	// Replay pull and redirecting a committed transfer must be rejected.
	if _, err := backup.PullMigration(ctx, tok, backup.PullOptions{OutPath: filepath.Join(t.TempDir(), "again.tar.gz")}); err == nil {
		t.Fatal("expected replay pull after commit to fail")
	}
	if _, err := backup.CommitMigration(ctx, tok, backup.CommitOptions{Destination: dstStore, NewIP: "203.0.113.99"}); err == nil {
		t.Fatal("expected replay commit to fail")
	}
}

func TestValidRemoteGatewayAddr(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"203.0.113.99:9443", "203.0.113.99:9443"},
		{"[2001:db8::9]:9443", "[2001:db8::9]:9443"},
		{"panel.example.com:9443", "panel.example.com:9443"},
		{"127.0.0.1:9443", ""},
		{"[::1]:9443", ""},
		{"0.0.0.0:9443", ""},
		{"localhost:9443", ""},
		{"203.0.113.99", ""},
		{"203.0.113.99:99999", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := validRemoteGatewayAddr(tc.in); got != tc.want {
			t.Errorf("validRemoteGatewayAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMigratePullRollbackAndBotBarrier(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	secret, _, err := svc.CreateMigrationToken(ctx, service.ActorCLI, service.MigrationTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Service: svc, DataDir: filepath.Join(dir, "missing")})
	checkRollback := func(ctxPull context.Context) error {
		t.Helper()
		_, _, err := srv.preparePull(ctxPull, secret)
		if err == nil {
			t.Fatal("unexpected archive")
		}
		if e := store.CheckWrites(ctx, st.DB); e != nil {
			t.Fatalf("source frozen after %v: %v", err, e)
		}
		return err
	}
	if err := checkRollback(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	srv.cfg.DataDir = dir
	if _, err := st.DB.ExecContext(ctx, "CREATE TRIGGER reject_snapshot BEFORE DELETE ON settings WHEN OLD.key='migrate.token' BEGIN SELECT RAISE(ABORT,'reject snapshot'); END"); err != nil {
		t.Fatal(err)
	}
	if err := checkRollback(ctx); !strings.Contains(err.Error(), "reject snapshot") {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, "DROP TRIGGER reject_snapshot"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetBotToken(ctx, service.ActorCLI, "123456789:AABBCCDDEEFFGGHHIIJJKKLL"); err != nil {
		t.Fatal(err)
	}
	srv.cfg.Bot = bot.New(bot.Config{Service: svc, API: "http://127.0.0.1:1"})
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var he *httpError
	if err := checkRollback(short); !errors.As(err, &he) || he.code != 503 {
		t.Fatalf("unresponsive bot: %v", err)
	}
	botCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.cfg.Bot.Run(botCtx) }()
	defer func() { stop(); <-done }()
	tmp, _, err := srv.preparePull(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if !srv.cfg.Bot.Status().Paused {
		t.Fatal("snapshot before bot stopped")
	}
	if _, _, err := srv.preparePull(ctx, secret); !errors.Is(err, service.ErrMigrationTokenInvalid) {
		t.Fatalf("duplicate pull: %v", err)
	}
}

func TestMigrationRejectsMutationsWith503(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := New(Config{Service: service.New(st)})
	if err := st.Tx(ctx, func(q store.DBTX) error { return store.FreezeWrites(ctx, q, "snapshot", time.Now().Unix()+60) }); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	triggerErr := store.SetSetting(ctx, st.DB, "test.key", "blocked")
	if !errors.Is(triggerErr, store.ErrWritesPaused) {
		t.Fatal(triggerErr)
	}
	if e := srv.v1Error(req, &v1Ctx{}, triggerErr); e.status != 503 || e.code != "writes_paused" {
		t.Fatal(e)
	}
	for i, fn := range []apiFunc{srv.nodeAction, srv.renewNodeCerts, srv.renewSelfCerts, srv.startNodesVycheck, srv.setUpdateChannel, srv.runUpdates, func(*http.Request) (any, error) { return nil, triggerErr }} {
		w := httptest.NewRecorder()
		srv.respond(w, req, fn)
		if w.Code != 503 {
			t.Errorf("mutation %d: %d %s", i, w.Code, w.Body.String())
		}
	}
}
