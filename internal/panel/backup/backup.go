// Package backup writes and restores the panel's data: a consistent snapshot of panel.db
// (users, nodes, keys, settings, statistics) plus the internal CA that nodes trust. With it a
// lost panel server is rebuilt and the nodes reconnect without being joined again.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// Meta describes a backup (meta.json inside the archive).
type Meta struct {
	Format    int    `json:"format"`
	CreatedAt int64  `json:"createdAt"`
	Version   string `json:"version"`
	Domain    string `json:"domain,omitempty"`
	Users     int    `json:"users"`
	Nodes     int    `json:"nodes"`
	Migration bool   `json:"migration,omitempty"`
}

// CreateOptions configures what goes into a backup archive.
type CreateOptions struct {
	// Migration strips external nodes, their telemetry and access rules, server-specific IP
	// bindings and the internal CA so the panel and its local node can move cleanly to a new IP.
	Migration bool
}

// SetupInfo holds the server and panel configuration read from a backup archive so the installer
// can recreate the installation 1-in-1 without asking the admin to re-enter settings.
type SetupInfo struct {
	Meta             Meta
	Mode             string // "aio" when the backup has a local node, else "panel"
	Domain           string // primary server domain (local node domain for aio, else panel/sub domain)
	SubDomain        string // subscription domain
	WebDomain        string // explicit panel domain (web.domain), if set
	GatewayListen    string // address the node gateway binds (gateway.listen)
	GatewayIPMissing bool   // a specific archived bind address is unavailable on this host
	Email            string // ACME email (caddy.email)
	NodeName         string // local node display name (aio)
	Country          string // local node 2-letter country code (aio)
	AdminLogin       string // web.login
	LoginMode        string // password | link | miniapp
	SessionPaths     bool   // random path per session in link mode
	SubPrefix        string // sub.prefix
	WebPath          string // web.path
	HasBot           bool   // Telegram bot token is configured
	RemoteNodes      int    // external (non-local) nodes in the backup
}

const format = 1

var errRestoreBusy = errors.New("another restore is in progress")

// Create writes a .tar.gz with meta.json, panel.db and ca/ to w. The database is copied with
// VACUUM INTO, which is consistent while the panel keeps running.
func Create(ctx context.Context, st *store.Store, dataDir, version string, w io.Writer) (*Meta, error) {
	return CreateWithOptions(ctx, st, dataDir, version, w, CreateOptions{})
}

