package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/migratetoken"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

// MigrateHeader marks responses produced by vynel's migration endpoints so the client can tell
// a genuine rejection (401/403 from the source panel) apart from a wrong host after DNS cutover.
const MigrateHeader = "X-Vynel-Migrate"

// HandoffVersion requires a receiver that stays idle until its own confirmation.
const HandoffVersion = "2"

// HasRealCerts reports whether dataDir holds at least one real (non-placeholder) TLS certificate.
func HasRealCerts(dataDir string) bool {
	if dataDir == "" {
		return false
	}
	_, ok, err := collectCertFiles(dataDir)
	return err == nil && ok
}

// PullOptions configures PullMigration.
type PullOptions struct {
	OutPath    string       // destination archive path (written atomically via temp file + rename)
	URL        string       // optional override of token.URL (for reverse proxies or custom domains)
	SourceIP   string       // optional explicit IP of the source panel (overrides token.IP)
	HTTPClient *http.Client // optional custom HTTP client (tests)
}

// PullResult summarizes a downloaded migration archive.
type PullResult struct {
	Path   string
	Bytes  int64
	UsedIP string // non-empty when the pull connected via direct IP fallback
	Meta   *Meta
}

// CommitOptions configures CommitMigration.
type CommitOptions struct {
	Destination *store.Store
	NewIP       string       // public IP of the target server (recorded in source audit log)
	GatewayAddr string       // public host:port of the target panel gateway (auto-switches external nodes)
	URL         string       // optional override of token.URL
	SourceIP    string       // optional explicit IP of the source panel
	HTTPClient  *http.Client // optional custom HTTP client (tests)
}

// CommitResult is returned by the source panel when handoff completes.
type CommitResult struct {
	Snapshot      string   `json:"snapshot"`
	Recipient     string   `json:"recipient"`
	OK            bool     `json:"ok"`
	BotPaused     bool     `json:"botPaused"`
	NodesSwitched int      `json:"nodesSwitched,omitempty"`
	NodesFailed   []string `json:"nodesFailed,omitempty"`
	UsedIP        string   `json:"-"`
}

// PullMigration downloads a one-time migration archive from the source panel into opts.OutPath.
// If DNS already moved to the target host and token.IP is present, it automatically retries
// directly against that IP while keeping TLS SNI and the Host header intact.
func PullMigration(ctx context.Context, tok migratetoken.Token, opts PullOptions) (*PullResult, error) {
	if strings.TrimSpace(opts.OutPath) == "" {
		return nil, errors.New("output path is required")
	}
	baseURL := strings.TrimSpace(opts.URL)
	if baseURL == "" {
		baseURL = tok.URL
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/migrate/pull"
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid migration URL %q", baseURL)
	}

	attempts := migrationDialTargets(opts.SourceIP, tok.IP)
	var lastErr error
	for i, dialIP := range attempts {
		res, retryable, err := pullOnce(ctx, u, tok, opts, dialIP)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !retryable || i == len(attempts)-1 {
			break
		}
	}
	return nil, lastErr
}

// CommitMigration notifies the source panel that the new panel is up, consuming the one-time
// token, pausing the source panel's Telegram bot, and optionally switching connected external
// nodes to the target panel's gateway address.
func CommitMigration(ctx context.Context, tok migratetoken.Token, opts CommitOptions) (*CommitResult, error) {
	baseURL := strings.TrimSpace(opts.URL)
	if baseURL == "" {
		baseURL = tok.URL
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/migrate/commit"
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid migration URL %q", baseURL)
	}

	if opts.Destination == nil {
		return nil, errors.New("restored migration database required")
	}
	snapshot, recipient, phase, err := store.Handoff(ctx, opts.Destination.DB)
	if err != nil {
		return nil, err
	}
	if (phase != "standby" && phase != "active") || recipient == "" {
		return nil, errors.New("no migration to confirm in this data directory")
	}
	reqBody := map[string]string{"newIp": strings.TrimSpace(opts.NewIP), "snapshot": snapshot, "recipient": recipient}
	if gw := strings.TrimSpace(opts.GatewayAddr); gw != "" {
		reqBody["gatewayAddr"] = gw
	}
	body, _ := json.Marshal(reqBody)
	attempts := migrationDialTargets(opts.SourceIP, tok.IP)
	var lastErr error
	for i, dialIP := range attempts {
		res, retryable, err := commitOnce(ctx, u, tok, opts.HTTPClient, body, dialIP)
		if err == nil {
			if !res.OK || res.Snapshot != snapshot || res.Recipient != recipient {
				return nil, errors.New("source did not confirm this migration")
			}
			if err := opts.Destination.Tx(ctx, func(q store.DBTX) error {
				id, dest, current, err := store.Handoff(ctx, q)
				if err != nil {
					return err
				}
				if id != snapshot || dest != recipient || (current != "standby" && current != "active") {
					return errors.New("restored database changed during migration")
				}
				if current == "active" {
					return nil
				}
				if err := store.ClearHandoff(ctx, q); err != nil {
					return err
				}
				_, err = q.ExecContext(ctx, `INSERT INTO migration_handoff(id,snapshot,recipient,phase) VALUES(1,?,?,'active')`, snapshot, recipient)
				return err
			}); err != nil {
				return nil, err
			}
			return res, nil
		}
		lastErr = err
		if !retryable || i == len(attempts)-1 {
			break
		}
	}
	return nil, lastErr
}

