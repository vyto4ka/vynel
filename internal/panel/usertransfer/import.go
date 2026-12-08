package usertransfer

import (
	"context"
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

	unknowns map[string]bool
	report   *Report

	opt ImportOptions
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
	im.unknowns = map[string]bool{}
	for _, t := range f.Users {
		if err := im.one(ctx, t, rep); err != nil {
			rep.Failed++
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: %v", t.Username, err))
		}
	}
	if !im.opt.DryRun && (rep.Created > 0 || rep.Updated > 0) {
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
	return rep, nil
}

func (im *Importer) one(ctx context.Context, t TransferUser, rep *Report) error {
	if t.Username = strings.TrimSpace(t.Username); t.Username == "" {
		return errFormat("empty username")
	}
	t.UUID = strings.TrimSpace(t.UUID)
	if !validImportUUID(t.UUID) {
		return errFormat("bad uuid")
	}
	existing, exErr := store.GetUserByUsername(ctx, im.st.DB, t.Username)
	if exErr != nil && !isNotFound(exErr) {
		return exErr
	}
	// A username may exist with another uuid: the same person on another server. For skip we
	// still skip (the name is taken); for upsert the export wins.
	if existing == nil || im.opt.Mode == ModeRename {
		if byUUID, err := store.GetUserByUUID(ctx, im.st.DB, t.UUID); err != nil && !isNotFound(err) {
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
		if err := im.create(ctx, im.renamed(ctx, t), rep); err != nil {
			return err
		}
		rep.Renamed++
		return nil
	}
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }

func (im *Importer) renamed(ctx context.Context, t TransferUser) TransferUser {
	base := t.Username
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, err := store.GetUserByUsername(ctx, im.st.DB, cand); isNotFound(err) {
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
	if u.SubToken == "" || im.opt.ReissueTokens || !safeImportSubTokenRe.MatchString(u.SubToken) {
		tok, err := im.newToken()
		if err != nil {
			return err
		}
		u.SubToken = tok
	} else if other, err := store.GetUserBySubToken(ctx, im.st.DB, u.SubToken); err == nil && other != nil {
		if tok, err := im.newToken(); err == nil {
			u.SubToken = tok
		}
	}
	if !im.opt.WithTraffic {
		u.TrafficUsedBytes = 0
		u.LifetimeUsedBytes = 0
	} else {
		u.LifetimeUsedBytes = u.TrafficUsedBytes
	}
	u.CreatedBy = im.opt.Actor
	if im.opt.DryRun {
		im.inspectGroupsDryRun(ctx, t.Groups)
		rep.Created++
		return nil
	}
	err := im.st.Tx(ctx, func(q store.DBTX) error {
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
	if im.opt.ReissueTokens {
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
	if im.opt.DryRun {
		im.inspectGroupsDryRun(ctx, t.Groups)
		rep.Updated++
		return nil
	}
	err := im.st.Tx(ctx, func(q store.DBTX) error {
		current, err := store.GetUser(ctx, q, id)
		if err != nil {
			return err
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
		if !im.opt.ReissueTokens && !safeImportSubTokenRe.MatchString(u.SubToken) {
			u.SubToken = current.SubToken
		}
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
	if im.opt.ReissueTokens {
		if link, err := im.link(u); err == nil {
			rep.Links = append(rep.Links, ReportLink{Username: u.Username, Link: link})
		}
	}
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

func (im *Importer) inspectGroupsDryRun(ctx context.Context, names []string) {
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		_, err := store.GetGroupByName(ctx, im.st.DB, n)
		if isNotFound(err) {
			if im.opt.CreateGroups {
				if im.report != nil {
					im.report.createdGroups[n] = true
				}
			} else {
				if im.report != nil {
					im.report.unknowns[n] = true
				}
				if im.OnUnknownGroup != nil {
					im.OnUnknownGroup(n)
				}
			}
		}
	}
}

// applyGroups maps group names to this panel's groups; names it does not have are either
// auto-created with AccessAll (when CreateGroups is set) or recorded in the report.
func (im *Importer) applyGroups(ctx context.Context, q store.DBTX, userID int64, names []string) error {
	if len(names) == 0 {
		return nil
	}
	var ids []int64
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
				if im.report != nil {
					im.report.createdGroups[n] = true
				}
				ids = append(ids, g.ID)
				continue
			}
			if im.report != nil {
				im.report.unknowns[n] = true
			}
			if im.OnUnknownGroup != nil {
				im.OnUnknownGroup(n)
			}
			continue
		}
		if err != nil {
			return err
		}
		ids = append(ids, g.ID)
	}
	return store.SetUserGroups(ctx, q, userID, ids)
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