// CreateWithOptions writes a backup archive configured by opts.
func CreateWithOptions(ctx context.Context, st *store.Store, dataDir, version string, w io.Writer, opts CreateOptions) (*Meta, error) {
	tmp, err := os.MkdirTemp(dataDir, ".backup-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	snap := filepath.Join(tmp, "panel.db")
	if _, err := st.DB.ExecContext(ctx, `VACUUM INTO ?`, snap); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if opts.Migration {
		if err := stripForMigration(ctx, snap); err != nil {
			return nil, fmt.Errorf("prepare migration snapshot: %w", err)
		}
	}
	meta, err := readSnapshotMeta(ctx, snap, version, opts.Migration)
	if err != nil {
		return nil, err
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	mj, _ := json.MarshalIndent(meta, "", "  ")
	if err := writeBytes(tw, "meta.json", mj); err != nil {
		return nil, err
	}
	if err := writeFile(tw, "panel.db", snap); err != nil {
		return nil, err
	}
	if !opts.Migration && dataDir != "" {
		caDir := filepath.Join(dataDir, "ca")
		err = filepath.WalkDir(caDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dataDir, path)
			return writeFile(tw, filepath.ToSlash(rel), path)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("ca: %w", err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return meta, gz.Close()
}

func openSnapshotDB(ctx context.Context, snap string) (*sql.DB, error) {
	dsn := store.SQLiteURI(snap) + "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(DELETE)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func stripForMigration(ctx context.Context, snap string) error {
	db, err := openSnapshotDB(ctx, snap)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmts := []string{
		`DELETE FROM group_access
		 WHERE (kind = 'node_inbound' AND ref_id IN (
		     SELECT id FROM node_inbounds WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)
		 )) OR (kind = 'node' AND ref_id IN (
		     SELECT id FROM nodes WHERE local = 0
		 ))`,
		`DELETE FROM node_metrics WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
		`DELETE FROM node_traffic_hourly WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
		`DELETE FROM node_iface_hourly WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
		`DELETE FROM user_ips WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
		`DELETE FROM update_runs`,
		`DELETE FROM settings
		 WHERE key LIKE 'node.inventory.%'
		    OR key IN ('bot.alert_state', 'gateway.addr', 'gateway.sni', 'web.address', 'sub.address')`,
		`UPDATE node_inbounds
		 SET listen_address_id = NULL, egress_address_id = NULL
		 WHERE node_id IN (SELECT id FROM nodes WHERE local = 1)`,
		`DELETE FROM node_addresses WHERE node_id IN (SELECT id FROM nodes WHERE local = 1)`,
		`UPDATE nodes
		 SET agent_version = '', xray_version = '', applied_hash = '', last_error = '', last_seen_at = NULL
		 WHERE local = 1`,
		`DELETE FROM nodes WHERE local = 0`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	return db.Close()
}

func readSnapshotMeta(ctx context.Context, snap, version string, migration bool) (*Meta, error) {
	db, err := openSnapshotDB(ctx, snap)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	meta := &Meta{Format: format, CreatedAt: time.Now().Unix(), Version: version, Migration: migration}
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&meta.Users)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM nodes`).Scan(&meta.Nodes)
	_ = db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='sub.domain'`).Scan(&meta.Domain)
	if meta.Domain == "" {
		_ = db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='web.domain'`).Scan(&meta.Domain)
	}
	if meta.Domain == "" {
		_ = db.QueryRowContext(ctx, `SELECT domain FROM nodes WHERE local=1 LIMIT 1`).Scan(&meta.Domain)
	}
	return meta, db.Close()
}

const (
	maxMetaBytes    = 1 << 20
	maxRestoreBytes = 4 << 30
)

func safeBackupHost(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
			if b.Len() >= 128 {
				break
			}
		}
	}
	return strings.Trim(b.String(), ".-_")
}

func copyLimited(dst io.Writer, src io.Reader, limit int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("backup archive exceeds the %d MiB safety limit", limit>>20)
	}
	return nil
}

// FileName is the archive name for a backup.
func FileName(m *Meta, loc *time.Location) string {
	name := "vynel-backup"
	if m != nil && m.Migration {
		name = "vynel-migration"
	}
	if m != nil {
		if dom := safeBackupHost(m.Domain); dom != "" {
			name += "-" + dom
		}
		return name + "-" + time.Unix(m.CreatedAt, 0).In(loc).Format("2006-01-02-1504") + ".tar.gz"
	}
	return name + ".tar.gz"
}

func writeBytes(tw *tar.Writer, name string, b []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: time.Now()}); err != nil {
		return err
	}
	_, err := tw.Write(b)
	return err
}

func writeFile(tw *tar.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), ModTime: st.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// Inspect reads meta.json of an archive.
func Inspect(r io.Reader) (*Meta, error) {
	var meta *Meta
	err := walk(r, func(name string, _ *tar.Header, body io.Reader) error {
		if name == "meta.json" {
			meta = &Meta{}
			return json.NewDecoder(io.LimitReader(body, maxMetaBytes)).Decode(meta)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, errors.New("not a vynel backup: meta.json is missing")
	}
	return meta, nil
}

func walk(r io.Reader, fn func(name string, h *tar.Header, body io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a .tar.gz: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			// tar can reach its end marker before gzip checks the trailer.
			_, err = io.Copy(io.Discard, gz)
			return err
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := fn(h.Name, h, tr); err != nil {
			return err
		}
	}
}

// Restore unpacks an archive into dataDir. The panel must be stopped. Existing panel.db and ca/
// are moved to dataDir/.before-restore-<time> instead of being deleted. It returns where they went.
// An encrypted backup needs its password (ErrPasswordNeeded without one).
func Restore(archive, dataDir, password string) (*Meta, string, error) {
	enc, err := IsEncrypted(archive)
	if err != nil {
		return nil, "", err
	}
	if enc {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, "", err
		}
		plain, err := decryptTo(archive, password, dataDir)
		if err != nil {
			return nil, "", err
		}
		defer func() { _ = os.Remove(plain) }()
		archive = plain
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	meta, err := Inspect(f)
	if err != nil {
		return nil, "", err
	}
	if meta.Format > format {
		return nil, "", fmt.Errorf("the backup is from a newer vynel (format %d): update vynel first", meta.Format)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, "", err
	}
	lock, err := lockRestoreDir(dataDir)
	if err != nil {
		return nil, "", fmt.Errorf("lock restore directory %s: %w", dataDir, err)
	}
	defer lock.Close()
	stage, err := os.MkdirTemp(dataDir, ".restore-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(stage)
	gotDB := false
	var remaining int64 = maxRestoreBytes
	err = walk(f, func(name string, _ *tar.Header, body io.Reader) error {
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == "meta.json" {
			return nil
		}
		if clean != "panel.db" && !strings.HasPrefix(clean, "ca"+string(filepath.Separator)) {
			return nil // unknown entries are ignored, nothing outside the stage is written
		}
		if strings.Contains(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("bad path in archive: %s", name)
		}
		dst := filepath.Join(stage, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		n, err := io.Copy(out, io.LimitReader(body, remaining+1))
		if err != nil {
			out.Close()
			return err
		}
		remaining -= n
		if remaining < 0 {
			out.Close()
			return fmt.Errorf("backup archive exceeds the %d MiB safety limit", maxRestoreBytes>>20)
		}
		gotDB = gotDB || clean == "panel.db"
		return out.Close()
	})
	if err != nil {
		return nil, "", err
	}
	if !gotDB {
		return nil, "", errors.New("the backup has no panel.db")
	}
	if err := prepareRestoreDB(filepath.Join(stage, "panel.db")); err != nil {
		return nil, "", fmt.Errorf("invalid backup database: %w", err)
	}
	aside, err := installSnapshot(stage, dataDir)
	if err != nil {
		return nil, aside, err
	}
	return meta, aside, nil
}

// Check the staged snapshot before store.Open can initialize an empty database.
// Run migrations there too, while the working panel and its CA are still intact.
func prepareRestoreDB(path string) error {
	ctx := context.Background()
	db, err := openSnapshotDB(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `SELECT 1 FROM users, nodes, settings LIMIT 0`); err != nil {
		return err
	}
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New(result)
	}
	if err := db.Close(); err != nil {
		return err
	}
	st, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	return st.Close()
}

// installSnapshot moves the stopped panel's database and CA together. If a
// rename fails, undo the completed renames before the caller removes the stage.
func installSnapshot(stage, dataDir string) (string, error) {
	aside, err := os.MkdirTemp(dataDir, ".before-restore-"+time.Now().Format("20060102-150405")+"-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(aside) }() // only removes an empty directory

	type move struct{ from, to string }
	var moves []move
	for _, name := range []string{"panel.db", "panel.db-wal", "panel.db-shm", "panel.db-journal", "ca"} {
		p := filepath.Join(dataDir, name)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		moves = append(moves, move{p, filepath.Join(aside, name)})
	}
	hasPrevious := len(moves) > 0
	moves = append(moves, move{filepath.Join(stage, "panel.db"), filepath.Join(dataDir, "panel.db")})
	stagedCA := filepath.Join(stage, "ca")
	if _, err := os.Stat(stagedCA); err == nil {
		moves = append(moves, move{stagedCA, filepath.Join(dataDir, "ca")})
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for i, m := range moves {
		if err := os.Rename(m.from, m.to); err != nil {
			var rollbackErr error
			for j := i - 1; j >= 0; j-- {
				prev := moves[j]
				rollbackErr = errors.Join(rollbackErr, os.Rename(prev.to, prev.from))
			}
			if rollbackErr != nil {
				return aside, errors.Join(err, fmt.Errorf("restore previous files from %s: %w", aside, rollbackErr))
			}
			return "", err
		}
	}
	if hasPrevious {
		return aside, nil
	}
	return "", nil
}

// InspectSetup opens a backup archive (plain .tar.gz or encrypted .age) in a temporary directory,
// migrates its SQLite snapshot if needed, and returns the installation parameters stored inside.
func InspectSetup(ctx context.Context, archive, password string) (*SetupInfo, error) {
	tmpDir, err := os.MkdirTemp("", "vynel-inspect-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	enc, err := IsEncrypted(archive)
	if err != nil {
		return nil, err
	}
	if enc {
		plain, err := decryptTo(archive, password, tmpDir)
		if err != nil {
			return nil, err
		}
		archive = plain
	}

	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var meta *Meta
	dbPath := filepath.Join(tmpDir, "panel.db")
	gotDB := false
	var remaining int64 = maxRestoreBytes
	err = walk(f, func(name string, _ *tar.Header, body io.Reader) error {
		clean := filepath.Clean(filepath.FromSlash(name))
		switch clean {
		case "meta.json":
			meta = &Meta{}
			return json.NewDecoder(io.LimitReader(body, maxMetaBytes)).Decode(meta)
		case "panel.db":
			out, err := os.OpenFile(dbPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			n, err := io.Copy(out, io.LimitReader(body, remaining+1))
			if err != nil {
				out.Close()
				return err
			}
			remaining -= n
			if remaining < 0 {
				out.Close()
				return fmt.Errorf("backup archive exceeds the %d MiB safety limit", maxRestoreBytes>>20)
			}
			gotDB = true
			return out.Close()
		default:
			return nil
		}
	})
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, errors.New("not a vynel backup: meta.json is missing")
	}
	if meta.Format > format {
		return nil, fmt.Errorf("the backup is from a newer vynel (format %d): update vynel first", meta.Format)
	}
	if !gotDB {
		return nil, errors.New("the backup has no panel.db")
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open backup database: %w", err)
	}
	defer st.Close()

	settings, err := store.ListSettings(ctx, st.DB)
	if err != nil {
		return nil, err
	}
	nodes, err := store.ListNodes(ctx, st.DB)
	if err != nil {
		return nil, err
	}

	info := &SetupInfo{
		Meta:       *meta,
		SubDomain:  strings.TrimSpace(settings["sub.domain"]),
		WebDomain:  strings.TrimSpace(settings["web.domain"]),
		Email:      strings.TrimSpace(settings["caddy.email"]),
		AdminLogin: strings.TrimSpace(settings["web.login"]),
		SubPrefix:  strings.TrimSpace(settings["sub.prefix"]),
		WebPath:    strings.TrimSpace(settings["web.path"]),
		HasBot:     strings.TrimSpace(settings["bot.token"]) != "",
	}
	host, port, listenErr := net.SplitHostPort(strings.TrimSpace(settings["gateway.listen"]))
	if listenErr != nil {
		// Older full backups recorded only the public address; its port is still usable.
		_, port, _ = net.SplitHostPort(strings.TrimSpace(settings["gateway.addr"]))
		host = ""
	}
	ip := net.ParseIP(host)
	if n, err := strconv.ParseUint(port, 10, 16); err == nil && n > 0 &&
		(host == "" || host == "localhost" || ip != nil) {
		if ip != nil {
			host = ip.String()
			if !ip.IsLoopback() && !ip.IsUnspecified() {
				info.GatewayIPMissing = !localGatewayIP(ip)
			}
		}
		info.GatewayListen = net.JoinHostPort(host, strconv.FormatUint(n, 10))
	}
	for _, n := range nodes {
		if n.Local {
			info.Mode = "aio"
			info.Domain = strings.TrimSpace(n.Domain)
			info.NodeName = strings.TrimSpace(n.Name)
			info.Country = strings.ToUpper(strings.TrimSpace(n.Country))
		} else {
			info.RemoteNodes++
		}
	}
	if info.Mode == "" {
		info.Mode = "panel"
	}
	if info.Domain == "" {
		if info.WebDomain != "" {
			info.Domain = info.WebDomain
		} else {
			info.Domain = info.SubDomain
		}
	}
	if info.SubDomain == "" {
		info.SubDomain = info.Domain
	}

	loginMode := strings.TrimSpace(settings["web.login_mode"])
	switch loginMode {
	case "password", "link", "miniapp":
	default:
		if strings.TrimSpace(settings["web.password_login"]) == "false" {
			loginMode = "link"
		} else {
			loginMode = "password"
		}
	}
	info.LoginMode = loginMode
	info.SessionPaths = loginMode == "link" && strings.TrimSpace(settings["web.session_paths"]) == "true"
	return info, nil
}

func localGatewayIP(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		host, _, _ := strings.Cut(addr.String(), "/")
		host, _, _ = strings.Cut(host, "%")
		if ip.Equal(net.ParseIP(host)) {
			return true
		}
	}
	return false
}
