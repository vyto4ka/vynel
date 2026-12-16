package vycheck

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildFakeRelease(t *testing.T, script string) (archive []byte, sha string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name: "vycheck",
		Mode: 0o755,
		Size: int64(len(script)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(script)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestTimeoutForMode(t *testing.T) {
	cases := []struct {
		mode string
		want time.Duration
	}{
		{ModeMin, 15 * time.Minute},
		{ModeMed, 40 * time.Minute},
		{ModeFull, 60 * time.Minute},
		{"", 15 * time.Minute},
	}
	for _, tc := range cases {
		if got := TimeoutForMode(tc.mode); got != tc.want {
			t.Errorf("TimeoutForMode(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestNormalizeRequest(t *testing.T) {
	req, err := NormalizeRequest(Request{RunID: "r1", ExpectCountry: "de"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if req.Mode != ModeMin || req.Lang != "ru" || req.Family != FamilyBoth || req.ExpectCountry != "DE" {
		t.Fatalf("unexpected normalized request: %+v", req)
	}
	if _, err := NormalizeRequest(Request{RunID: "r1", Mode: "invalid"}); err == nil {
		t.Fatal("expected error for invalid mode")
	}
	if _, err := NormalizeRequest(Request{RunID: "r1", Family: "v5"}); err == nil {
		t.Fatal("expected error for invalid family")
	}
	if _, err := NormalizeRequest(Request{}); err == nil {
		t.Fatal("expected error for empty runId")
	}
	req2, err := NormalizeRequest(Request{RunID: "r2", ExpectCountry: "invalid-country"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if req2.ExpectCountry != "" {
		t.Fatalf("expected invalid country to be cleared, got %q", req2.ExpectCountry)
	}
}

func TestRunnerSuccessAndZeroTrace(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only runner execution test")
	}
	script := `#!/bin/sh
printf '{"schema_version":"1.0","version":"v0.1.4-test","mode":"min","lang":"ru","duration_ms":42,"args":"%s"}\n' "$*"
`
	archive, sum := buildFakeRelease(t, script)
	asset := fmt.Sprintf("vycheck_linux_%s.tar.gz", runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sum, asset)
		case "/" + asset:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	stageBase := t.TempDir()
	r := &Runner{
		BaseURL:   srv.URL,
		StageDirs: []string{stageBase},
	}

	done := make(chan Status, 1)
	var mu sync.Mutex
	var states []string
	err := r.Start(Request{
		RunID:         "run-ok",
		Mode:          ModeMin,
		Lang:          "ru",
		Family:        FamilyV4,
		ExpectCountry: "DE",
	}, func(st Status) {
		mu.Lock()
		states = append(states, st.State)
		mu.Unlock()
		if !IsActive(st.State) {
			select {
			case done <- st:
			default:
			}
		}
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	select {
	case final := <-done:
		if final.State != StateDone {
			t.Fatalf("final state = %q, err = %q", final.State, final.Error)
		}
		if final.VycheckVersion != "v0.1.4-test" {
			t.Fatalf("version = %q, want v0.1.4-test", final.VycheckVersion)
		}
		var parsed map[string]any
		if err := json.Unmarshal(final.Report, &parsed); err != nil {
			t.Fatalf("invalid JSON report: %v", err)
		}
		argsStr, _ := parsed["args"].(string)
		for _, want := range []string{"--self-unlink", "--json", "--show-ip", "-m min", "-l ru", "-4", "--expect-country DE"} {
			if !strings.Contains(argsStr, want) {
				t.Errorf("args %q missing %q", argsStr, want)
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for vycheck runner")
	}

	entries, err := os.ReadDir(stageBase)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected stage directory to be cleaned up, found %d entries", len(entries))
	}
}

func TestRunnerChecksumMismatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only runner execution test")
	}
	archive, _ := buildFakeRelease(t, "#!/bin/sh\necho '{}'\n")
	asset := fmt.Sprintf("vycheck_linux_%s.tar.gz", runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", strings.Repeat("a", 64), asset)
		case "/" + asset:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	r := &Runner{BaseURL: srv.URL, StageDirs: []string{t.TempDir()}}
	done := make(chan Status, 1)
	if err := r.Start(Request{RunID: "run-badsha", Mode: ModeMin}, func(st Status) {
		if !IsActive(st.State) {
			select {
			case done <- st:
			default:
			}
		}
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case final := <-done:
		if final.State != StateError || !strings.Contains(final.Error, "SHA-256") {
			t.Fatalf("expected SHA-256 error, got state=%q err=%q", final.State, final.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for checksum failure")
	}
}

func TestRunnerTimeoutAndCancelAndBusy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only runner execution test")
	}
	archive, sum := buildFakeRelease(t, "#!/bin/sh\nsleep 30\n")
	asset := fmt.Sprintf("vycheck_linux_%s.tar.gz", runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sum, asset)
		case "/" + asset:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Test timeout
	rTimeout := &Runner{BaseURL: srv.URL, StageDirs: []string{t.TempDir()}, TimeoutOverride: 300 * time.Millisecond}
	done := make(chan Status, 1)
	if err := rTimeout.Start(Request{RunID: "run-to", Mode: ModeMin}, func(st Status) {
		if !IsActive(st.State) {
			select {
			case done <- st:
			default:
			}
		}
	}); err != nil {
		t.Fatalf("Start timeout test: %v", err)
	}
	if err := rTimeout.Start(Request{RunID: "run-dup", Mode: ModeMin}, nil); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
	select {
	case final := <-done:
		if final.State != StateError || !strings.Contains(final.Error, "таймаут") {
			t.Fatalf("expected timeout error, got state=%q err=%q", final.State, final.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for deadline exceeded")
	}

	// Test explicit cancel
	rCancel := &Runner{BaseURL: srv.URL, StageDirs: []string{t.TempDir()}, TimeoutOverride: 30 * time.Second}
	running := make(chan struct{}, 1)
	canceled := make(chan Status, 1)
	if err := rCancel.Start(Request{RunID: "run-cancel", Mode: ModeMin}, func(st Status) {
		if st.State == StateRunning {
			select {
			case running <- struct{}{}:
			default:
			}
		}
		if !IsActive(st.State) {
			select {
			case canceled <- st:
			default:
			}
		}
	}); err != nil {
		t.Fatalf("Start cancel test: %v", err)
	}
	select {
	case <-running:
	case <-time.After(5 * time.Second):
		t.Fatal("runner never reached running state")
	}
	if !rCancel.Cancel("run-cancel") {
		t.Fatal("Cancel returned false")
	}
	select {
	case final := <-canceled:
		if final.State != StateCanceled {
			t.Fatalf("expected canceled state, got %q (err=%q)", final.State, final.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for canceled state")
	}
}
