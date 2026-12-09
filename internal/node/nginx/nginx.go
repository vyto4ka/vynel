// Package nginx supervises the node's nginx: decoy sites, the self-steal target behind
// Reality, the SNI router on a shared port, TLS for XHTTP origins and the panel's own sites
// (docs/ARCHITECTURE.md §4.4). Certificates come from package certs.
package nginx

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vyto4ka/vynel/internal/certs"
	"github.com/vyto4ka/vynel/internal/decoy"
	"github.com/vyto4ka/vynel/internal/nginxconf"
)

// DefaultBin is where Debian and Ubuntu install nginx.
const DefaultBin = "/usr/sbin/nginx"

// Manager runs nginx as a child process (its own instance, not the system nginx.service).
type Manager struct {
	Bin     string // path to nginx; "" = DefaultBin
	DataDir string // config and certificates (root only)
	WWWDir  string // what nginx workers read and write: decoys, ACME webroot, temp files
	User    string // worker user; "" = www-data if it exists, else nobody
	Log     *slog.Logger
	// OnCerts is called after certificates were renewed (Xray may use them too).
	OnCerts func()
	// CaddyStorage is the storage of the Caddy this node ran before: its certificates are
	// imported instead of asking Let's Encrypt again.
	CaddyStorage string
	// DecoySeed makes installed built-in decoys unique per install; "" loads/creates DataDir/decoy.seed.
	DecoySeed string

	Certs *certs.Manager

	mu       sync.Mutex
	running  atomic.Bool
	cmd      *exec.Cmd
	done     chan struct{}
	binStamp string // size:mtime:ino of m.bin() when m.cmd started
	current  string // config as received (before Finalize)
	stopping bool
	closed   bool
	local    *nginxconf.Local
	noStream string // why the stream module is unavailable ("" = it is there)
}

func (m *Manager) bin() string {
	if m.Bin == "" {
		return DefaultBin
	}
	return m.Bin
}

func fileStamp(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d", fi.Size(), fi.ModTime().UnixNano(), fileInode(fi))
}

// Available reports whether the nginx binary exists.
func (m *Manager) Available() bool {
	_, err := os.Stat(m.bin())
	return err == nil
}

// Version returns the nginx version ("1.24.0"), or "" if unavailable.
func (m *Manager) Version(ctx context.Context) string {
	if !m.Available() {
		return ""
	}
	out, _ := exec.CommandContext(ctx, m.bin(), "-v").CombinedOutput()
	if _, v, ok := strings.Cut(strings.TrimSpace(string(out)), "nginx/"); ok {
		return strings.Fields(v)[0]
	}
	return ""
}

// Init prepares the directories and the certificate manager; Apply calls it.
func (m *Manager) Init() error {
	if m.Log == nil {
		m.Log = slog.Default()
	}
	if m.WWWDir == "" {
		m.WWWDir = filepath.Join(m.DataDir, "www")
	}
	if m.Certs == nil {
		m.Certs = &certs.Manager{Dir: filepath.Join(m.DataDir, "tls"), Log: m.Log}
	}
	m.Certs.Webroot = m.acmeDir()
	for _, d := range []string{filepath.Join(m.DataDir, "nginx"), m.Certs.Dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	for _, d := range []string{m.WWWDir, m.decoyDir(), m.acmeDir(), m.runDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o755)
	}
	// Earlier versions kept these in the run dir; Remove takes away a planted symlink itself,
	// never what it points to.
	_ = os.Remove(filepath.Join(m.runDir(), "nginx.pid"))
	_ = os.Remove(filepath.Join(m.runDir(), "error.log"))
	return nil
}

func (m *Manager) confPath() string { return filepath.Join(m.DataDir, "nginx", "nginx.conf") }
func (m *Manager) decoyDir() string { return filepath.Join(m.WWWDir, "decoy") }
func (m *Manager) acmeDir() string  { return filepath.Join(m.WWWDir, "acme") }
func (m *Manager) runDir() string   { return filepath.Join(m.WWWDir, "run") }

