package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/ca"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func TestPrepareRestoreDBRejectsMigrationSource(t *testing.T) {
	for _, phase := range []string{"frozen", "committed"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "panel.db")
			st, err := store.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Tx(ctx, func(q store.DBTX) error {
				if err := store.FreezeWrites(ctx, q, "synthetic", time.Now().Add(time.Hour).Unix()); err != nil || phase == "frozen" {
					return err
				}
				_, err := q.ExecContext(ctx, `UPDATE migration_handoff SET phase='committed'`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			if err := prepareRestoreDB(path); err == nil || !strings.Contains(err.Error(), "cannot restore a "+phase+" migration source") {
				t.Fatalf("restore of %s snapshot returned %v", phase, err)
			}
		})
	}
}

func TestBackupRestore(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(src, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"alice", "bob"} {
		if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: n}); err != nil {
			t.Fatal(err)
		}
	}
	_ = svc.SetSetting(ctx, service.ActorCLI, service.SettingSubDomain, "nl.example.com")
	authority, err := ca.LoadOrCreate(filepath.Join(src, "ca"))
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	meta, err := Create(ctx, st, src, "test", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Users != 2 || meta.Domain != "nl.example.com" {
		t.Fatalf("meta %+v", meta)
	}
	archive := filepath.Join(t.TempDir(), FileName(meta, nil2utc()))
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Into an empty directory, then over existing data (moved aside, not deleted).
	for i, dst := range []string{t.TempDir(), src} {
		if i == 1 {
			st.Close()
		}
		lock, err := lockRestoreDir(dst)
		if err != nil {
			t.Fatal(err)
		}
		_, _, busy := Restore(archive, dst, "")
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(busy, errRestoreBusy) {
			t.Fatalf("concurrent restore returned %v", busy)
		}
		m, aside, err := Restore(archive, dst, "")
		if err != nil {
			t.Fatal(err)
		}
		if m.Users != 2 || (i == 0) != (aside == "") {
			t.Fatalf("restore %d: %+v aside=%q", i, m, aside)
		}
		st2, err := store.Open(ctx, filepath.Join(dst, "panel.db"))
		if err != nil {
			t.Fatal(err)
		}
		us, err := service.New(st2).Users(ctx, store.UserFilter{})
		st2.Close()
		if err != nil || len(us) != 2 {
			t.Fatalf("users after restore: %v %d", err, len(us))
		}
		ca2, err := ca.LoadOrCreate(filepath.Join(dst, "ca"))
		if err != nil || ca2.Fingerprint() != authority.Fingerprint() {
			t.Fatalf("CA not restored: %v", err)
		}
	}
}

