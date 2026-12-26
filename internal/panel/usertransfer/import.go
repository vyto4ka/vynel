package usertransfer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

var safeImportSubTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{6,64}$`)

func validImportUUID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r >= 0x7f || r == '"' || r == '\\' {
			return false
		}
	}
	return true
}

func normalizeImportStatus(s, def string) string {
	switch s {
	case store.StatusActive, store.StatusDisabled, store.StatusLimited, store.StatusExpired:
		return s
	}
	return def
}

func normalizeImportReset(s string) string {
	switch s {
	case "no", "day", "week", "month":
		return s
	}
	return "no"
}

// Importer applies an export to a panel. It works on a bare store (the installer path, before
// the panel exists) and reuses the service later.
type Importer struct {
	st *store.Store
	// NewTokenFn mints a subscription token; LinkFn renders the subscription link of a user
	// (both set by the caller that has the service at hand).
	NewTokenFn func() (string, error)
	LinkFn     func(*store.User) (string, error)

	// OnUnknownGroup is told each group name the panel does not have (reporting); the report
	// records them too.
	OnUnknownGroup func(name string)

	report  *Report
	preview store.DBTX
	opt     ImportOptions
}

// NewImporter binds an importer to a store.
func NewImporter(st *store.Store, opt ImportOptions) *Importer {
	if opt.Mode == "" {
		opt.Mode = ModeSkip
	}
	if opt.Actor == "" {
		opt.Actor = "cli"
	}
	return &Importer{st: st, opt: opt}
}

// ErrFormat describes an unreadable export.
type ErrFormat struct{ msg string }

func (e *ErrFormat) Error() string { return e.msg }

func errFormat(format string, a ...any) error {
	return &ErrFormat{msg: fmt.Sprintf(format, a...)}
}

// Import applies the users. On DryRun nothing is written; the report says what would happen.
// Each user is its own transaction: a bad one does not sink the rest.
func (im *Importer) Import(ctx context.Context, f *ExportFile) (*Report, error) {
	if im.opt.Mode != ModeSkip && im.opt.Mode != ModeUpsert && im.opt.Mode != ModeRename {
		return nil, errFormat("unknown import mode %q", im.opt.Mode)
	}
	rep := newReport()
	im.report = rep
	if im.opt.DryRun {
		preview, cleanup, err := im.previewStore(ctx)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		err = preview.Tx(ctx, func(q store.DBTX) error {
			im.preview = q
			defer func() { im.preview = nil }()
			im.importRows(ctx, q, f, rep)
			return ctx.Err()
		})
		if err != nil {
			return nil, err
		}
		return rep, nil
	}
	im.importRows(ctx, im.st.DB, f, rep)
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if rep.Created > 0 || rep.Updated > 0 {
		diff, _ := json.Marshal(map[string]int{"created": rep.Created, "updated": rep.Updated, "skipped": rep.Skipped, "failed": rep.Failed})
		if err := im.st.Tx(ctx, func(q store.DBTX) error {
			if err := store.AddAudit(ctx, q, store.AuditEntry{
				Actor: im.opt.Actor, Action: "users.import", Entity: "user", Diff: string(diff),
			}); err != nil {
				return err
			}
			return store.AddEvent(ctx, q, "user.changed", 0, map[string]int{"created": rep.Created, "updated": rep.Updated})
		}); err != nil {
			rep.Problems = append(rep.Problems, fmt.Sprintf("audit/outbox: %v", err))
		}
	}
	return rep, ctx.Err()
}

func (im *Importer) previewStore(ctx context.Context) (*store.Store, func(), error) {
	var filename string
	if err := im.st.DB.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&filename); err != nil {
		return nil, nil, err
	}
	preview, err := store.Open(ctx, ":memory:")
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = preview.Close()
		}
	}()

	srcDB := im.st.DB.DB
	if filename != "" {
		reader, err := sql.Open("sqlite", store.SQLiteURI(filename)+"?mode=ro&_pragma=busy_timeout(10000)")
		if err != nil {
			return nil, nil, err
		}
		reader.SetMaxOpenConns(1)
		defer reader.Close()
		srcDB = reader
	}

	srcTx, err := srcDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = srcTx.Rollback() }()

	dstTx, err := preview.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = dstTx.Rollback() }()

	for _, table := range []string{"groups", "user_templates", "users", "user_groups"} {
		if err := copyTable(ctx, srcTx, dstTx, table); err != nil {
			return nil, nil, err
		}
	}
	var lastID int64
	if err := srcTx.QueryRowContext(ctx, `SELECT last_id FROM user_sequence`).Scan(&lastID); err != nil {
		return nil, nil, err
	}
	if _, err := dstTx.ExecContext(ctx, `UPDATE user_sequence SET last_id = ?`, lastID); err != nil {
		return nil, nil, err
	}
	if err := copyUserTriggers(ctx, srcTx, dstTx); err != nil {
		return nil, nil, err
	}
	if err := dstTx.Commit(); err != nil {
		return nil, nil, err
	}
	ok = true
	return preview, func() { _ = preview.Close() }, nil
}

func copyTable(ctx context.Context, src, dst *sql.Tx, table string) error {
	rows, err := src.QueryContext(ctx, `SELECT * FROM `+table)
	if err != nil {
		return err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil
	}

	quoted := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
		placeholders[i] = "?"
	}
	stmt, err := dst.PrepareContext(ctx, `INSERT INTO `+table+` (`+strings.Join(quoted, ", ")+`) VALUES (`+strings.Join(placeholders, ", ")+`)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return err
		}
	}
	return rows.Err()
}