// stateDir holds the pid file and the error log. The master runs as root and opens them on
// every start and reload, so they live where only root can write: in the workers' run dir a
// symlink planted by a compromised worker would make root write anywhere (CVE-2016-1247).
func (m *Manager) stateDir() string { return filepath.Join(m.DataDir, "nginx") }

// DecoyDir is where decoy sites are installed (Hysteria2 masquerade uses them too).
func (m *Manager) DecoyDir() string {
	if m.WWWDir == "" {
		return filepath.Join(m.DataDir, "www", "decoy")
	}
	return m.decoyDir()
}

// Running reports whether nginx runs a config.
func (m *Manager) Running() bool {
	return m.running.Load()
}

// Apply makes nginx run conf (as built by nginxconf.Build). An empty conf stops nginx. A
// running nginx is reloaded without dropping connections; a config nginx rejects leaves the
// old one running and returns the error.
func (m *Manager) Apply(ctx context.Context, conf string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("nginx manager closed")
	}
	if conf == "" {
		m.stopLocked()
		m.current = ""
		return nil
	}
	upgraded := m.cmd != nil && m.binStamp != "" && fileStamp(m.bin()) != m.binStamp
	if upgraded {
		m.local = nil
	}
	if m.cmd != nil && !upgraded && conf == m.current {
		return nil
	}
	if !m.Available() {
		return fmt.Errorf("nginx is required by this node's config but not installed at %q (apt install nginx libnginx-mod-stream)", m.bin())
	}
	if err := m.Init(); err != nil {
		return err
	}
	if err := m.installDecoys(); err != nil {
		return err
	}
	domains := nginxconf.CertDomains(conf)
	if _, err := m.Certs.Ensure(domains); err != nil {
		return err
	}
	if m.CaddyStorage != "" {
		if got := m.ImportCaddy(m.CaddyStorage, domains); len(got) > 0 {
			m.Log.Info("certificates imported from Caddy", "domains", got)
		}
	}
	final, err := m.finalize(ctx, conf)
	if err != nil {
		return err
	}
	path := m.confPath()
	if err := os.WriteFile(path+".new", []byte(final), 0o600); err != nil {
		return err
	}
	if err := m.test(ctx, path+".new"); err != nil {
		return err
	}
	// What nginx runs now (or last ran): nginx -t cannot see everything (a port taken by another
	// program), so a config can still fail at reload or start. The file on disk must then go
	// back to the one that works, or the next restart or reboot starts from the broken one.
	prev, _ := os.ReadFile(path)
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	restore := func() {
		if prev == nil {
			return
		}
		if err := writeAtomic(path, prev); err != nil {
			m.Log.Error("cannot put the previous nginx config back", "err", err)
		}
	}
	streamChanged := strings.Contains(conf, "\nstream {") != strings.Contains(m.current, "\nstream {")
	portsDropped := publicPortsDropped(m.current, conf)
	if m.cmd != nil && (upgraded || streamChanged || portsDropped) {
		switch {
		case upgraded:
			m.Log.Info("nginx binary changed on disk, restarting to load updated binary")
		case streamChanged:
			m.Log.Info("nginx stream router changed, restarting to apply listeners cleanly")
		default:
			m.Log.Info("nginx public listeners changed, restarting to release ports cleanly")
		}
		m.stopLocked()
		if m.closed {
			return errors.New("nginx manager closed")
		}
	}
	if m.cmd != nil {
		if err := m.reloadLocked(); err != nil {
			restore() // nginx kept the previous config in memory; the file matches it again
			return err
		}
	} else if err := m.startLocked(); err != nil {
		if prev == nil {
			return err
		}
		restore()
		if serr := m.startLocked(); serr != nil {
			return fmt.Errorf("%w; the previous config does not start either: %w", err, serr)
		}
		m.current = m.lastSource()
		m.Log.Warn("new nginx config did not start, running the previous one", "err", err)
		return fmt.Errorf("%w (nginx runs the previous config)", err)
	}
	m.current = conf
	if err := writeAtomic(path+".src", []byte(conf)); err != nil {
		m.Log.Warn("cannot save the nginx config source", "err", err)
	}
	return nil
}

