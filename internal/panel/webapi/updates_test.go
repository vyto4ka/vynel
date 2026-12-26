package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/update"
)

type updateTestTransport func(*http.Request) (*http.Response, error)

func (f updateTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateCheckDiscardsPreviousSourceResponse(t *testing.T) {
	prevEnv, prevTransport := update.EnvFile, http.DefaultTransport
	t.Cleanup(func() { update.EnvFile, http.DefaultTransport = prevEnv, prevTransport })
	update.EnvFile = filepath.Join(t.TempDir(), "install.env")
	setSource := func(release string) {
		t.Helper()
		if err := os.WriteFile(update.EnvFile, []byte("VYNEL_RELEASE="+release+"\nVYNEL_RELEASE_URL=https://loopback.test/"+release+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	started, finish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	http.DefaultTransport = updateTestTransport(func(r *http.Request) (*http.Response, error) {
		version := "v2.0.0"
		if r.URL.Path == "/latest/VERSION" {
			close(started)
			<-finish
			version = "v1.0.0"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(version))}, nil
	})
	setSource("latest")
	var u updates
	go func() {
		u.check(t.Context(), true)
		close(done)
	}()
	defer func() {
		close(finish)
		<-done
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("old source check never started")
	}
	setSource("edge-main")
	u.reset()
	u.check(t.Context(), false)
	newCheckedAt := u.checkedAt
	if u.latest != "v2.0.0" || newCheckedAt.IsZero() {
		t.Fatalf("new check returned %q", u.latest)
	}
	// Release the old response before asserting every field stays as the new check left it.
	t.Cleanup(func() {
		if u.latest != "v2.0.0" || u.checkedAt != newCheckedAt || u.checking || u.checkErr != "" {
			t.Errorf("stale response changed the update state: %q, %v, %v, %q", u.latest, u.checkedAt, u.checking, u.checkErr)
		}
	})
}

func TestUpdateStates(t *testing.T) {
	now := time.Now()
	var u updates
	check := func(what string, id int64, st *update.Status, online bool, version, want string) {
		t.Helper()
		if got, _, _, _ := u.state(id, st, online, version, now); got != want {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
	}
	old := &update.Status{OK: true, StartedAt: now.Add(-3 * time.Hour).Unix(), FinishedAt: now.Add(-3 * time.Hour).Unix()}
	check("nothing happened", 1, old, true, "v1", "")

	u.markSent(1, "v1", nil)
	check("pressed, node silent", 1, old, true, "v1", UpdSent)
	check("pressed, node went down", 1, old, false, "v1", UpdRestarting)
	running := &update.Status{Running: true, StartedAt: now.Unix(), Log: "downloading"}
	check("node reports running", 1, running, true, "v1", UpdRunning)
	check("running on the new binary already", 1, running, false, "v2", UpdRestarting)
	check("done", 1, &update.Status{OK: true, StartedAt: now.Unix(), FinishedAt: now.Unix()}, true, "v2", UpdDone)

	u.markSent(4, "v1", nil)
	check("failed", 4, &update.Status{StartedAt: now.Unix(), FinishedAt: now.Unix(), Log: "boom"}, true, "v1", UpdFailed)

	// An old agent never reports: after the wait it is a failure with an explanation...
	u.markSent(2, "v1", nil)
	u.jobs[2].sentAt = now.Add(-updateSentWait - time.Second)
	if st, log, _, _ := u.state(2, nil, true, "v1", now); st != UpdFailed || log != silentNode {
		t.Fatalf("silent node: %q %q", st, log)
	}
	// ...until the node comes back with another version (updated by hand): then it is done.
	if st, log, _, _ := u.state(2, nil, true, "v2", now); st != UpdDone || log != "Версия v1 → v2" {
		t.Fatalf("updated by hand: %q %q", st, log)
	}

	// The command itself failed (an agent that does not know the command); updated by hand later.
	u.markSent(3, "v1", errors.New("unknown action 5"))
	if st, log, _, _ := u.state(3, nil, true, "v1", now); st != UpdFailed || log == "" || log == "unknown action 5" {
		t.Fatalf("refused: %q %q", st, log)
	}
	check("refused, then updated by hand", 3, nil, true, "v2", UpdDone)

	// «Скрыть» hides a result for good, and a later update shows again.
	u.dismiss(3)
	check("dismissed", 3, nil, true, "v2", "")
	u.markSent(5, "v1", nil)
	u.dismiss(5)
	check("dismissed failure from the node", 5, &update.Status{StartedAt: now.Unix() - 5, FinishedAt: now.Unix() - 1, Log: "boom"}, true, "v1", "")

	// Real log is preserved even when version changed before FinishedAt caught up.
	u.markSent(6, "v1", nil)
	if st, log, _, _ := u.state(6, &update.Status{Running: false, StartedAt: now.Unix(), Log: "[12:00:01] ok"}, true, "v2", now); st != UpdDone || log != "[12:00:01] ok" {
		t.Fatalf("real log lost on version bump: %q %q", st, log)
	}

	// Empty log on finished status still produces a version summary instead of "".
	u.markSent(7, "v1", nil)
	if st, log, _, _ := u.state(7, &update.Status{OK: true, StartedAt: now.Unix(), FinishedAt: now.Unix()}, true, "v2", now); st != UpdDone || log != "Версия v1 → v2" {
		t.Fatalf("empty done log fallback: %q %q", st, log)
	}
	if st, log, _, _ := u.state(8, &update.Status{OK: true, StartedAt: now.Unix(), FinishedAt: now.Unix(), Version: "v2"}, true, "v2", now); st != UpdDone || log != "Версия v2" {
		t.Fatalf("standalone done log fallback: %q %q", st, log)
	}
}

func TestMergeUpdateStatusDropsStaleLive(t *testing.T) {
	now := time.Now().Unix()
	staleLive := &update.Status{
		Running:    false,
		OK:         true,
		StartedAt:  now - 3600,
		FinishedAt: now - 3550,
		Version:    "v0.2.9",
		Log:        "old update log",
	}
	freshSent := &store.UpdateRun{
		NodeID:      3,
		FromVersion: "v0.2.9",
		State:       UpdSent,
		SentAt:      now,
	}
	if got := mergeUpdateStatus(staleLive, freshSent); got != nil {
		t.Fatalf("expected stale live status to be ignored on fresh trigger, got %+v", got)
	}

	// Once the new update starts and persists its log, a panel restart (live == nil) still serves it.
	persistedRunning := &store.UpdateRun{
		NodeID:      3,
		FromVersion: "v0.2.9",
		State:       UpdRunning,
		SentAt:      now,
		StartedAt:   now + 1,
		Log:         "[12:00:01] downloading vynel",
	}
	got := mergeUpdateStatus(nil, persistedRunning)
	if got == nil || !got.Running || got.Log != "[12:00:01] downloading vynel" {
		t.Fatalf("persisted running log lost: %+v", got)
	}
}

func TestRunUpdatesAndLogsAcrossPanelRestart(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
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
	pw, err := svc.SetAdminCredentials(ctx, service.ActorCLI, "boss")
	if err != nil {
		t.Fatal(err)
	}
	nl, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "Нидерланды", Country: "NL"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeRuntime(ctx, st.DB, nl.ID, store.NodeRuntime{AgentVersion: "v0.2.9"}); err != nil {
		t.Fatal(err)
	}

	var liveStatus *update.Status
	makeClient := func(ver string) *client {
		base, _ := svc.WebPath(ctx)
		srv := New(Config{
			Service:      svc,
			Version:      ver,
			Connected:    func(id int64) bool { return id == nl.ID },
			UpdateStatus: func(id int64) *update.Status { return liveStatus },
			NodeAction: func(ctx context.Context, nodeID int64, action string) (string, error) {
				// Simulate node immediately streaming its first log line BEFORE NodeAction returns!
				now := time.Now().Unix()
				liveStatus = &update.Status{Running: true, StartedAt: now, Log: "[12:00:01] Нидерланды: скачиваем релиз"}
				_ = svc.RecordUpdateStatus(ctx, nodeID, liveStatus)
				return "the update is running", nil
			},
		})
		srv.upd.source = update.LoadSource()
		srv.upd.latest = "v0.3.0"
		srv.upd.checkedAt = time.Now()
		c := &client{t: t, srv: srv, base: strings.TrimSuffix(base, "/")}
		w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true)
		if w.Code != http.StatusOK {
			t.Fatalf("login: %d %s", w.Code, w.Body.String())
		}
		return c
	}

	c1 := makeClient("v0.2.9")
	w := c1.do("POST", "/api/updates/run", `{"target":"node","id":`+strconv.FormatInt(nl.ID, 10)+`}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("updates/run: %d %s", w.Code, w.Body.String())
	}
	var runResp struct {
		StartedIDs []int64      `json:"startedIds"`
		Targets    []UpdateNode `json:"targets"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &runResp); err != nil {
		t.Fatal(err)
	}
	if len(runResp.Targets) != 1 || runResp.Targets[0].ID != nl.ID || !strings.Contains(runResp.Targets[0].Log, "Нидерланды: скачиваем релиз") {
		t.Fatalf("expected initial targets with log in updates/run response, got %+v", runResp.Targets)
	}

	// Simulate panel restart: new Server instance, in-memory liveStatus cleared until node reconnects.
	liveStatus = nil
	c2 := makeClient("v0.3.0")

	w = c2.do("GET", "/api/updates?logs=1", "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("updates?logs=1: %d %s", w.Code, w.Body.String())
	}
	var info UpdateInfo
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.Nodes) != 1 || !strings.Contains(info.Nodes[0].Log, "Нидерланды: скачиваем релиз") || !info.Nodes[0].Updating {
		t.Fatalf("expected persisted live log after panel restart, got %+v", info.Nodes)
	}

	// GET /api/updates/log?id=<nodeID> returns the same node log; bad id returns 400.
	w = c2.do("GET", "/api/updates/log?id="+strconv.FormatInt(nl.ID, 10), "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("updates/log: %d %s", w.Code, w.Body.String())
	}
	var single UpdateNode
	if err := json.Unmarshal(w.Body.Bytes(), &single); err != nil {
		t.Fatal(err)
	}
	if single.ID != nl.ID || !strings.Contains(single.Log, "Нидерланды: скачиваем релиз") {
		t.Fatalf("unexpected single log response: %+v", single)
	}
	w = c2.do("GET", "/api/updates/log?id=abc", "", false)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad id, got %d %s", w.Code, w.Body.String())
	}
}

func TestUpdateLogLocalNodeIDAndDismissReset(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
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
	pw, err := svc.SetAdminCredentials(ctx, service.ActorCLI, "boss")
	if err != nil {
		t.Fatal(err)
	}
	loc, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "Финляндия", Country: "FI", Local: true})
	if err != nil {
		t.Fatal(err)
	}
	rem, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "Эстония", Country: "EE"})
	if err != nil {
		t.Fatal(err)
	}

	base, _ := svc.WebPath(ctx)
	srv := New(Config{
		Service:   svc,
		Version:   "v0.3.1",
		Connected: func(id int64) bool { return true },
		NodeAction: func(ctx context.Context, nodeID int64, action string) (string, error) {
			return "the update is running", nil
		},
	})
	srv.upd.source = update.LoadSource()
	srv.upd.latest = "v0.3.1"
	srv.upd.checkedAt = time.Now()
	c := &client{t: t, srv: srv, base: strings.TrimSuffix(base, "/")}
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}

	// Passing local node's numeric ID to /api/updates/log must resolve to panel (ID 0), not 404.
	w := c.do("GET", "/api/updates/log?id="+strconv.FormatInt(loc.ID, 10), "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("updates/log local node id: %d %s", w.Code, w.Body.String())
	}
	var panelNode UpdateNode
	if err := json.Unmarshal(w.Body.Bytes(), &panelNode); err != nil {
		t.Fatal(err)
	}
	if panelNode.ID != 0 || !panelNode.Local {
		t.Fatalf("expected panel node for local node id, got %+v", panelNode)
	}

	// Dismiss then immediately start a new update in the same second: status must not stay hidden.
	if w := c.do("POST", "/api/updates/dismiss", `{"id":`+strconv.FormatInt(rem.ID, 10)+`}`, true); w.Code != http.StatusOK {
		t.Fatalf("dismiss: %d %s", w.Code, w.Body.String())
	}
	if w := c.do("POST", "/api/updates/run", `{"target":"node","id":`+strconv.FormatInt(rem.ID, 10)+`}`, true); w.Code != http.StatusOK {
		t.Fatalf("run after dismiss: %d %s", w.Code, w.Body.String())
	}
	runs, err := svc.UpdateRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if runs[rem.ID] == nil || runs[rem.ID].DismissedAt != 0 {
		t.Fatalf("expected DismissedAt reset to 0 on new run, got %+v", runs[rem.ID])
	}
	var fresh updates
	fresh.hydrate(runs, time.Now())
	if state, _, _, _ := fresh.state(rem.ID, nil, true, "v0.3.1", time.Now()); state != UpdSent {
		t.Fatalf("expected hydrated state %q after dismiss+run, got %q", UpdSent, state)
	}
	// Without force=true, target=all skips nodes and panel already on latest (v0.3.1).
	prevLog, prevRes := update.LogFile, update.ResultFile
	tmpUpd := t.TempDir()
	update.LogFile = filepath.Join(tmpUpd, "vynel-update.log")
	update.ResultFile = filepath.Join(tmpUpd, "last.json")
	t.Cleanup(func() { update.LogFile, update.ResultFile = prevLog, prevRes })

	if err := store.SetNodeRuntime(ctx, st.DB, rem.ID, store.NodeRuntime{AgentVersion: "v0.3.1"}); err != nil {
		t.Fatal(err)
	}
	if w := c.do("POST", "/api/updates/dismiss", `{"id":`+strconv.FormatInt(rem.ID, 10)+`}`, true); w.Code != http.StatusOK {
		t.Fatalf("dismiss before force check: %d %s", w.Code, w.Body.String())
	}
	srv.upd.mu.Lock()
	delete(srv.upd.jobs, rem.ID)
	srv.upd.mu.Unlock()

	w = c.do("POST", "/api/updates/run", `{"target":"all"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("run all without force: %d %s", w.Code, w.Body.String())
	}
	var noForceResp struct {
		StartedIDs []int64           `json:"startedIds"`
		Failed     map[string]string `json:"failed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &noForceResp); err != nil {
		t.Fatal(err)
	}
	if len(noForceResp.StartedIDs) != 0 || len(noForceResp.Failed) != 0 {
		t.Fatalf("expected nothing started without force, got %+v", noForceResp)
	}

	// With force=true, target=all dispatches update to online remote node and panel even when versions match.
	w = c.do("POST", "/api/updates/run", `{"target":"all","force":true}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("run all with force: %d %s", w.Code, w.Body.String())
	}
	var forceResp struct {
		StartedIDs   []int64           `json:"startedIds"`
		PanelStarted bool              `json:"panelStarted"`
		Failed       map[string]string `json:"failed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &forceResp); err != nil {
		t.Fatal(err)
	}
	if len(forceResp.StartedIDs) == 0 || forceResp.StartedIDs[0] != rem.ID {
		t.Fatalf("expected remote node %d started with force=true, got %+v", rem.ID, forceResp)
	}
	if !forceResp.PanelStarted && forceResp.Failed["Панель"] == "" {
		t.Fatalf("expected panel update to be triggered with force=true, got %+v", forceResp)
	}
}

