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
	Format          int    `json:"format"`
	CreatedAt       int64  `json:"createdAt"`
	Version         string `json:"version"`
	Domain          string `json:"domain,omitempty"`
	Users           int    `json:"users"`
	Nodes           int    `json:"nodes"`
	Migration       bool   `json:"migration,omitempty"`
	KeepRemoteNodes bool   `json:"keepRemoteNodes,omitempty"`
	HasCerts        bool   `json:"hasCerts,omitempty"`
}

// CreateOptions configures what goes into a backup archive.
type CreateOptions struct {
	// Migration strips server-specific IP bindings and host runtime state so the panel can move
	// cleanly to a new IP. Unless KeepRemoteNodes is true, it also strips external nodes and the
	// internal CA.
	Migration bool
	// KeepRemoteNodes keeps external (non-local) nodes, their access rules, telemetry,
	// gateway.sni and the internal CA during Migration so existing nodes stay paired without
	// re-joining.
	KeepRemoteNodes bool
	// IncludeCerts packs real (non-placeholder) TLS certificates and ACME account keys from
	// web/tls and node/web/tls for zero-downtime HTTPS after the move.
	IncludeCerts bool
	// PauseBot sets bot.paused=true inside the snapshot so the restored panel starts in standby
	// without competing with the source panel's Telegram bot until handoff commits.
	PauseBot bool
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
	if err := prepareSnapshot(ctx, snap, opts); err != nil {
		return nil, fmt.Errorf("prepare snapshot: %w", err)
	}
	var certFiles []archivedFile
	hasCerts := false
	if opts.IncludeCerts && dataDir != "" {
		certFiles, hasCerts, err = collectCertFiles(dataDir)
		if err != nil {
			return nil, fmt.Errorf("certs: %w", err)
		}
	}
	meta, err := readSnapshotMeta(ctx, snap, version, opts, hasCerts)
	if err != nil {
		return nil, err
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	mj, _ := json.MarshalIndent(meta, "", "  ")
	if err := writeBytes(tw, "meta.json", mj); err != nil {
		return nil, err
	}
	if err := writeFile(tw, "panel.db", snap, 0o600); err != nil {
		return nil, err
	}
	if (!opts.Migration || opts.KeepRemoteNodes) && dataDir != "" {
		caDir := filepath.Join(dataDir, "ca")
		err = filepath.WalkDir(caDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dataDir, path)
			return writeFile(tw, filepath.ToSlash(rel), path, 0o600)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("ca: %w", err)
		}
	}
	for _, f := range certFiles {
		if err := writeFile(tw, f.tarName, f.path, f.mode); err != nil {
			return nil, fmt.Errorf("certs: %w", err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return meta, gz.Close()
}

type archivedFile struct {
	tarName string
	path    string
	mode    int64
}

// collectCertFiles gathers ACME account keys and real (non-placeholder) domain certificates from
// the panel's TLS stores (web/tls for panel-only, node/web/tls for AIO).
func collectCertFiles(dataDir string) ([]archivedFile, bool, error) {
	var files []archivedFile
	hasCert := false
	for _, relRoot := range []string{filepath.Join("web", "tls"), filepath.Join("node", "web", "tls")} {
		root := filepath.Join(dataDir, relRoot)
		entries, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if name == "_ca" || strings.HasPrefix(name, ".") {
				continue
			}
			subDir := filepath.Join(root, name)
			if name == "_account" {
				accEntries, err := os.ReadDir(subDir)
				if err != nil {
					return nil, false, err
				}
				for _, ae := range accEntries {
					if ae.IsDir() || !ae.Type().IsRegular() {
						continue
					}
					p := filepath.Join(subDir, ae.Name())
					files = append(files, archivedFile{
						tarName: filepath.ToSlash(filepath.Join(relRoot, name, ae.Name())),
						path:    p,
						mode:    0o600,
					})
				}
				continue
			}
			if _, err := os.Stat(filepath.Join(subDir, "placeholder")); err == nil {
				continue
			}
			certPath := filepath.Join(subDir, "fullchain.pem")
			keyPath := filepath.Join(subDir, "privkey.pem")
			cInfo, cErr := os.Lstat(certPath)
			kInfo, kErr := os.Lstat(keyPath)
			if cErr != nil || kErr != nil || !cInfo.Mode().IsRegular() || !kInfo.Mode().IsRegular() {
				continue
			}
			files = append(files,
				archivedFile{
					tarName: filepath.ToSlash(filepath.Join(relRoot, name, "fullchain.pem")),
					path:    certPath,
					mode:    0o644,
				},
				archivedFile{
					tarName: filepath.ToSlash(filepath.Join(relRoot, name, "privkey.pem")),
					path:    keyPath,
					mode:    0o600,
				},
			)
			hasCert = true
		}
	}
	return files, hasCert, nil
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

func prepareSnapshot(ctx context.Context, snap string, opts CreateOptions) error {
	db, err := openSnapshotDB(ctx, snap)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	snapshot, _, phase, err := store.Handoff(ctx, tx)
	if err != nil {
		return err
	}
	if !opts.Migration || !opts.PauseBot {
		if paused, err := store.WritesPaused(ctx, tx); err != nil {
			return err
		} else if paused {
			return fmt.Errorf("cannot back up a panel during migration or after handoff")
		}
	}
	if err := store.ClearHandoff(ctx, tx); err != nil {
		return err
	}
	// Never leak an active one-time migration token into any backup archive.
	stmts := []string{
		`DELETE FROM settings WHERE key = 'migrate.token'`,
	}
	if opts.Migration {
		if !opts.KeepRemoteNodes {
			stmts = append(stmts,
				`DELETE FROM group_access
				 WHERE (kind = 'node_inbound' AND ref_id IN (
				     SELECT id FROM node_inbounds WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)
				 )) OR (kind IN ('node', 'node_exclude') AND ref_id IN (
				     SELECT id FROM nodes WHERE local = 0
				 ))`,
				`DELETE FROM node_metrics WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
				`DELETE FROM node_traffic_hourly WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
				`DELETE FROM node_iface_hourly WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
				`DELETE FROM user_ips WHERE node_id IN (SELECT id FROM nodes WHERE local = 0)`,
				`DELETE FROM settings
				 WHERE key LIKE 'node.inventory.%'
				    OR key IN ('bot.alert_state', 'gateway.addr', 'gateway.sni', 'web.address', 'sub.address')`,
				`DELETE FROM nodes WHERE local = 0`,
			)
		} else {
			stmts = append(stmts,
				`DELETE FROM settings
				 WHERE key IN ('bot.alert_state', 'gateway.addr', 'web.address', 'sub.address')
				    OR key IN (SELECT 'node.inventory.' || id FROM nodes WHERE local = 1)`,
			)
		}
		stmts = append(stmts,
			`DELETE FROM update_runs`,
			`UPDATE node_inbounds
			 SET listen_address_id = NULL, egress_address_id = NULL
			 WHERE node_id IN (SELECT id FROM nodes WHERE local = 1)`,
			`DELETE FROM node_addresses WHERE node_id IN (SELECT id FROM nodes WHERE local = 1)`,
			`UPDATE nodes
			 SET agent_version = '', xray_version = '', applied_hash = '', last_error = '', last_seen_at = NULL
			 WHERE local = 1`,
		)
	}
	if opts.PauseBot {
		stmts = append(stmts,
			`INSERT INTO settings(key, value) VALUES ('bot.paused', 'true')
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		)
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	// When migrating with remote nodes kept, detach gateway.listen from an old server's specific
	// non-loopback IP while preserving the port so the target server can bind it immediately.
	if opts.Migration && opts.KeepRemoteNodes {
		var gwListen string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'gateway.listen'`).Scan(&gwListen); err == nil {
			if host, port, splitErr := net.SplitHostPort(strings.TrimSpace(gwListen)); splitErr == nil && port != "" {
				if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
					if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'gateway.listen'`, ":"+port); err != nil {
						_ = tx.Rollback()
						return err
					}
				}
			}
		}
	}
	if opts.Migration && opts.PauseBot {
		if phase != "frozen" {
			return errors.New("migration requires an active pull")
		}
		if err := store.Standby(ctx, tx, snapshot); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if opts.Migration {
		if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
			return err
		}
	}
	return db.Close()
}

func readSnapshotMeta(ctx context.Context, snap, version string, opts CreateOptions, hasCerts bool) (*Meta, error) {
	db, err := openSnapshotDB(ctx, snap)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	meta := &Meta{
		Format:          format,
		CreatedAt:       time.Now().Unix(),
		Version:         version,
		Migration:       opts.Migration,
		KeepRemoteNodes: opts.Migration && opts.KeepRemoteNodes,
		HasCerts:        hasCerts,
	}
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

func writeFile(tw *tar.Writer, name, path string, mode int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: st.Size(), ModTime: st.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func allowedRestorePath(clean string) bool {
	if clean == "panel.db" {
		return true
	}
	sep := string(filepath.Separator)
	for _, prefix := range []string{
		"ca" + sep,
		filepath.Join("web", "tls") + sep,
		filepath.Join("node", "web", "tls") + sep,
	} {
		if strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	return false
}

func restoreFileMode(clean string) os.FileMode {
	if filepath.Base(clean) == "fullchain.pem" {
		return 0o644
	}
	return 0o600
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

// Restore unpacks an archive into dataDir. The panel must be stopped. Existing panel.db, ca/ and
// replaced TLS cert stores are moved to dataDir/.before-restore-<time> instead of being deleted.
// It returns where they went. An encrypted backup needs its password (ErrPasswordNeeded without one).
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
		if !allowedRestorePath(clean) {
			return nil // unknown entries are ignored, nothing outside the stage is written
		}
		if strings.Contains(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("bad path in archive: %s", name)
		}
		dst := filepath.Join(stage, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, restoreFileMode(clean))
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
	_, _, phase, err := store.Handoff(ctx, st.DB)
	if err != nil {
		st.Close()
		return err
	}
	if phase == "frozen" || phase == "committed" {
		st.Close()
		return fmt.Errorf("cannot restore a %s migration source, use a completed backup or pull archive", phase)
	}
	// Restoring the same archive twice must not authorize both destinations.
	if _, err := st.DB.ExecContext(ctx, `UPDATE migration_handoff SET recipient=lower(hex(randomblob(16))) WHERE phase='standby'`); err != nil {
		st.Close()
		return err
	}
	return st.Close()
}

// installSnapshot moves the stopped panel's database, CA and optional TLS stores together. If a
// rename fails, undo the completed renames before the caller removes the stage.
func installSnapshot(stage, dataDir string) (string, error) {
	aside, err := os.MkdirTemp(dataDir, ".before-restore-"+time.Now().Format("20060102-150405")+"-")
	if err != nil {
		return "", err
	}
	keepAside := false
	defer func() {
		if !keepAside {
			_ = os.RemoveAll(aside)
		}
	}()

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
	for _, relTLS := range []string{filepath.Join("web", "tls"), filepath.Join("node", "web", "tls")} {
		stagedTLS := filepath.Join(stage, relTLS)
		if _, err := os.Stat(stagedTLS); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		dstTLS := filepath.Join(dataDir, relTLS)
		if err := os.MkdirAll(filepath.Dir(dstTLS), 0o700); err != nil {
			return "", err
		}
		if _, err := os.Lstat(dstTLS); err == nil {
			asideTLS := filepath.Join(aside, relTLS)
			if err := os.MkdirAll(filepath.Dir(asideTLS), 0o700); err != nil {
				return "", err
			}
			moves = append(moves, move{dstTLS, asideTLS})
			hasPrevious = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		moves = append(moves, move{stagedTLS, dstTLS})
	}
	for i, m := range moves {
		if err := os.Rename(m.from, m.to); err != nil {
			var rollbackErr error
			for j := i - 1; j >= 0; j-- {
				prev := moves[j]
				rollbackErr = errors.Join(rollbackErr, os.Rename(prev.to, prev.from))
			}
			if rollbackErr != nil {
				keepAside = true
				return aside, errors.Join(err, fmt.Errorf("restore previous files from %s: %w", aside, rollbackErr))
			}
			return "", err
		}
	}
	if hasPrevious {
		keepAside = true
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