func TestRestoreRejectsBadArchives(t *testing.T) {
	dir := t.TempDir()
	write := func(files map[string]string) string {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for name, body := range files {
			_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = gz.Close()
		p := filepath.Join(t.TempDir(), "x.tar.gz")
		_ = os.WriteFile(p, buf.Bytes(), 0o600)
		return p
	}
	if _, _, err := Restore(write(map[string]string{"panel.db": "x"}), dir, ""); err == nil {
		t.Fatal("archive without meta.json accepted")
	}
	if _, _, err := Restore(write(map[string]string{"meta.json": `{"format":1}`}), dir, ""); err == nil {
		t.Fatal("archive without panel.db accepted")
	}
	src := filepath.Join(t.TempDir(), "panel.db")
	st, err := store.Open(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	validDB, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Restore(write(map[string]string{"meta.json": `{"format":1}`, "panel.db": string(validDB), "ca/../../evil": "x"}), dir, ""); err != nil {
		t.Fatal(err) // the odd entry is ignored, nothing escapes
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil")); err == nil {
		t.Fatal("wrote outside the data directory")
	}
	prevDB, err := os.ReadFile(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalidDB := range []string{"", "incomplete database"} {
		if _, _, err := Restore(write(map[string]string{"meta.json": `{"format":1}`, "panel.db": invalidDB}), dir, ""); err == nil {
			t.Fatal("replaced a working panel with an invalid database")
		}
	}
	archive := write(map[string]string{"meta.json": `{"format":1}`, "panel.db": "replacement"})
	body, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)-8] ^= 1 // corrupt the gzip CRC after the tar end marker
	if err := os.WriteFile(archive, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Restore(archive, dir, ""); !errors.Is(err, gzip.ErrChecksum) {
		t.Fatalf("restore with corrupt checksum: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "panel.db")); err != nil || !bytes.Equal(b, prevDB) {
		t.Fatalf("previous database changed after corrupt backup: %v", err)
	}
}

func TestInstallSnapshotPreservesEachPreviousDatabase(t *testing.T) {
	dir := t.TempDir()
	putDB := func(dir, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "panel.db"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	putDB(dir, "before")
	prevDirs := []string{}
	for _, contents := range []string{"first", "second"} {
		stage := t.TempDir()
		putDB(stage, contents)
		aside, err := installSnapshot(stage, dir)
		if err != nil || aside == "" {
			t.Fatalf("restore %s: recovery dir %q, err %v", contents, aside, err)
		}
		prevDirs = append(prevDirs, aside)
	}
	for i, want := range []string{"before", "first"} {
		got, err := os.ReadFile(filepath.Join(prevDirs[i], "panel.db"))
		if err != nil || string(got) != want {
			t.Fatalf("previous database %d: %q, %v", i, got, err)
		}
	}
}

func TestInstallSnapshotRollsBackOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"panel.db", "panel.db-wal", "panel.db-shm", "panel.db-journal"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "ca"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := installSnapshot(t.TempDir(), dir); err == nil {
		t.Fatal("expected rename of absent staged database to fail")
	}
	names, err := os.ReadDir(dir)
	if err != nil || len(names) != 5 {
		t.Fatalf("files after failed restore: %v, %v", names, err)
	}
	for _, entry := range names {
		if entry.IsDir() && entry.Name() == "ca" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil || string(b) != entry.Name() {
			t.Fatalf("restored %s: %q, %v", entry.Name(), b, err)
		}
	}
}

func nil2utc() *time.Location { return time.UTC }

// An encrypted backup (backup.password): an age file that needs the password to inspect and
// restore, and restores like a plain one with it.
func TestEncryptedBackup(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(src, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.LoadOrCreate(filepath.Join(src, "ca")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(ctx, st, src, "test", &buf); err != nil {
		t.Fatal(err)
	}
	enc, err := Encrypt(buf.Bytes(), "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc, []byte("SQLite format")) || bytes.Contains(enc, []byte("meta.json")) {
		t.Fatal("the encrypted backup shows its content")
	}
	archive := filepath.Join(t.TempDir(), "b.tar.gz"+EncryptedExt)
	if err := os.WriteFile(archive, enc, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _ := IsEncrypted(archive); !ok {
		t.Fatal("not recognized as encrypted")
	}
	if _, err := InspectFile(archive, ""); !errors.Is(err, ErrPasswordNeeded) {
		t.Fatalf("no password: %v", err)
	}
	if _, err := InspectFile(archive, "wrong password"); err == nil {
		t.Fatal("wrong password accepted")
	}
	dst := t.TempDir()
	if _, _, err := Restore(archive, dst, "wrong password"); err == nil {
		t.Fatal("restore with a wrong password")
	}
	m, _, err := Restore(archive, dst, "correct horse")
	if err != nil || m.Users != 1 {
		t.Fatalf("restore: %v %+v", err, m)
	}
	if _, err := os.Stat(filepath.Join(dst, "panel.db")); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dst, ".restore-plain-*")); len(left) != 0 {
		t.Fatalf("decrypted copy left behind: %v", left)
	}
}

func TestMigrationBackupStripsRemoteNodesAndKeepsLocalState(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(src, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWebDefaults(ctx); err != nil {
		t.Fatal(err)
	}

	setupRes, err := svc.SetupAllInOne(ctx, service.ActorCLI, service.SetupInput{
		NodeName:  "Нидерланды",
		Country:   "nl",
		Domain:    "vpn.example.com",
		SubDomain: "sub.example.com",
		Email:     "ops@example.com",
		VPNIP:     "198.51.100.10",
		SubIP:     "198.51.100.11",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.SetAdminCredentials(ctx, service.ActorCLI, "chief"); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		service.SettingSubPrefix:     "/my-sub/",
		service.SettingGatewayListen: "127.0.0.1:10443",
		service.SettingWebPath:       "/secretpath99/",
		service.SettingWebAddress:    "198.51.100.11",
		service.SettingGatewayAddr:   "198.51.100.10:9443",
		service.SettingGatewaySNI:    "gw-old.internal",
		service.SettingBotToken:      "123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef",
		service.SettingBotAdmins:     `[{"id":42,"name":"Admin"}]`,
		"bot.alert_state":            `{"2":{"msg":99}}`,
	} {
		if err := svc.SetSetting(ctx, service.ActorCLI, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SetLoginMode(ctx, service.ActorCLI, service.ModeLink); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSessionPaths(ctx, service.ActorCLI, true); err != nil {
		t.Fatal(err)
	}

	alice, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	aliceSubBefore, err := svc.SubscriptionURL(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}

	remoteNode, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{
		Name:    "Германия",
		Country: "de",
		Domain:  "de.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyNodeConfig(ctx, service.ActorCLI, remoteNode.ID, service.NodeConfigApplyInput{
		TemplateID:        "vless-reality-selfsteal",
		GrantDefaultGroup: true,
	}); err != nil {
		t.Fatal(err)
	}
	oldCA, err := ca.LoadOrCreate(filepath.Join(src, "ca"))
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	meta, err := CreateWithOptions(ctx, st, src, "v1.2.3", &buf, CreateOptions{Migration: true})
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Migration || meta.Nodes != 1 || meta.Users != 1 {
		t.Fatalf("unexpected migration meta: %+v", meta)
	}
	fname := FileName(meta, nil2utc())
	if len(fname) < len("vynel-migration-") || fname[:len("vynel-migration-")] != "vynel-migration-" {
		t.Fatalf("expected vynel-migration-* filename, got %q", fname)
	}

	// Source panel must remain untouched (remote node still present on the old server).
	liveNodes, err := svc.Nodes(ctx)
	if err != nil || len(liveNodes) != 2 {
		t.Fatalf("live nodes changed: %v len=%d", err, len(liveNodes))
	}

	archive := filepath.Join(t.TempDir(), fname)
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	info, err := InspectSetup(ctx, archive, "")
	if err != nil {
		t.Fatalf("InspectSetup: %v", err)
	}
	if info.Mode != "aio" || info.Domain != "vpn.example.com" || info.SubDomain != "sub.example.com" ||
		info.Email != "ops@example.com" || info.NodeName != "Нидерланды" || info.Country != "NL" ||
		info.AdminLogin != "chief" || info.LoginMode != "link" || !info.SessionPaths ||
		info.SubPrefix != "/my-sub/" || info.WebPath != "/secretpath99/" || !info.HasBot || info.RemoteNodes != 0 ||
		info.GatewayListen != "127.0.0.1:10443" {
		t.Fatalf("InspectSetup mismatch: %+v", info)
	}

	dst := t.TempDir()
	if _, _, err := Restore(archive, dst, ""); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// Migration archive omits old CA so the new server generates a fresh CA.
	newCA, err := ca.LoadOrCreate(filepath.Join(dst, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	if newCA.Fingerprint() == oldCA.Fingerprint() {
		t.Fatal("expected fresh CA fingerprint on new server after migration restore")
	}

	st2, err := store.Open(ctx, filepath.Join(dst, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := service.New(st2)

	restoredNodes, err := svc2.Nodes(ctx)
	if err != nil || len(restoredNodes) != 1 || !restoredNodes[0].Local {
		t.Fatalf("expected only local node after migration restore: err=%v nodes=%+v", err, restoredNodes)
	}
	addrs, err := svc2.Addresses(ctx, restoredNodes[0].ID)
	if err != nil || len(addrs) != 0 {
		t.Fatalf("expected old server addresses cleared on local node: err=%v addrs=%+v", err, addrs)
	}
	inbounds, err := svc2.NodeInbounds(ctx, restoredNodes[0].ID)
	if err != nil || len(inbounds) != 1 {
		t.Fatalf("expected local node inbound preserved: err=%v inbounds=%+v", err, inbounds)
	}
	if inbounds[0].ListenAddressID != nil || inbounds[0].EgressAddressID != nil {
		t.Fatalf("expected old IP bindings cleared on local inbound: %+v", inbounds[0])
	}
	if inbounds[0].Values["REALITY_PRIVATE_KEY"] != setupRes.Inbound.Values["REALITY_PRIVATE_KEY"] {
		t.Fatal("Reality private key of local node was not preserved")
	}

	aliceAfter, err := svc2.UserByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	aliceSubAfter, err := svc2.SubscriptionURL(ctx, aliceAfter)
	if err != nil {
		t.Fatal(err)
	}
	if aliceAfter.UUID != alice.UUID || aliceAfter.SubToken != alice.SubToken || aliceSubAfter != aliceSubBefore {
		t.Fatalf("user or subscription link changed: before=(%s,%s,%s) after=(%s,%s,%s)",
			alice.UUID, alice.SubToken, aliceSubBefore, aliceAfter.UUID, aliceAfter.SubToken, aliceSubAfter)
	}
	if svc2.BotToken(ctx) == "" {
		t.Fatal("Telegram bot token was not preserved")
	}
	admins, err := svc2.BotAdmins(ctx)
	if err != nil || len(admins) != 1 || admins[0].ID != 42 {
		t.Fatalf("Telegram bot admins not preserved: %v %+v", err, admins)
	}
	for _, clearedKey := range []string{"bot.alert_state", "web.address", "sub.address", "gateway.addr", "gateway.sni"} {
		if v, _ := svc2.Setting(ctx, clearedKey, ""); v != "" {
			t.Fatalf("expected server-specific setting %s cleared, got %q", clearedKey, v)
		}
	}
}

func TestInspectSetupPanelOnlyEncrypted(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(src, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		service.SettingWebDomain:   "panel.example.com",
		service.SettingSubDomain:   "sub.example.com",
		service.SettingCaddyEmail:  "root@example.com",
		service.SettingGatewayAddr: "198.51.100.10:10443",
	} {
		if err := svc.SetSetting(ctx, service.ActorCLI, k, v); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if _, err := Create(ctx, st, src, "test", &buf); err != nil {
		t.Fatal(err)
	}
	enc, err := Encrypt(buf.Bytes(), "secret-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "panel.tar.gz.age")
	if err := os.WriteFile(archive, enc, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectSetup(ctx, archive, ""); !errors.Is(err, ErrPasswordNeeded) {
		t.Fatalf("expected ErrPasswordNeeded, got %v", err)
	}
	info, err := InspectSetup(ctx, archive, "secret-pass-123")
	if err != nil {
		t.Fatalf("InspectSetup encrypted: %v", err)
	}
	if info.Mode != "panel" || info.Domain != "panel.example.com" || info.SubDomain != "sub.example.com" ||
		info.Email != "root@example.com" || info.GatewayListen != ":10443" {
		t.Fatalf("unexpected panel SetupInfo: %+v", info)
	}
}

func TestInspectSetupDetectsUnavailableGatewayIP(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	type gatewayCase struct {
		name, address, want string
		missing             bool
	}
	cases := []gatewayCase{
		{"old host", "[2001:0db8:0:0:0:0:0:7]:10443", "[2001:db8::7]:10443", true},
		{"loopback", "127.0.0.2:10443", "127.0.0.2:10443", false},
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		host, _, _ := strings.Cut(addr.String(), "/")
		if ip := net.ParseIP(host); ip != nil && ip.IsGlobalUnicast() {
			listen := net.JoinHostPort(ip.String(), "10443")
			cases = append(cases, gatewayCase{"this host", listen, listen, false})
			break
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.SetSetting(ctx, st.DB, service.SettingGatewayListen, tc.address); err != nil {
				t.Fatal(err)
			}
			var data bytes.Buffer
			if _, err := Create(ctx, st, dir, "test", &data); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "backup.tar.gz")
			if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := InspectSetup(ctx, path, "")
			if err != nil {
				t.Fatal(err)
			}
			if info.GatewayListen != tc.want || info.GatewayIPMissing != tc.missing {
				t.Fatalf("got %q, missing=%v, want %q, missing=%v", info.GatewayListen, info.GatewayIPMissing, tc.want, tc.missing)
			}
		})
	}
}

func TestBackupMigrationKeepRemoteNodesCertsAndPauseBot(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(src, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	if err := svc.EnsureDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetupAllInOne(ctx, service.ActorCLI, service.SetupInput{
		NodeName: "NL", Country: "NL", Domain: "vpn.example.com", SubDomain: "sub.example.com",
		VPNIP: "198.51.100.10", SubIP: "198.51.100.11",
	}); err != nil {
		t.Fatal(err)
	}
	remote, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{
		Name: "DE", Country: "DE", Domain: "de.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		service.SettingGatewayListen: "198.51.100.10:10443",
		service.SettingGatewayAddr:   "198.51.100.10:10443",
		service.SettingGatewaySNI:    "gw-keepme.internal",
		service.SettingWebAddress:    "198.51.100.11",
		service.SettingSubAddress:    "198.51.100.11",
		"migrate.token":              `{"hash":"secret"}`,
	} {
		if err := svc.SetSetting(ctx, service.ActorCLI, k, v); err != nil {
			t.Fatal(err)
		}
	}
	oldCA, err := ca.LoadOrCreate(filepath.Join(src, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	// Create real certs + account key + a placeholder domain (which must be skipped).
	writeCert := func(rel, content string) {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCert("web/tls/_account/acme-v02.key", "ACCKEY")
	writeCert("web/tls/sub.example.com/fullchain.pem", "REAL-CHAIN")
	writeCert("web/tls/sub.example.com/privkey.pem", "REAL-KEY")
	writeCert("web/tls/placeholder.example.com/fullchain.pem", "FAKE-CHAIN")
	writeCert("web/tls/placeholder.example.com/privkey.pem", "FAKE-KEY")
	writeCert("web/tls/placeholder.example.com/placeholder", "")
	writeCert("node/web/tls/vpn.example.com/fullchain.pem", "AIO-CHAIN")
	writeCert("node/web/tls/vpn.example.com/privkey.pem", "AIO-KEY")

	secret, _, err := svc.CreateMigrationToken(ctx, service.ActorCLI, service.MigrationTokenInput{KeepRemoteNodes: true, IncludeCerts: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyMigrationPull(ctx, secret); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	meta, err := CreateWithOptions(ctx, st, src, "v1.2.3", &buf, CreateOptions{
		Migration:       true,
		KeepRemoteNodes: true,
		IncludeCerts:    true,
		PauseBot:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Migration || !meta.KeepRemoteNodes || !meta.HasCerts || meta.Nodes != 2 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	// Source panel must not have bot.paused set.
	if v, _ := svc.Setting(ctx, "bot.paused", ""); v != "" {
		t.Fatalf("source panel mutated: bot.paused=%q", v)
	}

	archive := filepath.Join(t.TempDir(), "panel-move.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := InspectSetup(ctx, archive, "")
	if err != nil {
		t.Fatal(err)
	}
	if info.RemoteNodes != 1 || info.GatewayListen != ":10443" || info.GatewayIPMissing || !info.Meta.HasCerts || !info.Meta.KeepRemoteNodes {
		t.Fatalf("InspectSetup mismatch: %+v", info)
	}

	dst := t.TempDir()
	// Pre-populate existing cert store in dst to verify backup into aside.
	if err := os.MkdirAll(filepath.Join(dst, "web", "tls", "old.example.com"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "web", "tls", "old.example.com", "fullchain.pem"), []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, aside, err := Restore(archive, dst, "")
	if err != nil {
		t.Fatal(err)
	}
	if aside == "" {
		t.Fatal("expected previous TLS directory moved to aside")
	}
	if b, err := os.ReadFile(filepath.Join(aside, "web", "tls", "old.example.com", "fullchain.pem")); err != nil || string(b) != "OLD" {
		t.Fatalf("old TLS cert not preserved in aside: %q %v", b, err)
	}

	newCA, err := ca.LoadOrCreate(filepath.Join(dst, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	if newCA.Fingerprint() != oldCA.Fingerprint() {
		t.Fatal("expected internal CA preserved when KeepRemoteNodes is true")
	}

	// Real certs restored, placeholder skipped.
	if b, err := os.ReadFile(filepath.Join(dst, "web", "tls", "sub.example.com", "fullchain.pem")); err != nil || string(b) != "REAL-CHAIN" {
		t.Fatalf("web cert not restored: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "web", "tls", "_account", "acme-v02.key")); err != nil || string(b) != "ACCKEY" {
		t.Fatalf("acme account key not restored: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "node", "web", "tls", "vpn.example.com", "fullchain.pem")); err != nil || string(b) != "AIO-CHAIN" {
		t.Fatalf("node cert not restored: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "web", "tls", "placeholder.example.com")); !os.IsNotExist(err) {
		t.Fatalf("placeholder cert should not be archived: %v", err)
	}

	st2, err := store.Open(ctx, filepath.Join(dst, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := service.New(st2)

	nodes, err := svc2.Nodes(ctx)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("expected local + remote node preserved: %v %+v", err, nodes)
	}
	foundRemote := false
	for _, n := range nodes {
		if n.ID == remote.ID && !n.Local {
			foundRemote = true
		}
		if n.Local {
			addrs, _ := svc2.Addresses(ctx, n.ID)
			if len(addrs) != 0 {
				t.Fatalf("expected local node addresses cleared, got %+v", addrs)
			}
		}
	}
	if !foundRemote {
		t.Fatal("remote node missing after KeepRemoteNodes migration")
	}
	if v, _ := svc2.Setting(ctx, service.SettingGatewaySNI, ""); v != "gw-keepme.internal" {
		t.Fatalf("expected gateway.sni preserved, got %q", v)
	}
	if v, _ := svc2.Setting(ctx, "bot.paused", ""); v != "true" {
		t.Fatalf("expected bot.paused=true in snapshot, got %q", v)
	}
	for _, clearedKey := range []string{"bot.alert_state", "web.address", "sub.address", "gateway.addr", "migrate.token"} {
		if v, _ := svc2.Setting(ctx, clearedKey, ""); v != "" {
			t.Fatalf("expected %s cleared, got %q", clearedKey, v)
		}
	}
}
