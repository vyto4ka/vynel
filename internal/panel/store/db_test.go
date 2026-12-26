package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestSQLiteURICleansPathBeforeEscaping(t *testing.T) {
	if got := SQLiteURI("parent/../panel#?.db"); got != "file:panel%23%3F.db" {
		t.Fatalf("SQLite URI = %q", got)
	}
}

func TestNodeSequenceSeedsFromHistoricalReferences(t *testing.T) {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		seed string
		want int64
	}{
		{"inventory", `INSERT INTO settings (key, value) VALUES ('node.inventory.123', '{}')`, 124},
		{"node access", `INSERT INTO group_access (group_id, kind, ref_id) VALUES (1, 'node', 123)`, 124},
		{"node exclusion", `INSERT INTO group_access (group_id, kind, ref_id) VALUES (1, 'node_exclude', 123)`, 124},
		{"user history is not scanned", `ALTER TABLE user_ips RENAME TO test_user_ips;
		ALTER TABLE user_node_daily RENAME TO test_user_node_daily;`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			p, err := goose.NewProvider(goose.DialectSQLite3, db, files)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.UpTo(ctx, 41); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO groups (id, name, created_at) VALUES (1, 'synthetic', 0)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, tc.seed); err != nil {
				t.Fatal(err)
			}
			if _, err := p.UpTo(ctx, 42); err != nil {
				t.Fatal(err)
			}
			node := &Node{Name: "new node", Code: "new"}
			if err := CreateNode(ctx, db, node); err != nil || node.ID != tc.want {
				t.Fatalf("new node ID = %d, want %d, error = %v", node.ID, tc.want, err)
			}
		})
	}
}

func TestUserSequenceIncludesHistoricalIDs(t *testing.T) {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for table, insert := range map[string]string{
		"user_traffic_hourly": "INSERT INTO user_traffic_hourly (user_id, hour) VALUES (?, 0)",
		"user_traffic_daily":  "INSERT INTO user_traffic_daily (user_id, day) VALUES (?, 0)",
		"user_node_daily":     "INSERT INTO user_node_daily (user_id, node_id, day) VALUES (?, 1, 0)",
		"user_ref_daily":      "INSERT INTO user_ref_daily (user_id, ref, day) VALUES (?, '', 0)",
		"user_ips":            "INSERT INTO user_ips (user_id, ip, node_id, first_at, last_at) VALUES (?, '192.0.2.1', 1, 0, 0)",
	} {
		t.Run(table, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			p, err := goose.NewProvider(goose.DialectSQLite3, db, files)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.UpTo(ctx, 36); err != nil {
				t.Fatal(err)
			}
			const oldID = 123
			if _, err := db.ExecContext(ctx, insert, oldID); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Up(ctx); err != nil {
				t.Fatal(err)
			}
			u := &User{Username: "alice", UUID: "uuid", SubToken: "token", ResetStrategy: "no", ClientType: "auto", Status: StatusActive}
			if err := CreateUser(ctx, db, u); err != nil {
				t.Fatal(err)
			}
			if u.ID <= oldID {
				t.Fatalf("new user ID %d must exceed historical ID %d", u.ID, oldID)
			}
		})
	}
}

func TestTxContextRoutesReadsAndWritesToOwnConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rollback := errors.New("rollback")
	err = st.TxContext(ctx, func(ctx context.Context, q DBTX) error {
		if err := SetSetting(ctx, st.DB, "test.key", "uncommitted"); err != nil {
			return err
		}
		got, ok, err := GetSetting(ctx, q, "test.key")
		if err != nil || !ok || got != "uncommitted" {
			t.Fatalf("transaction read %q, %v", got, err)
		}
		settings, err := AllSettings(ctx, st.DB)
		if err != nil || settings["test.key"] != got {
			t.Fatalf("pool read failed: %v", err)
		}
		if _, ok, err := GetSetting(ctx, st.DB, "test.key"); err != nil || !ok {
			t.Fatalf("row read failed: %v", err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if _, ok, err := GetSetting(ctx, st.DB, "test.key"); err != nil || ok {
		t.Fatalf("write survived rollback: %v", err)
	}
}

func TestDatabasePathWithReservedCharacters(t *testing.T) {
	dir := t.TempDir()
	seen := map[string]string{}
	for _, name := range []string{"plain", "panel#2", "panel#3", "panel%23"} {
		path := filepath.Join(dir, name, "panel.db")
		st, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("opening %q: %v", name, err)
		}
		var actual string
		if err := st.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if prev, ok := seen[actual]; ok {
			t.Errorf("%s and %s opened the same database", prev, name)
		}
		seen[actual] = name
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s/panel.db missing, opened %q instead", name, filepath.Base(actual))
		}
	}
}

func TestOpenRejectsAmbiguousLegacyDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "panel"), []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	if st, err := Open(t.Context(), filepath.Join(dir, "panel#2", "panel.db")); err == nil {
		st.Close()
		t.Fatal("opened empty database instead of reporting legacy path")
	}
}