// lastSource is the config (as the panel sent it) that the file on disk was built from.
func (m *Manager) lastSource() string {
	if b, err := os.ReadFile(m.confPath() + ".src"); err == nil && len(b) > 0 {
		return string(b)
	}
	return "# the previous config\n" // never equal to a real one: the next Apply rebuilds
}

func publicPortsDropped(oldConf, newConf string) bool {
	if oldConf == "" {
		return false
	}
	next := map[nginxconf.Listener]bool{}
	for _, l := range nginxconf.PublicListeners(newConf) {
		next[l] = true
	}
	for _, l := range nginxconf.PublicListeners(oldConf) {
		if !next[l] {
			return true
		}
	}
	return false
}

func writeAtomic(path string, b []byte) error {
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (m *Manager) finalize(ctx context.Context, conf string) (string, error) {
	stream := strings.Contains(conf, "\nstream {")
	// Without the stream module, look again: it may have been installed since.
	if m.local == nil || (stream && m.noStream != "") {
		l, err := m.detect(ctx)
		if err != nil {
			return "", err
		}
		m.local = l
	}
	if stream && m.noStream != "" {
		// nginx would only say: unknown directive "stream".
		return "", fmt.Errorf("SNI routing on a shared port needs the nginx stream module: %s", m.noStream)
	}
	l := *m.local
	l.Run, l.State, l.Certs, l.Decoy, l.ACME = m.runDir(), m.stateDir(), m.Certs.Dir, m.decoyDir(), m.acmeDir()
	if !l.RejectHandshake {
		var err error
		if l.DummyCert, l.DummyKey, err = m.Certs.Dummy(); err != nil {
			return "", err
		}
	}
	if !stream {
		l.Modules = nil
	}
	return nginxconf.Finalize(conf, l), nil
}

var (
	modulesPathRe  = regexp.MustCompile(`--modules-path=(\S+)`)
	staticStreamRe = regexp.MustCompile(`--with-stream(\s|$)`)
)

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// detect finds the stream module, the worker user, IPv6 support and NGINX2Root patch status.
func (m *Manager) detect(ctx context.Context) (*nginxconf.Local, error) {
	out, err := exec.CommandContext(ctx, m.bin(), "-V").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("nginx -V: %w", err)
	}
	l := &nginxconf.Local{}
	m.noStream = ""
	vOutBytes, _ := exec.CommandContext(ctx, m.bin(), "-v").CombinedOutput()
	vOut := string(vOutBytes)
	if vOut == "" {
		vOut = string(out)
	}
	// ssl_reject_handshake appeared in nginx 1.19.4 (Ubuntu 22.04 and Debian 11 ship 1.18).
	if versionAtLeast(vOut, 1, 19, 4) {
		l.RejectHandshake = true
	}
	if !isNginx2RootPatched(ctx, m.bin(), vOut) {
		l.NoHTTP2 = true
		m.Log.Warn("nginx is not patched for CVE-2026-123007/CVE-2026-123633 (NGINX2Root); disabling HTTP/2 until nginx is upgraded", "version", strings.TrimSpace(vOut))
	} else if versionAtLeast(vOut, 1, 25, 1) {
		l.ModernHTTP2 = true
	}
	// The stream module is either built in (--with-stream) or a file in the modules dir. Do
	// not go by --with-stream=dynamic: Ubuntu 22.04 builds its modules in a separate pass and
	// its nginx -V does not mention stream at all.
	dir := "/usr/lib/nginx/modules"
	if mm := modulesPathRe.FindSubmatch(out); mm != nil {
		dir = string(mm[1])
	}
	mod := filepath.Join(dir, "ngx_stream_module.so")
	switch {
	case staticStreamRe.Match(out):
	case fileExists(mod):
		l.Modules = []string{mod}
	default:
		m.noStream = "no " + mod + ", install it: apt install libnginx-mod-stream"
		m.Log.Warn("nginx stream module missing: apt install libnginx-mod-stream", "path", mod)
	}
	l.User = m.User
	if l.User == "" {
		switch {
		case os.Getuid() != 0:
		case lookup("www-data"):
			l.User = "www-data"
		default:
			l.User = "nobody nogroup"
		}
	}
	if ln, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		_ = ln.Close()
		l.IPv6 = true
	}
	if l.User != "" {
		// Workers write temp files (proxy buffers, request bodies) into the run dir.
		if u, err := user.Lookup(strings.Fields(l.User)[0]); err == nil {
			uid, _ := strconv.Atoi(u.Uid)
			gid, _ := strconv.Atoi(u.Gid)
			_ = os.Chown(m.runDir(), uid, gid)
		}
	}
	return l, nil
}