func copyUserTriggers(ctx context.Context, src, dst *sql.Tx) error {
	existing := map[string]bool{}
	dstRows, err := dst.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='trigger'`)
	if err != nil {
		return err
	}
	for dstRows.Next() {
		var name string
		if err := dstRows.Scan(&name); err != nil {
			dstRows.Close()
			return err
		}
		existing[name] = true
	}
	if err := dstRows.Err(); err != nil {
		dstRows.Close()
		return err
	}
	dstRows.Close()

	rows, err := src.QueryContext(ctx, `SELECT name, sql FROM sqlite_master
		WHERE type='trigger' AND sql IS NOT NULL
		AND tbl_name IN ('groups', 'user_templates', 'users', 'user_groups', 'group_access', 'user_sequence')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			return err
		}
		if existing[name] {
			continue
		}
		if _, err := dst.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (im *Importer) importRows(ctx context.Context, q store.DBTX, f *ExportFile, rep *Report) {
	for _, t := range f.Users {
		if ctx.Err() != nil {
			break
		}
		if err := im.one(ctx, q, t, rep); err != nil {
			rep.Failed++
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: %v", t.Username, err))
		}
	}
}

func (im *Importer) rowTx(ctx context.Context, fn func(store.DBTX) error) error {
	if im.preview == nil {
		return im.st.Tx(ctx, fn)
	}
	q := im.preview
	if _, err := q.ExecContext(ctx, "SAVEPOINT import_row"); err != nil {
		return err
	}
	err := fn(q)
	cleanup := context.WithoutCancel(ctx)
	if err != nil {
		_, rollbackErr := q.ExecContext(cleanup, "ROLLBACK TO import_row")
		if rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	_, releaseErr := q.ExecContext(cleanup, "RELEASE import_row")
	return errors.Join(err, releaseErr)
}

func (im *Importer) one(ctx context.Context, q store.DBTX, t TransferUser, rep *Report) error {
	if t.Username = strings.TrimSpace(t.Username); t.Username == "" {
		return errFormat("empty username")
	}
	t.UUID = strings.TrimSpace(t.UUID)
	if !validImportUUID(t.UUID) {
		return errFormat("bad uuid")
	}
	existing, exErr := store.GetUserByUsername(ctx, q, t.Username)
	if exErr != nil && !isNotFound(exErr) {
		return exErr
	}
	// A username may exist with another uuid: the same person on another server. For skip we
	// still skip (the name is taken); for upsert the export wins.
	if existing == nil || im.opt.Mode == ModeRename {
		if byUUID, err := store.GetUserByUUID(ctx, q, t.UUID); err != nil && !isNotFound(err) {
			return err
		} else if byUUID != nil {
			// Same uuid, different name: same person renamed on this panel. Upsert updates them.
			if im.opt.Mode == ModeUpsert {
				return im.upsert(ctx, byUUID.ID, t, rep)
			}
			rep.Skipped++
			return nil
		}
	}
	if existing == nil {
		return im.create(ctx, t, rep)
	}
	switch im.opt.Mode {
	case ModeSkip:
		rep.Skipped++
		return nil
	case ModeUpsert:
		return im.upsert(ctx, existing.ID, t, rep)
	default: // rename
		if err := im.create(ctx, im.renamed(ctx, q, t), rep); err != nil {
			return err
		}
		rep.Renamed++
		return nil
	}
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }

func (im *Importer) renamed(ctx context.Context, q store.DBTX, t TransferUser) TransferUser {
	base := t.Username
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, err := store.GetUserByUsername(ctx, q, cand); isNotFound(err) {
			t.Username = cand
			return t
		}
	}
	t.Username = base + "-2"
	return t
}

