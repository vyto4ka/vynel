package store

import (
	"os"
	"path/filepath"
	"testing"
)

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
