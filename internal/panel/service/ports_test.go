package service

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

func reserveFreeTCPPort(t *testing.T) (port int, release func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	return p, func() { _ = ln.Close() }
}

func TestSubPortEmptyDefaultsTo443(t *testing.T) {
	f := newFixture(t)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, ""); err != nil {
		t.Fatalf("clear sub.port: %v", err)
	}
	p, err := f.s.SubPort(f.ctx)
	if err != nil || p != 443 {
		t.Fatalf("SubPort() = %d, %v; want 443", p, err)
	}
	u := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "alice"}))
	link := must(f.s.SubscriptionURL(f.ctx, u))
	if !strings.HasPrefix(link, "https://sub.example.com/s/") {
		t.Fatalf("SubscriptionURL = %q, want default 443 without :port", link)
	}
	nginxConf := must(f.s.PanelNginxConfig(f.ctx))
	if !strings.Contains(nginxConf, "listen 443 ssl http2;") {
		t.Fatalf("PanelNginxConfig missing listen 443 ssl http2:\n%s", nginxConf)
	}
	if !strings.Contains(nginxConf, "proxy_set_header Host $http_host;") {
		t.Fatalf("PanelNginxConfig should forward $http_host:\n%s", nginxConf)
	}
	caddyConf := must(f.s.PanelCaddyConfig(f.ctx))
	if len(caddyConf) == 0 {
		t.Fatal("PanelCaddyConfig empty")
	}
}

func TestEffectiveListenersRelocateOn2096And2097(t *testing.T) {
	f := newFixture(t)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := f.s.EffectiveSubListen(f.ctx); got != DefaultSubListen {
		t.Fatalf("default EffectiveSubListen = %q, want %q", got, DefaultSubListen)
	}
	if got := f.s.EffectiveWebListen(f.ctx); got != DefaultWebListen {
		t.Fatalf("default EffectiveWebListen = %q, want %q", got, DefaultWebListen)
	}

	// Setting sub.port = 2096 must move the internal sub listener off 127.0.0.1:2096.
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, "2096"); err != nil {
		t.Fatal(err)
	}
	if got := f.s.EffectiveSubListen(f.ctx); got != "127.0.0.1:12096" {
		t.Fatalf("EffectiveSubListen on sub.port=2096 = %q, want 127.0.0.1:12096", got)
	}
	nginxConf := must(f.s.PanelNginxConfig(f.ctx))
	if !strings.Contains(nginxConf, "listen 2096 ssl http2;") {
		t.Fatalf("expected public listen 2096 ssl http2:\n%s", nginxConf)
	}
	if !strings.Contains(nginxConf, "proxy_pass http://127.0.0.1:12096;") {
		t.Fatalf("expected relocated upstream 127.0.0.1:12096:\n%s", nginxConf)
	}

	// Setting web.port = 2097 must also relocate web.listen off 127.0.0.1:2097.
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingWebPort, "2097"); err != nil {
		t.Fatal(err)
	}
	if got := f.s.EffectiveWebListen(f.ctx); got != "127.0.0.1:12097" {
		t.Fatalf("EffectiveWebListen on web.port=2097 = %q, want 127.0.0.1:12097", got)
	}
}

func TestSubPort8443RelocatesRealityFallback(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "sub.example.com")
	f.nginxNode(t, n)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, "8443"); err != nil {
		t.Fatal(err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatalf("unexpected desired state problems: %v", ds.Problems)
	}
	if !strings.Contains(ds.Nginx, "listen 8443 ssl http2;") {
		t.Fatalf("expected public listen 8443 ssl http2:\n%s", ds.Nginx)
	}
	if strings.Contains(ds.Nginx, "listen 127.0.0.1:8443 ") {
		t.Fatalf("loopback fallback 127.0.0.1:8443 must be relocated when sub.port=8443:\n%s", ds.Nginx)
	}
	if !strings.Contains(ds.Nginx, "listen 127.0.0.1:18443 ") {
		t.Fatalf("expected relocated loopback fallback 127.0.0.1:18443:\n%s", ds.Nginx)
	}
	var xcfg struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if err := json.Unmarshal(ds.Config, &xcfg); err != nil {
		t.Fatal(err)
	}
	foundTarget := false
	for _, in := range xcfg.Inbounds {
		ss, _ := in["streamSettings"].(map[string]any)
		rs, _ := ss["realitySettings"].(map[string]any)
		if rs != nil {
			if target, _ := rs["target"].(string); target == "127.0.0.1:18443" {
				foundTarget = true
			}
			if target, _ := rs["target"].(string); target == "127.0.0.1:8443" {
				t.Fatalf("reality target was not relocated from 127.0.0.1:8443: %v", rs)
			}
		}
	}
	if !foundTarget {
		t.Fatalf("expected reality inbound with target 127.0.0.1:18443 in config:\n%s", string(ds.Config))
	}
}

func TestSetSettingValidatesPublicPorts(t *testing.T) {
	f := newFixture(t)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingGatewayListen, ":9443"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0", "-1", "65536", "abc", "80", "9443", "10085", "2019"} {
		if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, bad); err == nil {
			t.Errorf("SetSetting(sub.port, %q) succeeded, expected validation error", bad)
		}
	}
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPort, "2096"); err != nil {
		t.Fatalf("SetSetting(sub.port, 2096): %v", err)
	}
}

func TestCheckPublicPortLiveAndEdgeCases(t *testing.T) {
	f := newFixture(t)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingGatewayListen, ":9443"); err != nil {
		t.Fatal(err)
	}

	// Current default port (443) reports Current=true, Available=true.
	r := f.s.CheckPublicPort(f.ctx, SettingSubPort, "443", "")
	if !r.Available || !r.Current || r.Port != 443 {
		t.Fatalf("current 443: %+v", r)
	}

	// Reserved ports are rejected before probing the OS.
	for _, reserved := range []string{"80", "9443", "10085", "2019"} {
		rr := f.s.CheckPublicPort(f.ctx, SettingSubPort, reserved, "")
		if rr.Available {
			t.Fatalf("reserved port %s reported available: %+v", reserved, rr)
		}
	}

	// Live OS probe: free port.
	freePort, releaseFree := reserveFreeTCPPort(t)
	releaseFree()
	rFree := f.s.CheckPublicPort(f.ctx, SettingSubPort, strconv.Itoa(freePort), "")
	if !rFree.Available || rFree.Port != freePort {
		t.Fatalf("free port %d: %+v", freePort, rFree)
	}

	// Live OS probe: busy port held by an open listener.
	busyPort, releaseBusy := reserveFreeTCPPort(t)
	defer releaseBusy()
	rBusy := f.s.CheckPublicPort(f.ctx, SettingSubPort, strconv.Itoa(busyPort), "")
	if rBusy.Available {
		t.Fatalf("busy port %d reported available: %+v", busyPort, rBusy)
	}

	// Auto-relocation for internal loopback port 2096 when held by our own process on 127.0.0.1.
	f.s.PortProbe = func(_ context.Context, _ string, _ int) PortProbeResult {
		return PortProbeResult{
			Free:  false,
			Owner: "vynel (pid 123, 127.0.0.1:2096)",
			Owners: []PortOwner{{
				Addr: "127.0.0.1:2096",
				Host: "127.0.0.1",
				Proc: "vynel",
				PID:  os.Getpid(),
			}},
		}
	}
	r2096Own := f.s.CheckPublicPort(f.ctx, SettingSubPort, "2096", "")
	if !r2096Own.Available || !r2096Own.AutoRelocate {
		t.Fatalf("2096 held by own loopback listener should auto-relocate: %+v", r2096Own)
	}

	// Port 2096 held by a foreign process (e.g. 3x-ui on 0.0.0.0:2096) must be reported busy.
	f.s.PortProbe = func(_ context.Context, _ string, _ int) PortProbeResult {
		return PortProbeResult{
			Free:  false,
			Owner: "x-ui (pid 999, 0.0.0.0:2096)",
			Owners: []PortOwner{{
				Addr: "0.0.0.0:2096",
				Host: "0.0.0.0",
				Proc: "x-ui",
				PID:  999,
			}},
		}
	}
	r2096Foreign := f.s.CheckPublicPort(f.ctx, SettingSubPort, "2096", "")
	if r2096Foreign.Available || !strings.Contains(r2096Foreign.Owner, "x-ui") {
		t.Fatalf("2096 held by foreign x-ui must be unavailable: %+v", r2096Foreign)
	}

	// Sharing port with web.port when sub.port switches to web.port.
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingWebPort, "2087"); err != nil {
		t.Fatal(err)
	}
	f.s.PortProbe = func(_ context.Context, _ string, _ int) PortProbeResult {
		return PortProbeResult{
			Free:   false,
			Owner:  "nginx (pid 200, 0.0.0.0:2087)",
			Owners: []PortOwner{{Addr: "0.0.0.0:2087", Host: "0.0.0.0", Proc: "nginx", PID: 200}},
		}
	}
	rShared := f.s.CheckPublicPort(f.ctx, SettingSubPort, "2087", "")
	if !rShared.Available || !rShared.Shared {
		t.Fatalf("port shared with web.port should be available+shared: %+v", rShared)
	}
}