func TestSetUpdateChannelDuringUpdate(t *testing.T) {
	prevEnv := update.EnvFile
	update.EnvFile = filepath.Join(t.TempDir(), "install.env")
	t.Cleanup(func() { update.EnvFile = prevEnv })
	const env = "VYNEL_RELEASE=latest\n"
	if err := os.WriteFile(update.EnvFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}

	// The source selector runs under the real update lock, before the worker starts.
	err := update.StartWithUnsigned(t.Context(), false, func(src update.Source) (update.Source, error) {
		for lang, want := range map[string]string{"ru": "обновление уже идёт", "en": "an update is already running"} {
			c.lang = lang
			w := c.do("POST", "/api/updates/channel", `{"channel":"dev"}`, true)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s: got %d %s, want 409 with %q", lang, w.Code, w.Body.String(), want)
			}
		}
		return src, context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(update.EnvFile); err != nil || string(got) != env {
		t.Fatalf("install.env changed: %q, %v", got, err)
	}
}

func TestSetUpdateChannelAndCommitInfo(t *testing.T) {
	prevEnv := update.EnvFile
	update.EnvFile = filepath.Join(t.TempDir(), "install.env")
	t.Cleanup(func() { update.EnvFile = prevEnv })
	if err := update.SaveSource(update.Source{
		Ref:     "main",
		Release: update.ReleaseLatest,
		GHProxy: "https://127.0.0.1:1/",
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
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
	pw, err := svc.SetAdminCredentials(ctx, service.ActorCLI, "boss")
	if err != nil {
		t.Fatal(err)
	}

	base, _ := svc.WebPath(ctx)
	srv := New(Config{
		Service: svc,
		Version: "v0.3.0",
		Commit:  "8547660",
		UI: fstest.MapFS{
			"index.html":     {Data: []byte("<html></html>")},
			"Чикенбурбе.png": {Data: []byte("\x89PNG\r\n\x1a\nburger")},
		},
	})
	srv.upd.source = update.LoadSource()
	srv.upd.latest = "v0.3.0"
	srv.upd.checkedAt = time.Now()
	c := &client{t: t, srv: srv, base: strings.TrimSuffix(base, "/")}
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}

	if w := c.do("GET", "/%D0%A7%D0%B8%D0%BA%D0%B5%D0%BD%D0%B1%D1%83%D1%80%D0%B1%D0%B5.png", "", false); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("static png: %d ct=%q", w.Code, w.Header().Get("Content-Type"))
	}

	w := c.do("GET", "/api/updates", "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("get updates: %d %s", w.Code, w.Body.String())
	}
	var info UpdateInfo
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.Channel != update.ChannelStable || info.Release != update.ReleaseLatest || info.Ref != "main" || info.Commit != "8547660" {
		t.Fatalf("unexpected initial update info: %+v", info)
	}

	// Switch to dev channel (main).
	w = c.do("POST", "/api/updates/channel", `{"channel":"dev","ref":"main"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set channel dev/main: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.Channel != update.ChannelDev || info.Release != "edge-main" || info.Ref != "main" {
		t.Fatalf("unexpected dev/main update info: %+v", info)
	}
	if got := update.LoadSource(); got.Channel() != update.ChannelDev || got.Release != "edge-main" {
		t.Fatalf("persisted source mismatch: %+v", got)
	}

	// Switch to custom branch (plain name, GitHub tree URL, and refs/heads/ prefix) and back to stable.
	w = c.do("POST", "/api/updates/channel", `{"channel":"dev","ref":"feat/test"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set channel dev/feat/test: %d %s", w.Code, w.Body.String())
	}
	if got := update.LoadSource(); got.Release != "edge--feat-test-fa687a8f1831b93c" || got.Ref != "feat/test" {
		t.Fatalf("persisted custom branch mismatch: %+v", got)
	}

	w = c.do("POST", "/api/updates/channel", `{"channel":"dev","ref":"https://github.com/vyto4ka/vynel/tree/feat/xray-templates-and-node-configs?tab=1#readme"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set channel dev from GitHub URL: %d %s", w.Code, w.Body.String())
	}
	if got := update.LoadSource(); got.Release != "edge--feat-xray-templates-and-node-configs-f03448521ab97458" || got.Ref != "feat/xray-templates-and-node-configs" {
		t.Fatalf("persisted GitHub URL branch mismatch: %+v", got)
	}

	w = c.do("POST", "/api/updates/channel", `{"channel":"dev","ref":"refs/heads/fix/branch-upd/"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set channel dev from refs/heads: %d %s", w.Code, w.Body.String())
	}
	if got := update.LoadSource(); got.Release != "edge--fix-branch-upd-eeb4a588cdebdeb6" || got.Ref != "fix/branch-upd" {
		t.Fatalf("persisted refs/heads branch mismatch: %+v", got)
	}

	w = c.do("POST", "/api/updates/channel", `{"channel":"stable"}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("set channel stable: %d %s", w.Code, w.Body.String())
	}
	if got := update.LoadSource(); got.Channel() != update.ChannelStable || got.Release != update.ReleaseLatest {
		t.Fatalf("persisted stable source mismatch: %+v", got)
	}

	// Validation errors.
	if w := c.do("POST", "/api/updates/channel", `{"channel":"nightly"}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown channel, got %d %s", w.Code, w.Body.String())
	}
	if w := c.do("POST", "/api/updates/channel", `{"channel":"dev","ref":"bad branch!"}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad branch, got %d %s", w.Code, w.Body.String())
	}
}