func (im *Importer) create(ctx context.Context, t TransferUser, rep *Report) error {
	u := t.user()
	u.Status = normalizeImportStatus(u.Status, store.StatusActive)
	u.Disabled = u.Status == store.StatusDisabled
	u.ResetStrategy = normalizeImportReset(u.ResetStrategy)
	if !im.opt.WithTraffic {
		u.TrafficUsedBytes = 0
		u.LifetimeUsedBytes = 0
	} else {
		u.LifetimeUsedBytes = u.TrafficUsedBytes
	}
	u.CreatedBy = im.opt.Actor
	err := im.rowTx(ctx, func(q store.DBTX) error {
		mint := im.opt.ReissueTokens || !safeImportSubTokenRe.MatchString(u.SubToken)
		if !mint {
			_, err := store.GetUserBySubToken(ctx, q, u.SubToken)
			if err != nil && !isNotFound(err) {
				return err
			}
			mint = err == nil
		}
		if mint {
			tok, err := im.newToken()
			if err != nil {
				return err
			}
			u.SubToken = tok
		}
		if err := im.resolveUniqueCollisions(ctx, q, u); err != nil {
			return err
		}
		if err := store.CreateUser(ctx, q, u); err != nil {
			return err
		}
		return im.applyGroups(ctx, q, u.ID, t.Groups)
	})
	if err != nil {
		return err
	}
	rep.Created++
	if im.opt.ReissueTokens && !im.opt.DryRun {
		if link, err := im.link(u); err == nil {
			rep.Links = append(rep.Links, ReportLink{Username: u.Username, Link: link})
		}
	}
	return nil
}

func (im *Importer) upsert(ctx context.Context, id int64, t TransferUser, rep *Report) error {
	u := t.user()
	u.ID = id
	u.ResetStrategy = normalizeImportReset(u.ResetStrategy)
	if im.opt.ReissueTokens {
		tok, err := im.newToken()
		if err != nil {
			return err
		}
		u.SubToken = tok
	}
	err := im.rowTx(ctx, func(q store.DBTX) error {
		current, err := store.GetUser(ctx, q, id)
		if err != nil {
			return err
		}
		if !im.opt.ReissueTokens {
			if err := preserveOwnedToken(ctx, q, u, current.SubToken); err != nil {
				return err
			}
		}
		u.LastResetAt = current.LastResetAt
		if !im.opt.WithTraffic {
			u.TrafficUsedBytes = current.TrafficUsedBytes
		} else if u.TrafficUsedBytes > current.LifetimeUsedBytes {
			// The export carries one period. It sets a floor for lifetime usage.
			if _, err := q.ExecContext(ctx, `UPDATE users SET lifetime_used_bytes=? WHERE id=?`, u.TrafficUsedBytes, id); err != nil {
				return err
			}
		}
		u.Status = normalizeImportStatus(u.Status, current.Status)
		u.Disabled = u.Status == store.StatusDisabled
		if err := im.resolveUniqueCollisions(ctx, q, u); err != nil {
			return err
		}
		if err := store.UpdateUser(ctx, q, u); err != nil {
			return err
		}
		return im.applyGroups(ctx, q, u.ID, t.Groups)
	})
	if err != nil {
		return err
	}
	rep.Updated++
	if im.opt.ReissueTokens && !im.opt.DryRun {
		if link, err := im.link(u); err == nil {
			rep.Links = append(rep.Links, ReportLink{Username: u.Username, Link: link})
		}
	}
	return nil
}