var nginxVersionRe = regexp.MustCompile(`nginx/(\d+)\.(\d+)\.(\d+)`)

func parseNginxVersion(out string) (int, int, int, bool) {
	m := nginxVersionRe.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, 0, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return maj, min, pat, true
}

func versionAtLeast(out string, major, minor, patch int) bool {
	maj, min, pat, ok := parseNginxVersion(out)
	if !ok {
		return false
	}
	v := [3]int{maj, min, pat}
	want := [3]int{major, minor, patch}
	for i := range v {
		if v[i] != want[i] {
			return v[i] > want[i]
		}
	}
	return true
}

func upstreamNginx2RootPatched(vOut string) bool {
	maj, min, pat, ok := parseNginxVersion(vOut)
	if !ok {
		return false
	}
	// Upstream fixed NGINX2Root in stable 1.30.7 and mainline 1.31.9 (1.31.0..1.31.8 are unpatched).
	if maj == 1 && min == 30 && pat >= 7 {
		return true
	}
	return versionAtLeast(vOut, 1, 31, 9)
}

var ubuntuUSN9159 = []struct {
	prefix string
	minVer string
}{
	{prefix: "1.18.0-0ubuntu1.", minVer: "1.18.0-0ubuntu1.7+esm5"},
	{prefix: "1.18.0-6ubuntu14.", minVer: "1.18.0-6ubuntu14.23"},
	{prefix: "1.24.0-2ubuntu7.", minVer: "1.24.0-2ubuntu7.20"},
	{prefix: "1.28.3-2ubuntu1.", minVer: "1.28.3-2ubuntu1.13"},
	{prefix: "1.30.4-7ubuntu1.", minVer: "1.30.4-7ubuntu1.2"},
}

func ubuntuVersionPatched(ctx context.Context, pkgVer string) bool {
	pkgVer = strings.TrimSpace(pkgVer)
	if pkgVer == "" {
		return false
	}
	for _, u := range ubuntuUSN9159 {
		if strings.HasPrefix(pkgVer, u.prefix) {
			return exec.CommandContext(ctx, "dpkg", "--compare-versions", pkgVer, "ge", u.minVer).Run() == nil
		}
	}
	return false
}

func changelogHasCVE(paths []string, cve string) bool {
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(gz, 2<<20))
		_ = gz.Close()
		_ = f.Close()
		if strings.Contains(string(b), cve) {
			return true
		}
	}
	return false
}

var systemChangelogs = []string{
	"/usr/share/doc/nginx/changelog.Debian.gz",
	"/usr/share/doc/nginx-common/changelog.Debian.gz",
	"/usr/share/doc/nginx-core/changelog.Debian.gz",
	"/usr/share/doc/nginx-full/changelog.Debian.gz",
	"/usr/share/doc/nginx-light/changelog.Debian.gz",
	"/usr/share/doc/nginx-extras/changelog.Debian.gz",
}

