package vycheck

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL points to the latest GitHub Release assets of vyto4ka/vycheck.
const DefaultBaseURL = "https://github.com/vyto4ka/vycheck/releases/latest/download"

const (
	maxChecksumsBytes = 64 << 10 // 64 KiB
	maxArchiveBytes   = 64 << 20 // 64 MiB
	maxBinaryBytes    = 64 << 20 // 64 MiB
	maxStderrBytes    = 16 << 10 // 16 KiB
)

// Runner downloads, verifies, and executes the vycheck binary in a zero-trace stage directory.
// At most one run can be active per Runner instance.
type Runner struct {
	// BaseURL overrides the release download directory (default DefaultBaseURL or $VYNEL_VYCHECK_BASE_URL).
	BaseURL string
	// HTTPClient is used for downloading checksums.txt and the release tarball.
	HTTPClient *http.Client
	// TimeoutOverride, if positive, overrides TimeoutForMode (used in tests).
	TimeoutOverride time.Duration
	// GOOS and GOARCH override runtime.GOOS / runtime.GOARCH (used in tests).
	GOOS   string
	GOARCH string
	// StageDirs overrides the candidate directories searched for an executable temp mount.
	StageDirs []string

	mu     sync.Mutex
	active bool
	runID  string
	cancel context.CancelFunc
	last   *Status
}

// NewRunner creates a Runner with default settings.
func NewRunner() *Runner {
	return &Runner{}
}

// Status returns a deep copy of the latest status, or nil if no run has started.
func (r *Runner) Status() *Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		return nil
	}
	cp := *r.last
	if len(r.last.Report) > 0 {
		cp.Report = append(json.RawMessage(nil), r.last.Report...)
	}
	return &cp
}

// Start launches a new vycheck run in the background and reports state transitions to onChange.
func (r *Runner) Start(req Request, onChange func(Status)) error {
	norm, err := NormalizeRequest(req)
	if err != nil {
		return err
	}

	r.mu.Lock()
	if r.active {
		r.mu.Unlock()
		return ErrAlreadyRunning
	}
	timeout := TimeoutForMode(norm.Mode)
	if r.TimeoutOverride > 0 {
		timeout = r.TimeoutOverride
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	startedAt := time.Now().Unix()
	initStatus := Status{
		RunID:     norm.RunID,
		State:     StateDownloading,
		Stage:     "checksums",
		StartedAt: startedAt,
	}
	r.active = true
	r.runID = norm.RunID
	r.cancel = cancel
	r.last = cloneStatus(initStatus)
	r.mu.Unlock()

	emit := func(st Status) {
		r.mu.Lock()
		if r.runID == norm.RunID {
			r.last = cloneStatus(st)
		}
		r.mu.Unlock()
		if onChange != nil {
			onChange(st)
		}
	}

	emit(initStatus)

	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			if r.runID == norm.RunID {
				r.active = false
				r.cancel = nil
			}
			r.mu.Unlock()
		}()
		final := r.execute(ctx, norm, startedAt, timeout, emit)
		emit(final)
	}()

	return nil
}

