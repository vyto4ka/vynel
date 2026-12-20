package webapi

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

func TestCheckSettingPortAndSaveValidation(t *testing.T) {
	srv, svc, pw := newServer(t)
	if w := srv.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}

	// Anonymous call is rejected.
	anon, _, _ := newServer(t)
	if w := anon.do("GET", "/api/settings/check-port?key=sub.port&port=2096", "", false); w.Code != 401 {
		t.Fatalf("expected 401 for anon, got %d", w.Code)
	}

	// Unknown setting key is rejected with 400.
	if w := srv.do("GET", "/api/settings/check-port?key=sub.domain&port=443", "", false); w.Code != 400 {
		t.Fatalf("expected 400 for invalid key, got %d", w.Code)
	}

	// Reserved port 80 is unavailable; English localization works via ?lang=en.
	w80 := srv.do("GET", "/api/settings/check-port?key=sub.port&port=80&lang=en", "", false)
	if w80.Code != 200 {
		t.Fatalf("check-port 80: %d %s", w80.Code, w80.Body.String())
	}
	var r80 service.PortCheckResult
	if err := json.Unmarshal(w80.Body.Bytes(), &r80); err != nil {
		t.Fatal(err)
	}
	if r80.Available || !strings.Contains(strings.ToLower(r80.Reason), "http") {
		t.Fatalf("expected localized HTTP conflict for port 80, got %+v", r80)
	}

	// Live busy OS port: check-port reports unavailable and PUT /api/settings rejects it with 400.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busyPort := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	w := srv.do("GET", "/api/settings/check-port?key=sub.port&port="+busyPort, "", false)
	if w.Code != 200 {
		t.Fatalf("check-port busy: %d %s", w.Code, w.Body.String())
	}
	var rBusy service.PortCheckResult
	if err := json.Unmarshal(w.Body.Bytes(), &rBusy); err != nil {
		t.Fatal(err)
	}
	if rBusy.Available {
		t.Fatalf("busy port %s should be unavailable: %+v", busyPort, rBusy)
	}
	if w := srv.do("PUT", "/api/settings", `{"key":"sub.port","value":"`+busyPort+`"}`, true); w.Code != 400 {
		t.Fatalf("PUT busy sub.port expected 400, got %d %s", w.Code, w.Body.String())
	}

	// Port 2096 with free/own probe reports autoRelocate=true and saves cleanly;
	// GET /api/subscription reflects the updated endpoint port.
	svc.PortProbe = func(_ context.Context, _ string, _ int) service.PortProbeResult {
		return service.PortProbeResult{Free: true}
	}
	w = srv.do("GET", "/api/settings/check-port?key=sub.port&port=2096", "", false)
	if w.Code != 200 {
		t.Fatalf("check-port 2096: %d %s", w.Code, w.Body.String())
	}
	var r2096 service.PortCheckResult
	if err := json.Unmarshal(w.Body.Bytes(), &r2096); err != nil {
		t.Fatal(err)
	}
	if !r2096.Available || !r2096.AutoRelocate {
		t.Fatalf("expected available+autoRelocate for 2096: %+v", r2096)
	}

	if w := srv.do("PUT", "/api/settings", `{"key":"sub.port","value":"2096"}`, true); w.Code != 200 {
		t.Fatalf("PUT sub.port=2096 failed: %d %s", w.Code, w.Body.String())
	}
	w = srv.do("GET", "/api/subscription", "", false)
	if w.Code != 200 {
		t.Fatalf("GET /api/subscription: %d %s", w.Code, w.Body.String())
	}
	var subCfg struct {
		Endpoint struct {
			Port          string `json:"port"`
			EffectivePort int    `json:"effectivePort"`
			PanelShared   bool   `json:"panelShared"`
		} `json:"endpoint"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &subCfg); err != nil {
		t.Fatal(err)
	}
	if subCfg.Endpoint.Port != "2096" || subCfg.Endpoint.EffectivePort != 2096 || !subCfg.Endpoint.PanelShared {
		t.Fatalf("unexpected subscription endpoint: %+v", subCfg.Endpoint)
	}
}