func isNginx2RootPatched(ctx context.Context, bin, vOut string) bool {
	if upstreamNginx2RootPatched(vOut) {
		return true
	}
	if filepath.Clean(bin) != DefaultBin {
		return false
	}
	if changelogHasCVE(systemChangelogs, "CVE-2026-123007") {
		return true
	}
	for _, pkg := range []string{"nginx-core", "nginx", "nginx-common", "nginx-full", "nginx-light", "nginx-extras"} {
		out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Version}", pkg).Output()
		if err == nil && ubuntuVersionPatched(ctx, string(out)) {
			return true
		}
	}
	return false
}

func lookup(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}

func (m *Manager) test(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, m.bin(), "-t", "-q", "-p", m.runDir(), "-c", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx rejected the config: %s", lastLines(string(out), 4))
	}
	return nil
}

func (m *Manager) startLocked() error {
	errLog := filepath.Join(m.stateDir(), "error.log")
	stamp := fileStamp(m.bin())
	cmd := exec.Command(m.bin(), "-p", m.runDir(), "-c", m.confPath(), "-g", "daemon off;")
	tail := &lineLog{log: m.Log}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.SysProcAttr = processGroup()
	off := fileSize(errLog)
	pidFile := filepath.Join(m.stateDir(), "nginx.pid")
	_ = os.Remove(pidFile)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start nginx: %w", err)
	}
	done := make(chan struct{})
	m.cmd, m.done, m.binStamp, m.stopping = cmd, done, stamp, false
	m.running.Store(true)
	go m.wait(cmd, done)
	// nginx writes its pid file once every listener is bound; a busy port makes it retry for a
	// few seconds and exit.
	want := strconv.Itoa(cmd.Process.Pid)
	deadline := time.After(15 * time.Second)
	for {
		select {
		case <-done:
			return fmt.Errorf("nginx exited: %s", lastLines(tail.String()+"\n"+readFrom(errLog, off), 4))
		case <-deadline:
			return fmt.Errorf("nginx did not start in 15s: %s", lastLines(tail.String()+"\n"+readFrom(errLog, off), 4))
		case <-time.After(50 * time.Millisecond):
		}
		if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) == want {
			m.Log.Info("nginx started", "pid", cmd.Process.Pid)
			return nil
		}
	}
}

// reloadLocked sends SIGHUP: the master re-reads the config (already tested) and replaces the
// workers gracefully. Problems nginx finds only now (a port in use) go to the error log.
func (m *Manager) reloadLocked() error {
	errLog := filepath.Join(m.stateDir(), "error.log")
	off := fileSize(errLog)
	if err := m.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		return fmt.Errorf("reload nginx: %w", err)
	}
	time.Sleep(500 * time.Millisecond)
	for _, line := range strings.Split(readFrom(errLog, off), "\n") {
		if strings.Contains(line, "[emerg]") {
			return fmt.Errorf("nginx kept the old config: %s", strings.TrimSpace(line))
		}
	}
	return nil
}

// Reload re-reads the config, e.g. after certificates changed. If the nginx binary on disk was
// upgraded since the running master started, Reload re-finalizes and restarts into the new binary.
func (m *Manager) Reload() error {
	m.mu.Lock()
	if m.cmd == nil {
		m.mu.Unlock()
		return nil
	}
	if m.binStamp != "" && fileStamp(m.bin()) != m.binStamp && m.current != "" {
		conf := m.current
		m.mu.Unlock()
		return m.Apply(context.Background(), conf)
	}
	defer m.mu.Unlock()
	return m.reloadLocked()
}

// Restart stops nginx and starts it again with its config (admin action).
func (m *Manager) Restart() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("nginx manager closed")
	}
	if m.current == "" {
		return errors.New("this node's config does not use nginx")
	}
	m.stopLocked()
	return m.startLocked()
}

// Close stops nginx.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.stopLocked()
}

func (m *Manager) wait(cmd *exec.Cmd, done chan struct{}) {
	err := cmd.Wait()
	close(done)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd != cmd {
		return
	}
	m.cmd = nil
	m.running.Store(false)
	m.binStamp = ""
	if m.stopping || m.closed || m.current == "" {
		return
	}
	m.Log.Warn("nginx exited unexpectedly, restarting in 2s", "err", err)
	go func() {
		time.Sleep(2 * time.Second)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.cmd == nil && !m.closed && m.current != "" {
			if err := m.startLocked(); err != nil {
				m.Log.Error("nginx restart failed", "err", err)
			}
		}
	}()
}

func (m *Manager) stopLocked() {
	if m.cmd == nil {
		return
	}
	cmd, done := m.cmd, m.done
	m.stopping = true
	_ = cmd.Process.Signal(syscall.SIGTERM) // fast shutdown: upstream services are already stopping
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		killGroup(cmd.Process.Pid)
		<-done
	}
	m.mu.Lock()
	if m.cmd == cmd {
		m.cmd = nil
		m.running.Store(false)
		m.binStamp = ""
	}
}

func (m *Manager) installDecoys() error {
	seed := m.DecoySeed
	if seed == "" {
		seed = decoy.LoadOrCreateSeed(filepath.Join(m.DataDir, "decoy.seed"))
	}
	for _, name := range decoy.Names() {
		if _, err := decoy.InstallWithSeed(m.decoyDir(), name, seed); err != nil {
			return err
		}
	}
	return nil
}

// RenewCerts issues the certificates the running config needs and reloads nginx when any
// changed. Called periodically by the agent.
func (m *Manager) RenewCerts(ctx context.Context) error {
	m.mu.Lock()
	conf := m.current
	running := m.cmd != nil
	m.mu.Unlock()
	if conf == "" || !running {
		return nil
	}
	email, issuer := nginxconf.ACME(conf)
	done, err := m.Certs.Renew(ctx, nginxconf.CertDomains(conf), email, issuer)
	if len(done) > 0 {
		if rerr := m.Reload(); rerr != nil {
			err = errors.Join(err, rerr)
		}
		if m.OnCerts != nil {
			m.OnCerts()
		}
	}
	return err
}

