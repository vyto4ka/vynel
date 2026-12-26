package webapi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

// The panel's own users/export and users/import: the file of one panel lands in another.
func TestUsersExportImportRoundTrip(t *testing.T) {
	src, svc, pw := newServer(t)
	if w := src.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}
	for _, name := range []string{"alice", "bob"} {
		if _, err := svc.CreateUser(t.Context(), service.ActorCLI, service.CreateUserInput{Username: name}); err != nil {
			t.Fatal(err)
		}
	}
	empty := src.do("GET", "/api/users/export?search=synthetic-no-match", "", false)
	if empty.Code != 200 || !strings.Contains(empty.Body.String(), `"users":[]`) {
		t.Fatalf("filtered export: %d %s", empty.Code, empty.Body.String())
	}
	emptyImport := src.do("POST", "/api/users/import", `{"file":`+empty.Body.String()+`}`, true)
	if emptyImport.Code != 200 || !strings.Contains(emptyImport.Body.String(), `"total":0`) {
		t.Fatalf("empty import: %d %s", emptyImport.Code, emptyImport.Body.String())
	}

	w := src.do("GET", "/api/users/export", "", false)
	if w.Code != 200 {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.Bytes()

	dst, _, pw2 := newServer(t)
	if w := dst.do("POST", "/api/login", `{"login":"boss","password":"`+pw2+`"}`, true); w.Code != 200 {
		t.Fatal("login dst")
	}

	// A third panel, not logged in, gets nothing.
	anon, _, _ := newServer(t)
	if w := anon.do("GET", "/api/users/export", "", false); w.Code != 401 {
		t.Fatalf("no session: %d", w.Code)
	}

	payload, _ := json.Marshal(map[string]any{"file": json.RawMessage(body), "mode": "skip", "reissueTokens": false})
	w = dst.do("POST", "/api/users/import", string(payload), true)
	if w.Code != 200 {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	var rep struct {
		Total, Created int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil || rep.Created != 2 || rep.Total != 2 {
		t.Fatalf("report: %v (%s)", err, w.Body.String())
	}

	// Re-import skips (mode: skip); a junk file is a 400.
	w = dst.do("POST", "/api/users/import", string(payload), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"skipped":2`) {
		t.Fatalf("re-import: %d %s", w.Code, w.Body.String())
	}
	w = dst.do("POST", "/api/users/import", `{"file": "not json"}`, true)
	if w.Code != 400 {
		t.Fatalf("junk file: %d %s", w.Code, w.Body.String())
	}

	// Bulk actions on imported users.
	w = dst.do("GET", "/api/users", "", false)
	var list []User
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("expected 2 users on dst, got %d", len(list))
	}
	bulkPayload, _ := json.Marshal(map[string]any{
		"ids":    []int64{list[0].ID, list[1].ID},
		"action": "disable",
	})
	w = dst.do("POST", "/api/users/bulk", string(bulkPayload), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"done":2`) {
		t.Fatalf("bulk disable: %d %s", w.Code, w.Body.String())
	}
}

// A browser or script may send "file" as either a JSON object or a JSON-encoded string.
// Also verifies importing a 3x-ui export into group "3x" while preserving subToken.
func TestUsersImportStringFileAnd3xGroup(t *testing.T) {
	srv, svc, pw := newServer(t)
	if w := srv.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}
	exportJSON := `{
		"meta": {"format": 1, "createdAt": 1700000000, "source": "3x-ui", "users": 1},
		"users": [{
			"username": "alice",
			"uuid": "11111111-1111-1111-1111-111111111111",
			"subToken": "xuiSubToken99",
			"status": "active",
			"groups": ["3x"]
		}]
	}`
	payload, _ := json.Marshal(map[string]any{
		"file":          exportJSON, // string-encoded JSON, as older UI builds sent
		"mode":          "skip",
		"reissueTokens": false,
		"createGroups":  true,
		"withTraffic":   true,
	})
	w := srv.do("POST", "/api/users/import", string(payload), true)
	if w.Code != 200 {
		t.Fatalf("string-encoded file import failed: %d %s", w.Code, w.Body.String())
	}
	var rep struct {
		Total         int      `json:"total"`
		Created       int      `json:"created"`
		CreatedGroups []string `json:"createdGroups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if rep.Total != 1 || rep.Created != 1 || len(rep.CreatedGroups) != 1 || rep.CreatedGroups[0] != "3x" {
		t.Fatalf("unexpected report: %+v", rep)
	}

	u, err := svc.UserByUsername(t.Context(), "alice")
	if err != nil {
		t.Fatalf("user alice missing: %v", err)
	}
	if u.SubToken != "xuiSubToken99" {
		t.Fatalf("subToken not preserved: got %q", u.SubToken)
	}
	groupIDs, err := svc.UserGroupIDs(t.Context(), u.ID)
	if err != nil || len(groupIDs) != 1 {
		t.Fatalf("user groups: %v %v", groupIDs, err)
	}
	g, err := svc.GroupByName(t.Context(), "3x")
	if err != nil || g.ID != groupIDs[0] {
		t.Fatalf("expected group 3x (id %d), got %+v (%v)", groupIDs[0], g, err)
	}
}

// End-to-end check: run utils/export-3xui.py on a synthetic 3x-ui SQLite DB, import the resulting
// JSON via POST /api/users/import, and verify group "3x", subToken, and custom sub.port 2096 URL.
func TestUsersImportFromExport3xuiScript(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	script := filepath.Join("..", "..", "..", "utils", "export-3xui.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("missing script %s: %v", script, err)
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "x-ui.db")
	st, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(t.Context(), `
CREATE TABLE inbounds (id INTEGER PRIMARY KEY, settings TEXT);
CREATE TABLE client_traffics (email TEXT, up INTEGER, down INTEGER);
INSERT INTO inbounds (settings) VALUES ('{"clients":[
  {"id":"22222222-2222-2222-2222-222222222222","email":"ivan","subId":"legacy3xSubId77","enable":true,"totalGB":10737418240,"limitIp":2}
]}');
INSERT INTO client_traffics VALUES ('ivan', 1200, 3400);
`)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(dir, "3x-users.json")
	cmd := exec.CommandContext(t.Context(), py, script, dbPath, "-o", outPath, "--group", "3x")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("export-3xui.py failed: %v\n%s", err, string(out))
	}
	exported, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}

	srv, svc, pw := newServer(t)
	svc.PortProbe = func(_ context.Context, _ string, _ int) service.PortProbeResult {
		return service.PortProbeResult{Free: true}
	}
	if w := srv.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}
	if err := svc.SetSetting(t.Context(), service.ActorCLI, service.SettingSubDomain, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetting(t.Context(), service.ActorCLI, service.SettingSubPort, "2096"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSetting(t.Context(), service.ActorCLI, service.SettingSubPrefix, "/sub/"); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(map[string]any{
		"file":          json.RawMessage(exported),
		"mode":          "skip",
		"reissueTokens": false,
		"createGroups":  true,
		"withTraffic":   true,
	})
	w := srv.do("POST", "/api/users/import", string(payload), true)
	if w.Code != 200 {
		t.Fatalf("import exported 3x-ui JSON: %d %s", w.Code, w.Body.String())
	}

	u, err := svc.UserByUsername(t.Context(), "ivan")
	if err != nil {
		t.Fatalf("user ivan missing: %v", err)
	}
	if u.SubToken != "legacy3xSubId77" {
		t.Fatalf("subToken = %q, want legacy3xSubId77", u.SubToken)
	}
	if u.TrafficUsedBytes != 4600 {
		t.Fatalf("traffic = %d, want 4600", u.TrafficUsedBytes)
	}
	g, err := svc.GroupByName(t.Context(), "3x")
	if err != nil {
		t.Fatalf("group 3x missing: %v", err)
	}
	gids, err := svc.UserGroupIDs(t.Context(), u.ID)
	if err != nil || len(gids) != 1 || gids[0] != g.ID {
		t.Fatalf("ivan groups = %v, want [%d] (%v)", gids, g.ID, err)
	}
	link, err := svc.SubscriptionURL(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	if link != "https://sub.example.com:2096/sub/legacy3xSubId77" {
		t.Fatalf("SubscriptionURL = %q, want https://sub.example.com:2096/sub/legacy3xSubId77", link)
	}
}
