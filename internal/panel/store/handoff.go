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
func FreezeWrites(ctx context.Context, q DBTX, snapshot string, seconds int64) error {
	if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO migration_handoff(id,snapshot,phase,deadline)
 VALUES(1,?,'frozen',unixepoch()+?)`, snapshot, seconds); err != nil {
		return err
	}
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
		case "migration_handoff", "goose_db_version", "audit_log", "login_tokens", "web_sessions", "web_session_notices", "update_runs":
			continue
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
				when += " AND NOT EXISTS (SELECT 1 FROM migration_handoff WHERE phase='standby')"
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
	return guardTables(ctx, q, []string{"users", "user_groups", "webhook_deliveries"})
}