func migrationDialTargets(explicitIP, tokenIP string) []string {
	explicitIP = strings.TrimSpace(explicitIP)
	tokenIP = strings.TrimSpace(tokenIP)
	if explicitIP != "" {
		return []string{explicitIP}
	}
	if tokenIP != "" {
		return []string{"", tokenIP}
	}
	return []string{""}
}

func migrationHTTPClient(u *url.URL, certSHA256, dialIP string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if dialIP != "" {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				if u.Scheme == "http" {
					port = "80"
				} else {
					port = "443"
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(dialIP, port))
		}
	} else {
		tr.DialContext = dialer.DialContext
	}
	if u.Scheme == "https" {
		tr.TLSClientConfig = migrationTLSConfig(u.Hostname(), certSHA256)
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

// migrationTLSConfig verifies the server certificate against system roots by default. When a
// pinned leaf SHA-256 fingerprint is present in the token, a certificate that fails system root
// verification (for example self-signed or private CA) is accepted only if its leaf SHA-256
// matches the pinned digest exactly.
func migrationTLSConfig(serverName, certSHA256 string) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
	}
	if certSHA256 == "" {
		return cfg
	}
	wantFP := strings.ToLower(strings.TrimSpace(certSHA256))
	cfg.InsecureSkipVerify = true // replaced by VerifyConnection below (system CA or exact leaf pin)
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("server presented no TLS certificate")
		}
		leaf := cs.PeerCertificates[0]
		intermediates := x509.NewCertPool()
		for _, ic := range cs.PeerCertificates[1:] {
			intermediates.AddCert(ic)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{
			DNSName:       serverName,
			Intermediates: intermediates,
		}); err == nil {
			return nil
		}
		sum := sha256.Sum256(leaf.Raw)
		if hex.EncodeToString(sum[:]) == wantFP {
			return nil
		}
		return errors.New("TLS certificate does not match system CA or pinned migration fingerprint")
	}
	return cfg
}

func pullOnce(ctx context.Context, u *url.URL, tok migratetoken.Token, opts PullOptions, dialIP string) (*PullResult, bool, error) {
	client := opts.HTTPClient
	if client == nil {
		client = migrationHTTPClient(u, tok.CertSHA256, dialIP, 15*time.Minute)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Secret)
	req.Header.Set(MigrateHeader, HandoffVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("connect to source panel: %w", err)
	}
	defer resp.Body.Close()

	fromVynel := resp.Header.Get(MigrateHeader) == HandoffVersion
	if resp.StatusCode != http.StatusOK {
		msg := readErrorSnippet(resp.Body)
		err := fmt.Errorf("source panel returned HTTP %d%s", resp.StatusCode, msg)
		// Retry on fallback IP when the response did not come from vynel's migrate handler
		// (for example, DNS already points to another server serving 404/502).
		return nil, !fromVynel, err
	}

	if !fromVynel {
		return nil, false, errors.New("source panel does not support coordinated migration, update it first")
	}
	dir := filepath.Dir(opts.OutPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	tmp, err := os.CreateTemp(dir, ".vynel-migrate-*")
	if err != nil {
		return nil, false, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxRestoreBytes+1))
	if err != nil {
		tmp.Close()
		return nil, false, fmt.Errorf("download migration snapshot: %w", err)
	}
	if n > maxRestoreBytes {
		tmp.Close()
		return nil, false, fmt.Errorf("migration snapshot exceeds the %d MiB safety limit", maxRestoreBytes>>20)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, false, err
	}
	if err := tmp.Close(); err != nil {
		return nil, false, err
	}
	meta, err := InspectFile(tmpName, "")
	if err != nil {
		return nil, false, fmt.Errorf("downloaded file is not a valid vynel backup: %w", err)
	}
	if err := os.Rename(tmpName, opts.OutPath); err != nil {
		return nil, false, err
	}
	cleanup = false
	return &PullResult{Path: opts.OutPath, Bytes: n, UsedIP: dialIP, Meta: meta}, false, nil
}

func commitOnce(ctx context.Context, u *url.URL, tok migratetoken.Token, customClient *http.Client, body []byte, dialIP string) (*CommitResult, bool, error) {
	client := customClient
	if client == nil {
		client = migrationHTTPClient(u, tok.CertSHA256, dialIP, 30*time.Second)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Secret)
	req.Header.Set(MigrateHeader, HandoffVersion)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("connect to source panel: %w", err)
	}
	defer resp.Body.Close()

	fromVynel := resp.Header.Get(MigrateHeader) == HandoffVersion
	if resp.StatusCode != http.StatusOK {
		msg := readErrorSnippet(resp.Body)
		return nil, !fromVynel, fmt.Errorf("source panel commit returned HTTP %d%s", resp.StatusCode, msg)
	}
	if !fromVynel {
		return nil, false, errors.New("source panel does not support coordinated migration")
	}
	var out CommitResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return nil, false, fmt.Errorf("decode commit response: %w", err)
	}
	out.UsedIP = dialIP
	return &out, false, nil
}

func readErrorSnippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 1024))
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &payload) == nil && strings.TrimSpace(payload.Error) != "" {
		return ": " + strings.TrimSpace(payload.Error)
	}
	s := strings.TrimSpace(string(b))
	if s == "" || strings.HasPrefix(s, "<") {
		return ""
	}
	if len(s) > 160 {
		s = s[:160]
	}
	return ": " + s
}
