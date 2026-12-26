package cli

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/usertransfer"
)

func TestUserTransferCLI(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	panel, err := store.Open(ctx, filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer panel.Close()
	run := func(args ...string) {
		t.Helper()
		cmd := newRootCommand()
		cmd.SetOut(io.Discard)
		cmd.SetArgs(append([]string{"admin", "--data-dir", dir, "user", "transfer"}, args...))
		if err := cmd.ExecuteContext(ctx); err != nil {
			t.Fatal(err)
		}
	}

	xuiPath := filepath.Join(dir, "x-ui.db")
	xui, err := sql.Open("sqlite", xuiPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = xui.ExecContext(ctx, `
		CREATE TABLE inbounds (settings TEXT);
		CREATE TABLE client_traffics (email TEXT, up INTEGER, down INTEGER);
		INSERT INTO inbounds VALUES ('{"clients":[{"email":"alice","id":"uuid-alice","subId":"synthetic-alice","enable":true}]}');
		INSERT INTO client_traffics VALUES ('alice', 200, 300);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := xui.Close(); err != nil {
		t.Fatal(err)
	}
	run("import-3xui", xuiPath)
	alice, err := store.GetUserByUsername(ctx, panel.DB, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if alice.TrafficUsedBytes != 500 {
		t.Errorf("imported traffic = %d, want 500", alice.TrafficUsedBytes)
	}
	if alice.SubToken != "synthetic-alice" {
		t.Fatal("default import did not preserve subId")
	}
	run("import-3xui", "--mode=upsert", "--reissue-tokens", xuiPath)
	reissued, err := store.GetUserByUsername(ctx, panel.DB, "alice")
	if err != nil || reissued.SubToken == "" || reissued.SubToken == alice.SubToken {
		t.Fatalf("explicit upsert did not reissue the token: %v", err)
	}
	run("import-3xui", "--mode=upsert", xuiPath)

	exportPath := filepath.Join(dir, "users.json")
	if err := os.WriteFile(exportPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(exportPath, 0o644); err != nil {
		t.Fatal(err)
	}
	run("export", exportPath)
	info, err := os.Stat(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("export permissions = %o, want 600", got)
	}
	b, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := usertransfer.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Users) != 1 || alice.SubToken == "" || f.Users[0].SubToken != alice.SubToken {
		t.Error("upsert with token reissue disabled changed the subscription link")
	}
}