// Cancel stops the active vycheck run if one matches runID (or any active run when runID is empty).
func (r *Runner) Cancel(runID string) bool {
	r.mu.Lock()
	if !r.active || (runID != "" && r.runID != runID) {
		r.mu.Unlock()
		return false
	}
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

func (r *Runner) baseURL() string {
	if u := strings.TrimSpace(r.BaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	if u := strings.TrimSpace(os.Getenv("VYNEL_VYCHECK_BASE_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return DefaultBaseURL
}

func (r *Runner) httpClient() *http.Client {
	if r.HTTPClient != nil {
		return r.HTTPClient
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (r *Runner) assetName() (string, error) {
	goos := r.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := r.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if goos != "linux" {
		return "", fmt.Errorf("vycheck поддерживает только Linux (текущая ОС: %s)", goos)
	}
	switch goarch {
	case "amd64", "arm64":
		return fmt.Sprintf("vycheck_%s_%s.tar.gz", goos, goarch), nil
	default:
		return "", fmt.Errorf("неподдерживаемая архитектура для vycheck: %s (доступны amd64, arm64)", goarch)
	}
}

func (r *Runner) execute(ctx context.Context, req Request, startedAt int64, timeout time.Duration, emit func(Status)) Status {
	fail := func(err error) Status {
		st := Status{
			RunID:      req.RunID,
			State:      StateError,
			StartedAt:  startedAt,
			FinishedAt: time.Now().Unix(),
		}
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			st.State = StateCanceled
			st.Error = ""
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			st.Error = fmt.Sprintf("превышен таймаут проверки (%s)", formatTimeout(timeout))
		default:
			st.Error = err.Error()
		}
		return st
	}

	asset, err := r.assetName()
	if err != nil {
		return fail(err)
	}

	stageDir, err := r.makeStageDir()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	base := r.baseURL()
	sumsBody, err := r.downloadBytes(ctx, base+"/checksums.txt", maxChecksumsBytes)
	if err != nil {
		return fail(fmt.Errorf("не удалось скачать checksums.txt: %w", err))
	}
	expectedSHA, err := parseChecksum(sumsBody, asset)
	if err != nil {
		return fail(err)
	}

	emit(Status{
		RunID:     req.RunID,
		State:     StateDownloading,
		Stage:     "archive",
		StartedAt: startedAt,
	})

	archivePath := filepath.Join(stageDir, asset)
	actualSHA, err := r.downloadFileSHA256(ctx, base+"/"+asset, archivePath, maxArchiveBytes)
	if err != nil {
		return fail(fmt.Errorf("не удалось скачать %s: %w", asset, err))
	}
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return fail(fmt.Errorf("несовпадение SHA-256 для %s (ожидалось %s, получено %s)", asset, expectedSHA, actualSHA))
	}

	binPath := filepath.Join(stageDir, "vycheck")
	if err := extractVycheckBinary(archivePath, binPath); err != nil {
		return fail(fmt.Errorf("не удалось распаковать %s: %w", asset, err))
	}
	_ = os.Remove(archivePath)

	emit(Status{
		RunID:     req.RunID,
		State:     StateRunning,
		Stage:     req.Mode,
		StartedAt: startedAt,
	})

	args := buildArgs(req, stageDir)
	cmd := exec.CommandContext(ctx, binPath, args...) //nolint:gosec // binPath is SHA-256 verified binary extracted to private 0700 stageDir
	configureCmd(cmd)

	stdout := &limitedBuffer{max: MaxReportBytes}
	stderr := &limitedBuffer{max: maxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		return fail(runErr)
	}
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fail(fmt.Errorf("vycheck завершился с ошибкой: %s", msg))
		}
		return fail(fmt.Errorf("vycheck завершился с ошибкой: %w", runErr))
	}
	if stdout.overflow {
		return fail(fmt.Errorf("отчёт vycheck превысил лимит %d байт", MaxReportBytes))
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 || !json.Valid(raw) {
		return fail(errors.New("vycheck вернул некорректный JSON-отчёт"))
	}

	var meta struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(raw, &meta)

	return Status{
		RunID:          req.RunID,
		State:          StateDone,
		Stage:          req.Mode,
		StartedAt:      startedAt,
		FinishedAt:     time.Now().Unix(),
		VycheckVersion: meta.Version,
		Report:         append(json.RawMessage(nil), raw...),
	}
}

func buildArgs(req Request, stageDir string) []string {
	args := []string{
		"--self-unlink",
		"--stage-dir", stageDir,
		"--json",
		"--show-ip",
		"-m", req.Mode,
		"-l", req.Lang,
	}
	switch req.Family {
	case FamilyV4:
		args = append(args, "-4")
	case FamilyV6:
		args = append(args, "-6")
	}
	if req.ExpectCountry != "" {
		args = append(args, "--expect-country", req.ExpectCountry)
	}
	return args
}

func (r *Runner) makeStageDir() (string, error) {
	candidates := r.StageDirs
	if len(candidates) == 0 {
		candidates = []string{"/dev/shm", os.TempDir(), "/tmp", "/var/tmp"}
	}
	seen := make(map[string]bool, len(candidates))
	for _, base := range candidates {
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		fi, err := os.Stat(base)
		if err != nil || !fi.IsDir() {
			continue
		}
		if isNoExecDir(base) {
			continue
		}
		dir, err := os.MkdirTemp(base, ".vycheck-*")
		if err != nil {
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			continue
		}
		return dir, nil
	}
	return "", errors.New("не удалось создать временный каталог с правом запуска (проверьте noexec на /dev/shm и /tmp)")
}

func (r *Runner) downloadBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "vynel-vycheck")
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("ответ превышает лимит %d байт", limit)
	}
	return data, nil
}

func (r *Runner) downloadFileSHA256(ctx context.Context, url, dst string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "vynel-vycheck")
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	closeErr := f.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > limit {
		return "", fmt.Errorf("архив превышает лимит %d байт", limit)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func parseChecksum(body []byte, asset string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == asset {
			sum := strings.ToLower(fields[0])
			if len(sum) != 64 {
				return "", fmt.Errorf("некорректная контрольная сумма для %s", asset)
			}
			if _, err := hex.DecodeString(sum); err != nil {
				return "", fmt.Errorf("некорректная контрольная сумма для %s", asset)
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("контрольная сумма для %s не найдена в checksums.txt", asset)
}

func extractVycheckBinary(archivePath, dstPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.Contains(clean, "..") || path.Base(clean) != "vycheck" {
			continue
		}
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxBinaryBytes+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxBinaryBytes {
			return fmt.Errorf("бинарник vycheck превышает лимит %d байт", maxBinaryBytes)
		}
		return nil
	}
	return errors.New("в архиве отсутствует исполняемый файл vycheck")
}

func formatTimeout(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d мин", int(d/time.Minute))
	}
	return d.Round(time.Second).String()
}

func cloneStatus(st Status) *Status {
	cp := st
	if len(st.Report) > 0 {
		cp.Report = append(json.RawMessage(nil), st.Report...)
	}
	return &cp
}

type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem <= 0 {
		b.overflow = true
		return len(p), nil
	}
	if len(p) > rem {
		b.overflow = true
		_, _ = b.buf.Write(p[:rem])
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }
