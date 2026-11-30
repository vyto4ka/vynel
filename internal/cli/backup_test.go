package cli

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestAdminBackupMigrationAndInspectShell(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetupAllInOne(ctx, service.ActorCLI, service.SetupInput{
		NodeName:  "Финляндия",
		Country:   "fi",
		Domain:    "fi.example.com",
		SubDomain: "sub.example.com",
		Email:     "admin@example.com",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{
		Name:    "Германия",
		Country: "de",
		Domain:  "de.example.com",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	outArchive := filepath.Join(t.TempDir(), "migration.tar.gz")
	root := newRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"admin", "--data-dir", dataDir, "backup", "--migration", "-o", outArchive})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("admin backup --migration: %v (%s)", err, out.String())
	}
	if !strings.Contains(out.String(), "1 users, 1 nodes") {
		t.Fatalf("unexpected backup output: %s", out.String())
	}

	root2 := newRootCommand()
	var envBuf bytes.Buffer
	root2.SetOut(&envBuf)
	root2.SetErr(&envBuf)
	root2.SetArgs([]string{"restore", "--inspect-shell", outArchive})
	if err := root2.ExecuteContext(ctx); err != nil {
		t.Fatalf("restore --inspect-shell: %v (%s)", err, envBuf.String())
	}

	parsed, err := exec.Command("bash", "-c", `set -eu; eval "$1"; printf '%s|%s|%s|%s|%s|%s|%s' "$BACKUP_MODE" "$BACKUP_DOMAIN" "$BACKUP_SUB_DOMAIN" "$BACKUP_COUNTRY" "$BACKUP_MIGRATION" "$BACKUP_REMOTE_NODES" "$BACKUP_USERS"`, "_", envBuf.String()).Output()
	if err != nil {
		t.Fatalf("bash eval: %v", err)
	}
	if got, want := string(parsed), "aio|fi.example.com|sub.example.com|FI|1|0|1"; got != want {
		t.Fatalf("inspect-shell = %q, want %q", got, want)
	}
}
