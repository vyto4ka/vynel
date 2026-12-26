package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// The SQLite fence covers CLI writers and background jobs in other processes too.
const fenced = `EXISTS (SELECT 1 FROM migration_handoff WHERE phase IN ('committed','standby') OR (phase='frozen' AND deadline>unixepoch()))`

var ErrWritesPaused = errors.New("panel migration in progress: writes paused")

func CheckWrites(ctx context.Context, q DBTX) error {
	paused, err := WritesPaused(ctx, q)
	if err == nil && paused {
		return ErrWritesPaused
	}
	return err
}

// Only the pull that installed this fence may roll it back.
func AbortFreeze(ctx context.Context, q DBTX, snapshot string) (bool, error) {
	res, err := q.ExecContext(ctx, "DELETE FROM migration_handoff WHERE snapshot=? AND phase='frozen'", snapshot)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, ClearHandoff(ctx, q)
}

func (s *Store) ClearExpiredHandoff(ctx context.Context) error {
	var snapshot string
	err := s.DB.QueryRowContext(ctx, "SELECT snapshot FROM migration_handoff WHERE phase='frozen' AND deadline<=unixepoch()").Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(q DBTX) error {
		_, err := AbortFreeze(ctx, q, snapshot)
		return err
	})
}

func WritesPaused(ctx context.Context, q DBTX) (bool, error) {
	var paused bool
	err := q.QueryRowContext(ctx, "SELECT "+fenced).Scan(&paused)
	return paused, err
}

func Handoff(ctx context.Context, q DBTX) (snapshot, recipient, phase string, err error) {
	err = q.QueryRowContext(ctx, "SELECT snapshot, recipient, phase FROM migration_handoff").Scan(&snapshot, &recipient, &phase)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

// FreezeWrites runs in the pull transaction, before VACUUM INTO. Only live session data and
// the handoff itself may change until cancellation, timeout or transfer to the new panel.
func FreezeWrites(ctx context.Context, q DBTX, snapshot string, deadline int64) error {
	if err := CheckWrites(ctx, q); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO migration_handoff(id,snapshot,phase,deadline)
 VALUES(1,?,'frozen',?)`, snapshot, deadline); err != nil {
		return err
	}
	return protectHandoff(ctx, q, false)
}

func protectHandoff(ctx context.Context, q DBTX, standby bool) error {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		switch name {
		case "migration_handoff", "goose_db_version", "audit_log", "login_tokens", "web_sessions", "web_session_notices":
			continue
		case "settings", "nodes", "node_sequence", "node_configs", "node_addresses", "node_inbounds", "group_access", "events_outbox", "api_events":
			// The installer configures the local node and its public domains before activation.
			if standby {
				continue
			}
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return guardTables(ctx, q, tables)
}

func guardTables(ctx context.Context, q DBTX, tables []string) error {
	for _, name := range tables {
		table := strings.ReplaceAll(name, `"`, `""`)
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			when := fenced
			// Installer changes may enqueue a domain change, but cannot claim or send deliveries.
			if name == "webhook_deliveries" && op == "INSERT" {
				when += " AND (NEW.type='ping' OR NOT EXISTS (SELECT 1 FROM migration_handoff WHERE phase='standby'))"
			}
			event := op
			if name == "settings" && op != "DELETE" {
				when += " AND NEW.key <> 'migrate.token' AND NOT (NEW.key='bot.paused' AND NEW.value='true')"
			}
			if name == "nodes" && op == "UPDATE" {
				event += " OF name,code,country,domain,decoy_path,base_config_id,tags,local,enabled,manual,cert_serial,sort,stats_epoch,stats_seq,requirements_confirmed_at"
			}
			stmt := fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS "handoff_%s_%s" BEFORE %s ON "%s" WHEN %s
    BEGIN SELECT RAISE(ABORT,'panel migration in progress: writes paused'); END`, op, table, event, table, when)
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

// ClearHandoff removes the temporary fence on cancellation or in a private snapshot.
func ClearHandoff(ctx context.Context, q DBTX) error {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type='trigger' AND name GLOB 'handoff_*'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		triggers = append(triggers, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range triggers {
		if _, err := q.ExecContext(ctx, `DROP TRIGGER "`+strings.ReplaceAll(name, `"`, `""`)+`"`); err != nil {
			return err
		}
	}
	_, err = q.ExecContext(ctx, `DELETE FROM migration_handoff`)
	return err
}

// Standby permits installer settings but keeps both the account database and the outgoing queue idle.
func Standby(ctx context.Context, q DBTX, snapshot string) error {
	if _, err := q.ExecContext(ctx, `INSERT INTO migration_handoff(id,snapshot,phase) VALUES(1,?,'standby')`, snapshot); err != nil {
		return err
	}
	return protectHandoff(ctx, q, true)
}
