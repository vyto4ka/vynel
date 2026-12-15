package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