// ForceRenewCerts immediately re-issues certificates for domain (or every certificate domain of
// the running nginx config when domain is empty) and reloads nginx gracefully via SIGHUP.
func (m *Manager) ForceRenewCerts(ctx context.Context, domain string) ([]string, error) {
	m.mu.Lock()
	conf := m.current
	running := m.cmd != nil
	m.mu.Unlock()
	if conf == "" || !running {
		return nil, errors.New("nginx is not running")
	}
	all := nginxconf.CertDomains(conf)
	if len(all) == 0 {
		return nil, errors.New("this server has no certificate domains in its nginx config")
	}
	target := all
	if domain = strings.ToLower(strings.TrimSpace(domain)); domain != "" {
		found := false
		for _, d := range all {
			if d == domain {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("domain %q is not served by this server's nginx config", domain)
		}
		target = []string{domain}
	}
	email, issuer := nginxconf.ACME(conf)
	done, err := m.Certs.ForceRenew(ctx, target, email, issuer)
	if len(done) > 0 {
		if rerr := m.Reload(); rerr != nil {
			err = errors.Join(err, rerr)
		}
		if m.OnCerts != nil {
			m.OnCerts()
		}
	}
	return done, err
}

// CertStatuses returns the status of every certificate domain in the current nginx config
// (plus any extra domains present in the certificate store).
func (m *Manager) CertStatuses() []certs.Status {
	if m == nil || m.Certs == nil {
		return nil
	}
	m.mu.Lock()
	conf := m.current
	m.mu.Unlock()
	seen := map[string]bool{}
	var domains []string
	for _, d := range nginxconf.CertDomains(conf) {
		if !seen[d] {
			seen[d] = true
			domains = append(domains, d)
		}
	}
	for _, d := range m.Certs.Domains() {
		if !seen[d] {
			seen[d] = true
			domains = append(domains, d)
		}
	}
	out := make([]certs.Status, 0, len(domains))
	for _, d := range domains {
		st, _ := m.Certs.Status(d)
		out = append(out, st)
	}
	return out
}

// ImportCaddy copies certificates Caddy already obtained (its storage dir) for the domains
// that only have placeholders, so moving to nginx does not ask Let's Encrypt again.
func (m *Manager) ImportCaddy(storage string, domains []string) []string {
	var out []string
	for _, d := range domains {
		matches, _ := filepath.Glob(filepath.Join(storage, "certificates", "*", d, d+".crt"))
		for _, crtPath := range matches {
			crt, err1 := os.ReadFile(crtPath)
			key, err2 := os.ReadFile(strings.TrimSuffix(crtPath, ".crt") + ".key")
			if err1 != nil || err2 != nil {
				continue
			}
			if ok, err := m.Certs.Import(d, crt, key); err == nil && ok {
				out = append(out, d)
				break
			}
		}
	}
	return out
}

// lineLog passes nginx's output to the log and keeps the last lines for error messages.
type lineLog struct {
	log  *slog.Logger
	mu   sync.Mutex
	buf  []string
	part []byte
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range p {
		if c != '\n' {
			l.part = append(l.part, c)
			continue
		}
		line := string(l.part)
		l.part = l.part[:0]
		l.log.Info(line, "src", "nginx")
		l.buf = append(l.buf, line)
		if len(l.buf) > 50 {
			l.buf = l.buf[len(l.buf)-50:]
		}
	}
	return len(p), nil
}

func (l *lineLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.buf, "\n")
}

func fileSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func readFrom(p string, off int64) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Seek(off, 0); err != nil {
		return ""
	}
	var b strings.Builder
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		b.WriteString(sc.Text())
		b.WriteByte('\n')
	}
	return b.String()
}

func lastLines(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// Check runs `nginx -t` on a config built by nginxconf, with placeholder certificates in a
// temporary directory (the panel checks profile templates this way).
func Check(ctx context.Context, bin, conf string) error {
	if conf == "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "vynel-nginx-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	m := &Manager{Bin: bin, DataDir: filepath.Join(dir, "data"), WWWDir: filepath.Join(dir, "www"), User: "nobody nogroup", Log: slog.New(slog.DiscardHandler)}
	if err := m.Init(); err != nil {
		return err
	}
	if _, err := m.Certs.Ensure(nginxconf.CertDomains(conf)); err != nil {
		return err
	}
	final, err := m.finalize(ctx, conf)
	if err != nil {
		return err
	}
	path := filepath.Join(m.DataDir, "nginx", "nginx.conf")
	if err := os.WriteFile(path, []byte(checkListens(final, dir)), 0o600); err != nil {
		return err
	}
	return m.test(ctx, path)
}

var checkListenRe = regexp.MustCompile(`(?m)^(\s*listen )(\S+?)([ ;].*)$`)

// checkListens moves every listener to a unix socket in dir: nginx -t binds them, and the
// ports may be privileged (an unprivileged checker) or the addresses another host's (a node's
// IP checked on the panel). The same address gets the same socket, so nginx still sees
// duplicate and conflicting listen options.
func checkListens(conf, dir string) string {
	socks := map[string]string{}
	return checkListenRe.ReplaceAllStringFunc(conf, func(line string) string {
		m := checkListenRe.FindStringSubmatch(line)
		sock, ok := socks[m[2]]
		if !ok {
			sock = filepath.Join(dir, fmt.Sprintf("l%d.sock", len(socks)))
			socks[m[2]] = sock
		}
		return m[1] + "unix:" + sock + strings.Replace(m[3], " reuseport", "", 1)
	})
}