func TestUnknownSocketOwnersAreForeign(t *testing.T) {
	for _, owners := range [][]PortOwner{nil, {{Host: "::1"}}, {{Host: "::1", PID: os.Getpid() + 1}}} {
		if !hasForeignOwner(owners, false) || !hasForeignOwner(owners, true) {
			t.Fatalf("unknown socket ownership accepted: %+v", owners)
		}
	}
	if hasForeignOwner([]PortOwner{{Host: "::1", PID: os.Getpid()}}, true) {
		t.Fatal("own IPv6 socket was marked foreign")
	}
}

func TestMissingSocketInspectorDoesNotReportEmptyPort(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if owners, inspected := matchingSSOwners(t.Context(), "", 443); inspected || len(owners) != 0 {
		t.Fatalf("missing inspector reported a successful scan: %+v", owners)
	}
}

func TestIPv6LoopbackUpstreamCanRelocate(t *testing.T) {
	f := newFixture(t)
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	host, port, err := net.SplitHostPort(l.Addr().String())
	must0(t, err)
	must0(t, store.SetSetting(f.ctx, f.s.Store().DB, SettingSubListen, l.Addr().String()))
	f.s.Invalidate()
	f.s.PortProbe = func(context.Context, string, int) PortProbeResult {
		return PortProbeResult{Owners: []PortOwner{{Host: host, PID: os.Getpid()}}}
	}
	result := f.s.CheckPublicPort(f.ctx, SettingSubPort, port, host)
	if !result.Available || !result.AutoRelocate {
		t.Fatalf("IPv6 loopback is not recognized as the panel's own upstream: %+v", result)
	}
}

func TestChangingAddressChecksReservedPortAtNewBind(t *testing.T) {
	for _, keys := range [][2]string{{SettingSubAddress, SettingSubPort}, {SettingWebAddress, SettingWebPort}} {
		f := newFixture(t)
		must0(t, f.s.SetSetting(f.ctx, ActorCLI, keys[0], "192.0.2.1"))
		must0(t, f.s.SetSetting(f.ctx, ActorCLI, keys[1], "2019"))
		if err := f.s.SetSetting(f.ctx, ActorCLI, keys[0], "127.0.0.1"); err == nil {
			t.Fatalf("%s allowed moving to a reserved loopback port", keys[0])
		}
	}
}