func preserveOwnedToken(ctx context.Context, q store.DBTX, u *store.User, current string) error {
	if safeImportSubTokenRe.MatchString(u.SubToken) {
		owner, err := store.GetUserBySubToken(ctx, q, u.SubToken)
		if isNotFound(err) || (err == nil && owner.ID == u.ID) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	u.SubToken = current
	return nil
}

// resolveUniqueCollisions ensures that duplicate TelegramID or ExternalID values across
// multiple subscriptions of the same customer (common in Remnawave) do not fail the import:
// the second subscription keeps the ID in Note and clears the unique column.
func (im *Importer) resolveUniqueCollisions(ctx context.Context, q store.DBTX, u *store.User) error {
	if u.TelegramID != nil {
		others, err := store.ListUsers(ctx, q, store.UserFilter{TelegramID: u.TelegramID, Limit: 1})
		if err != nil {
			return err
		}
		if len(others) > 0 && others[0].ID != u.ID {
			u.Note = appendTag(u.Note, fmt.Sprintf("tg:%d", *u.TelegramID))
			u.TelegramID = nil
		}
	}
	if u.ExternalID != nil {
		others, err := store.ListUsers(ctx, q, store.UserFilter{ExternalID: u.ExternalID, Limit: 1})
		if err != nil {
			return err
		}
		if len(others) > 0 && others[0].ID != u.ID {
			u.Note = appendTag(u.Note, "ext:"+*u.ExternalID)
			u.ExternalID = nil
		}
	}
	return nil
}

func appendTag(note, tag string) string {
	if strings.Contains(note, tag) {
		return note
	}
	if note == "" {
		return tag
	}
	return note + " (" + tag + ")"
}

// applyGroups maps group names to this panel's groups; names it does not have are either
// auto-created with AccessAll (when CreateGroups is set) or recorded in the report.
func (im *Importer) applyGroups(ctx context.Context, q store.DBTX, userID int64, names []string) error {
	if names == nil {
		return nil
	}
	var ids []int64
	var created, missing []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		g, err := store.GetGroupByName(ctx, q, n)
		if isNotFound(err) {
			if im.opt.CreateGroups {
				g = &store.Group{Name: n}
				if err := store.CreateGroup(ctx, q, g); err != nil {
					return err
				}
				if err := store.AddAccessRule(ctx, q, &store.AccessRule{GroupID: g.ID, Kind: store.AccessAll, RefID: 0}); err != nil {
					return err
				}
				created = append(created, n)
				ids = append(ids, g.ID)
				continue
			}
			missing = append(missing, n)
			continue
		}
		if err != nil {
			return err
		}
		ids = append(ids, g.ID)
	}
	if err := store.SetUserGroups(ctx, q, userID, ids); err != nil {
		return err
	}
	for _, name := range created {
		im.report.createdGroups[name] = true
	}
	for _, name := range missing {
		im.report.unknowns[name] = true
		if im.OnUnknownGroup != nil {
			im.OnUnknownGroup(name)
		}
	}
	return nil
}

// newToken and link are set by the caller that knows how (service or standalone).
func (im *Importer) newToken() (string, error) {
	if im.NewTokenFn == nil {
		return "", errFormat("no token source")
	}
	return im.NewTokenFn()
}

func (im *Importer) link(u *store.User) (string, error) {
	if im.LinkFn == nil {
		return "", nil
	}
	return im.LinkFn(u)
}
