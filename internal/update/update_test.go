package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadSource(t *testing.T) {
	dir := t.TempDir()
	EnvFile = filepath.Join(dir, "install.env")
	if s := LoadSource(); s.Ref != "main" || s.Release != "edge-main" {
		t.Fatalf("defaults: %+v", s)
	}
	env := "# comment\nVYNEL_REF=claude/x\nVYNEL_GH_PROXY=https://ghfast.top/\nVYNEL_RELEASE_URL=javascript:alert(1)\nVYNEL_RELEASE=\nEVIL=1\n"
	if err := os.WriteFile(EnvFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	s := LoadSource()
	wantRelease := devRelease("claude/x")
	if s.Ref != "claude/x" || s.Release != wantRelease || s.GHProxy != "https://ghfast.top/" || s.ReleaseURL != "" {
		t.Fatalf("parsed: %+v", s)
	}
	if got := s.releaseURL(); got != "https://ghfast.top/https://github.com/vyto4ka/vynel/releases/download/"+wantRelease {
		t.Fatalf("release url %q", got)
	}
	if s.Channel() != ChannelDev {
		t.Fatalf("an edge release is the dev channel: %+v", s)
	}
	httpEnv := "VYNEL_GH_PROXY=http://insecure.example/\nVYNEL_RELEASE_URL=http://insecure.example/r\n"
	if err := os.WriteFile(EnvFile, []byte(httpEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := LoadSource(); bad.GHProxy != "" || bad.ReleaseURL != "" {
		t.Fatalf("plain HTTP URLs must be rejected: %+v", bad)
	}
}

func TestStableChannel(t *testing.T) {
	dir := t.TempDir()
	EnvFile = filepath.Join(dir, "etc", "install.env")
	// What the installer writes for a new install.
	if err := SaveSource(Source{Ref: "main", Release: ReleaseLatest, GHProxy: "https://ghfast.top/"}); err != nil {
		t.Fatal(err)
	}
	s := LoadSource()
	if s.Release != ReleaseLatest || s.Channel() != ChannelStable || s.Ref != "main" {
		t.Fatalf("stable: %+v", s)
	}
	if got := s.releaseURL(); got != "https://ghfast.top/https://github.com/vyto4ka/vynel/releases/latest/download" {
		t.Fatalf("latest url %q", got)
	}
	if got := (Source{Release: "v1.2.3"}).releaseURL(); got != "https://github.com/vyto4ka/vynel/releases/download/v1.2.3" {
		t.Fatalf("pinned url %q", got)
	}
	if (Source{Release: "v1.2.3"}).Channel() != ChannelStable {
		t.Fatal("a pinned release is stable")
	}
}

func TestWithChannel(t *testing.T) {
	stable := Source{Ref: "main", Release: ReleaseLatest, ReleaseURL: "https://mirror.example/r", GHProxy: "https://ghfast.top/"}
	dev, err := stable.WithChannel(ChannelDev, "claude/x")
	if err != nil || dev.Release != devRelease("claude/x") || dev.Ref != "claude/x" || dev.ReleaseURL != "" || dev.GHProxy != stable.GHProxy {
		t.Fatalf("to dev: %+v %v", dev, err)
	}
	if again, err := dev.WithChannel(ChannelDev, ""); err != nil || again.Release != dev.Release {
		t.Fatalf("dev without a branch keeps the current one: %+v %v", again, err)
	}
	back, err := dev.WithChannel(ChannelStable, "")
	if err != nil || back.Release != ReleaseLatest || back.Channel() != ChannelStable {
		t.Fatalf("back to stable: %+v %v", back, err)
	}
	for _, c := range [][2]string{{ChannelStable, "main"}, {"nightly", ""}, {ChannelDev, "bad branch;rm"}} {
		if _, err := stable.WithChannel(c[0], c[1]); err == nil {
			t.Errorf("accepted channel %q ref %q", c[0], c[1])
		}
	}
	// What is saved is what is loaded.
	EnvFile = filepath.Join(t.TempDir(), "install.env")
	if err := SaveSource(dev); err != nil {
		t.Fatal(err)
	}
	if got := LoadSource(); got != dev {
		t.Fatalf("round trip: %+v, want %+v", got, dev)
	}
}

// A node installed before channels follows edge-main; told the panel's release, it moves there
// (keeping its mirror) and stays on it for later updates.
func TestFollowThePanel(t *testing.T) {
	old := Source{Ref: "main", Release: "edge-main", ReleaseURL: "https://mirror.example/r", GHProxy: "https://ghfast.top/"}
	s, err := old.Follow(ReleaseLatest, "main")
	if err != nil || s.Release != ReleaseLatest || s.Ref != "main" || s.ReleaseURL != "" || s.GHProxy != old.GHProxy || s.Channel() != ChannelStable {
		t.Fatalf("to stable: %+v %v", s, err)
	}
	if same, err := old.Follow("edge-main", ""); err != nil || same != old {
		t.Fatalf("the same release changes nothing: %+v %v", same, err)
	}
	dev, err := s.Follow("edge-test", "test")
	if err != nil || dev.Release != "edge-test" || dev.Ref != "test" || dev.Channel() != ChannelDev {
		t.Fatalf("to the panel's test builds: %+v %v", dev, err)
	}
	for _, c := range [][2]string{{"", ""}, {"latest;rm", ""}, {"edge-x", "bad branch"}} {
		if _, err := old.Follow(c[0], c[1]); err == nil {
			t.Errorf("accepted release %q ref %q", c[0], c[1])
		}
	}
}

func withUnsignedBuiltIn(t *testing.T) {
	t.Helper()
	orig := installerSource
	installerSource = func() []byte {
		return []byte("#!/usr/bin/env bash\nRELEASE_PUBKEY=\"${VYNEL_RELEASE_PUBKEY:-}\"\nEDGE_PUBKEY=\"${VYNEL_EDGE_PUBKEY:-}\"\n")
	}
	t.Cleanup(func() { installerSource = orig })
}

func TestUnsignedRefusedByDefault(t *testing.T) {
	withUnsignedBuiltIn(t)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte("#!/bin/sh\necho PWNED\n"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	EnvFile = filepath.Join(dir, "install.env")
	ResultFile, LogFile = filepath.Join(dir, "r", "last.json"), filepath.Join(dir, "update.log")
	_ = SaveSource(Source{Ref: "main", Release: ReleaseLatest})

	if err := Start(context.Background()); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("Start without key: got %v, want ErrUnsigned", err)
	}
	var out strings.Builder
	err := run(context.Background(), &out, Source{Ref: "main", Release: ReleaseLatest, ReleaseURL: srv.URL + "/rel"}, false, nil)
	if !errors.Is(err, ErrUnsigned) {
		t.Fatalf("run without key: got %v, want ErrUnsigned", err)
	}
	if hits != 0 || strings.Contains(out.String(), "PWNED") {
		t.Fatalf("unsigned update contacted server (%d hits) or executed script:\n%s", hits, out.String())
	}
	if r := LastResult(); r == nil || r.OK {
		t.Fatalf("expected failed result, got %+v", r)
	}
}

// With --allow-unsigned-updates (explicit opt-in) and no key, the update runs the release's installer.
func TestRunTakesTheInstallerFromTheRelease(t *testing.T) {
	withUnsignedBuiltIn(t)
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.URL.Path == "/rel/install.sh" {
			_, _ = w.Write([]byte("#!/bin/sh\n" + updateTransactionMarker + "\necho \"installer of the release: $*\"\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	ResultFile, LogFile = filepath.Join(dir, "r", "last.json"), filepath.Join(dir, "update.log")
	var out strings.Builder
	if err := run(context.Background(), &out, Source{Ref: "main", Release: ReleaseLatest, ReleaseURL: srv.URL + "/rel"}, true, nil); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "installer of the release: --mode update --yes --allow-unsigned-updates") {
		t.Fatalf("the release's installer did not run:\n%s", out.String())
	}
	if len(asked) != 1 || asked[0] != "/rel/install.sh" {
		t.Fatalf("asked %v", asked)
	}
	if r := LastResult(); r == nil || r.Running || !r.OK {
		t.Fatalf("result %+v", r)
	}
}

func TestRunUsesBuiltInInstallerForLegacyRelease(t *testing.T) {
	withUnsignedBuiltIn(t)
	readKeys := installerSource
	installerSource = func() []byte {
		return append(readKeys(), []byte(updateTransactionMarker+"\necho built-in transaction\n")...)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#!/bin/sh\necho legacy installer\n"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	oldResult, oldLog := ResultFile, LogFile
	t.Cleanup(func() { ResultFile, LogFile = oldResult, oldLog })
	ResultFile, LogFile = filepath.Join(dir, "last.json"), filepath.Join(dir, "update.log")
	var out strings.Builder
	if err := run(t.Context(), &out, Source{Release: ReleaseLatest, ReleaseURL: srv.URL}, true, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "built-in transaction") || strings.Contains(out.String(), "legacy installer") {
		t.Fatalf("unexpected installer output: %s", &out)
	}
}

func TestRunBoundsWaitForInstallerOutput(t *testing.T) {
	withUnsignedBuiltIn(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#!/bin/sh\n" + updateTransactionMarker + "\nsleep 1 &\n"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	oldResult, oldLog, oldDelay := ResultFile, LogFile, installerWaitDelay
	t.Cleanup(func() { ResultFile, LogFile, installerWaitDelay = oldResult, oldLog, oldDelay })
	ResultFile, LogFile, installerWaitDelay = filepath.Join(dir, "last.json"), filepath.Join(dir, "update.log"), 40*time.Millisecond
	err := run(t.Context(), nil, Source{Release: ReleaseLatest, ReleaseURL: srv.URL}, true, nil)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("installer wait: %v", err)
	}
	if st := LastResult(); st == nil || st.OK || st.Running {
		t.Fatalf("installer status: %+v", st)
	}
}

func TestLatest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good/VERSION":
			_, _ = w.Write([]byte("abc1234\n"))
		case "/bad/VERSION":
			_, _ = w.Write([]byte("<html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if v, err := Latest(ctx, Source{ReleaseURL: srv.URL + "/good"}); err != nil || v != "abc1234" {
		t.Fatalf("good: %q %v", v, err)
	}
	if _, err := Latest(ctx, Source{ReleaseURL: srv.URL + "/bad"}); err == nil {
		t.Fatal("a page that is not a version must be rejected")
	}
	if _, err := Latest(ctx, Source{ReleaseURL: srv.URL + "/none"}); err == nil {
		t.Fatal("404 must be an error")
	}
}

func TestResultAndTail(t *testing.T) {
	dir := t.TempDir()
	ResultFile = filepath.Join(dir, "r", "last.json")
	if LastResult() != nil {
		t.Fatal("no result yet")
	}
	log := filepath.Join(dir, "log")
	_ = os.WriteFile(log, []byte("a\n\x1b[31m  ✗ boom\x1b[0m\r\n\nb\nc\n"), 0o600)
	saveResult(Result{OK: false, Error: tail(log, 3)})
	r := LastResult()
	if r == nil || r.OK || r.Error != "✗ boom\nb\nc" {
		t.Fatalf("result %+v", r)
	}
}

func TestRunReportsLogOpenFailure(t *testing.T) {
	t.Setenv("VYNEL_UPDATE_WORKER", "1")
	dir := t.TempDir()
	oldResult, oldLog := ResultFile, LogFile
	t.Cleanup(func() { ResultFile, LogFile = oldResult, oldLog })
	ResultFile, LogFile = filepath.Join(dir, "last.json"), dir
	started := time.Now().Add(-time.Second).Unix()
	saveResult(Result{Running: true, StartedAt: started})

	err := run(context.Background(), nil, Source{}, false, nil)
	if err == nil {
		t.Fatal("expected an error opening the log")
	}
	st := LocalStatus()
	if st == nil || st.Running || st.OK || st.StartedAt != started || st.FinishedAt < started || !strings.Contains(st.Log, err.Error()) {
		t.Fatalf("log open error was not reported: %+v", st)
	}
}

func TestRunPreservesInitialStartLog(t *testing.T) {
	withUnsignedBuiltIn(t)
	t.Setenv("VYNEL_UPDATE_WORKER", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rel/install.sh" {
			_, _ = w.Write([]byte("#!/bin/sh\n" + updateTransactionMarker + "\necho \"step two\"\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	ResultFile, LogFile = filepath.Join(dir, "r", "last.json"), filepath.Join(dir, "update.log")
	started := LastResult()
	if started != nil {
		t.Fatal("unexpected result")
	}
	initStarted := int64(9999999999)
	// Use a current timestamp within the 30s Start() window:
	if fi, err := os.Stat(dir); err == nil {
		initStarted = fi.ModTime().Unix()
	}
	_ = os.WriteFile(LogFile, []byte("[12:00:00] Запуск службы обновления\n"), 0o644)
	saveResult(Result{Running: true, StartedAt: initStarted})
	var out strings.Builder
	if err := run(context.Background(), &out, Source{Ref: "main", Release: ReleaseLatest, ReleaseURL: srv.URL + "/rel"}, true, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	st := LocalStatus()
	if st == nil || !st.OK || st.StartedAt != initStarted {
		t.Fatalf("status: %+v, want StartedAt=%d", st, initStarted)
	}
	if !strings.Contains(st.Log, "Запуск службы обновления") || !strings.Contains(st.Log, "step two") {
		t.Fatalf("expected both initial Start line and installer output in log:\n%s", st.Log)
	}
}

func TestDevBranchTagsAndLegacySource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "install.env")
	prev := EnvFile
	t.Cleanup(func() { EnvFile = prev })
	EnvFile = path
	if err := os.WriteFile(path, []byte("VYNEL_REF=feature/ui\nVYNEL_RELEASE=edge-feature-ui\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadSource().Release; got != "edge--feature-ui-c21b0db9e3c1f152" {
		t.Fatalf("migrated tag = %q", got)
	}
	if got := devRelease("feature-ui"); got != "edge--feature-ui-4bfdb6c02ce2732a" {
		t.Fatalf("dash branch tag = %q", got)
	}
}

func TestUpdateLockRejectsOtherEntryPointsBeforeReadingSource(t *testing.T) {
	dir := t.TempDir()
	env, log, result := EnvFile, LogFile, ResultFile
	t.Cleanup(func() { EnvFile, LogFile, ResultFile = env, log, result })
	EnvFile, LogFile, ResultFile = filepath.Join(dir, "install.env"), filepath.Join(dir, "update.log"), filepath.Join(dir, "last.json")
	lock, err := updateLock(false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	choose := func(s Source) (Source, error) {
		t.Error("second update read the source while the lock was held")
		return s, nil
	}
	if err := RunWithUnsigned(t.Context(), nil, true, choose); !errors.Is(err, ErrRunning) {
		t.Errorf("foreground: %v", err)
	}
	if err := StartWithUnsigned(t.Context(), true, choose); !errors.Is(err, ErrRunning) {
		t.Errorf("background: %v", err)
	}
	if err := SaveSource(Source{}); !errors.Is(err, ErrRunning) {
		t.Errorf("source change: %v", err)
	}
	if _, err := os.Stat(LogFile); !os.IsNotExist(err) || LastResult() != nil {
		t.Fatalf("second update changed status or logs: %v", err)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestRunKeepsWritingLogWhenStdoutFails(t *testing.T) {
	withUnsignedBuiltIn(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rel/install.sh" {
			_, _ = w.Write([]byte("#!/bin/sh\n" + updateTransactionMarker + "\necho \"line after broken stdout\"\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	ResultFile, LogFile = filepath.Join(dir, "r", "last.json"), filepath.Join(dir, "update.log")
	if err := run(context.Background(), brokenWriter{}, Source{Ref: "main", Release: ReleaseLatest, ReleaseURL: srv.URL + "/rel"}, true, nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	st := LocalStatus()
	if st == nil || !st.OK || !strings.Contains(st.Log, "line after broken stdout") {
		t.Fatalf("expected log to be written despite broken stdout, got %+v", st)
	}
}

func TestRunPassesInheritedLockOnFD3(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix flock fd handoff")
	}
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	withUnsignedBuiltIn(t)
	dir := t.TempDir()
	oldEnv, oldResult, oldLog := EnvFile, ResultFile, LogFile
	t.Cleanup(func() { EnvFile, ResultFile, LogFile = oldEnv, oldResult, oldLog })
	EnvFile = filepath.Join(dir, "install.env")
	ResultFile = filepath.Join(dir, "r", "last.json")
	LogFile = filepath.Join(dir, "update.log")
	t.Setenv("TEST_LOCK_FILE", EnvFile+".lock")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rel/install.sh" {
			_, _ = w.Write([]byte("#!/usr/bin/env bash\n" + updateTransactionMarker + "\nset -euo pipefail\n" +
				"[[ \"$TEST_LOCK_FILE\" -ef /proc/self/fd/3 ]]\n" +
				"flock -n 3\n" +
				"if flock -n \"$TEST_LOCK_FILE\" true; then exit 2; fi\n" +
				"echo \"inherited lock ok\"\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("VYNEL_UPDATE_WORKER", "1")
	t.Setenv("VYNEL_REF", "main")
	t.Setenv("VYNEL_RELEASE", ReleaseLatest)
	t.Setenv("VYNEL_RELEASE_URL", srv.URL+"/rel")
	t.Setenv("VYNEL_GH_PROXY", "")

	var out strings.Builder
	if err := RunWithUnsigned(t.Context(), &out, true); err != nil {
		t.Fatalf("RunWithUnsigned: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "inherited lock ok") {
		t.Fatalf("expected inherited lock verification output, got:\n%s", out.String())
	}
	if st := LocalStatus(); st == nil || !st.OK || st.Running {
		t.Fatalf("unexpected status: %+v", st)
	}
}
