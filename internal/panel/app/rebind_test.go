package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/node/firewall"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func pickFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestRebindableHTTPMovesAndFreesOldPort(t *testing.T) {
	addr1 := pickFreeAddr(t)
	addr2 := pickFreeAddr(t)

	var current atomic.Value
	current.Store(addr1)

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	srv := newRebindableHTTP("test", handler, func(context.Context) string {
		return current.Load().(string)
	}, nil)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	// Wait for initial Sync to bind addr1.
	if err := srv.Sync(ctx); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	resp, err := http.Get("http://" + addr1)
	if err != nil {
		t.Fatalf("GET addr1: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("addr1 response: %d %q", resp.StatusCode, string(body))
	}

	// Switch target address and rebind synchronously.
	current.Store(addr2)
	if err := srv.Sync(ctx); err != nil {
		t.Fatalf("rebind sync: %v", err)
	}

	// Old port must be immediately bindable by another listener (e.g. nginx taking :2096).
	probe, err := net.Listen("tcp4", addr1)
	if err != nil {
		t.Fatalf("old addr %s still busy after Sync: %v", addr1, err)
	}
	_ = probe.Close()

	// New address must immediately serve HTTP requests.
	resp2, err := http.Get(fmt.Sprintf("http://%s", addr2))
	if err != nil {
		t.Fatalf("GET addr2: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != 200 || string(body2) != "ok" {
		t.Fatalf("addr2 response: %d %q", resp2.StatusCode, string(body2))
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error on cancel: %v", err)
	}
}

func TestConcurrentSyncUsesLatestBinding(t *testing.T) {
	b, c := pickFreeAddr(t), pickFreeAddr(t)
	if b == c {
		t.Skip("ephemeral port reused")
	}
	type key struct{}
	entered, release := make(chan struct{}), make(chan struct{})
	r := newRebindableHTTP("audit", http.NewServeMux(), func(ctx context.Context) string {
		if ctx.Value(key{}) == "older" {
			close(entered)
			<-release
			return b
		}
		return c
	}, nil)
	old := make(chan error, 1)
	go func() { old <- r.Sync(context.WithValue(context.Background(), key{}, "older")) }()
	<-entered
	newer := make(chan error, 1)
	go func() { newer <- r.Sync(t.Context()) }()
	close(release)
	oldErr := <-old
	err := <-newer
	if err != nil || oldErr != nil {
		t.Fatalf("sync failed: new=%v old=%v", err, oldErr)
	}
	if got := r.Addr(); got != c {
		t.Fatalf("want latest binding %s, got %s", c, got)
	}
	_ = r.srv.Close()
}

func TestProxyPublicationUsesLiveUpstreamsAfterCLIChanges(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "panel.db")
	open := func() *service.Service {
		t.Helper()
		st, err := store.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return service.New(st)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cli := open()
	must(cli.EnsureDefaults(ctx))
	set := func(key, value string) {
		t.Helper()
		must(cli.SetSetting(ctx, service.ActorCLI, key, value))
	}
	var addresses []string
	var held []net.Listener
	for range 4 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		must(err)
		held = append(held, ln)
		addresses = append(addresses, ln.Addr().String())
		t.Cleanup(func() { _ = ln.Close() })
	}
	for _, l := range held {
		must(l.Close())
	}
	oldSub, oldWeb, newSub, newWeb := addresses[0], addresses[1], addresses[2], addresses[3]
	set(service.SettingSubListen, oldSub)
	set(service.SettingWebListen, oldWeb)
	set(service.SettingSubDomain, "panel.example.test")
	set(service.SettingWebPath, "/panel/")
	live := open()
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	sub := newRebindableHTTP("subscriptions", h, live.EffectiveSubListen, nil)
	web := newRebindableHTTP("web", h, live.EffectiveWebListen, nil)
	live.SyncListeners = func(ctx context.Context) error { return syncHTTPPair(ctx, sub, web) }
	live.ProxyOnLocalNode = true
	live.BoundListenerAddr = func(key string) string {
		if key == service.SettingSubListen {
			return sub.Addr()
		}
		return web.Addr()
	}
	live.ReserveListener = func(key, addr string) (func(), error) {
		if key == service.SettingSubListen {
			return sub.Reserve(addr)
		}
		return web.Reserve(addr)
	}
	t.Cleanup(func() {
		for _, listener := range []*rebindableHTTP{sub, web} {
			if listener.srv != nil {
				_ = listener.srv.Close()
			}
		}
	})
	previous, err := live.PanelNginxConfig(ctx)
	must(err)
	if !strings.Contains(previous, oldSub) || !strings.Contains(previous, oldWeb) {
		t.Fatal("proxy did not start with the old upstreams")
	}
	blocker, err := net.Listen("tcp4", newWeb)
	must(err)
	if err := live.SetSetting(ctx, service.ActorCLI, service.SettingWebListen, newWeb); err == nil {
		t.Fatal("live setting accepted an occupied address")
	}
	if got, err := live.Setting(ctx, service.SettingWebListen, ""); err != nil || got != oldWeb {
		t.Fatalf("rejected update stored %q: %v", got, err)
	}
	must(blocker.Close())
	set(service.SettingSubListen, newSub)
	set(service.SettingWebListen, newWeb)
	blocker, err = net.Listen("tcp4", newWeb)
	must(err)
	defer blocker.Close()
	if conf, err := live.PanelNginxConfig(ctx); conf != "" || err == nil {
		t.Fatalf("nginx published an unavailable upstream: %v", err)
	}
	if conf, err := live.PanelCaddyConfig(ctx); conf != nil || err == nil {
		t.Fatalf("Caddy published an unavailable upstream: %v", err)
	}
	if states, err := live.LiveDesiredStates(ctx); states != nil || err == nil {
		t.Fatalf("AIO published an unavailable upstream: %v", err)
	}
	if sub.Addr() != oldSub || web.Addr() != oldWeb {
		t.Fatal("a partial switch retired a working listener")
	}
	assertServes := func(addrs ...string) {
		t.Helper()
		for _, addr := range addrs {
			resp, err := http.Get("http://" + addr)
			must(err)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("%s returned %d", addr, resp.StatusCode)
			}
		}
	}
	assertServes(oldSub, oldWeb)
	must(blocker.Close())
	local, err := live.EnsureLocalNode(ctx, service.NodeInput{Name: "Loopback", Domain: "panel.example.test"})
	must(err)
	states, err := live.LiveDesiredStates(ctx)
	must(err)
	if got := states[local.ID].Nginx + string(states[local.ID].Caddy); !strings.Contains(got, newSub) || !strings.Contains(got, newWeb) {
		t.Fatal("AIO did not render the new upstreams")
	}
	assertServes(newSub, newWeb)

	// AIO can reuse the former loopback port as the shared public port.
	_, port, err := net.SplitHostPort(newSub)
	must(err)
	must(live.SetSetting(ctx, service.ActorCLI, service.SettingSubPort, port))
	relocated := sub.Addr()
	if relocated == newSub || web.Addr() != newWeb {
		t.Fatal("public port change did not relocate the conflicting upstream")
	}
	public, err := net.Listen("tcp4", newSub)
	must(err)
	defer public.Close()
	states, err = live.LiveDesiredStates(ctx)
	must(err)
	if got := states[local.ID].Nginx + string(states[local.ID].Caddy); !strings.Contains(got, relocated) {
		t.Fatal("AIO proxy did not use the relocated upstream")
	}
	assertServes(relocated, newWeb)
	publicPort, err := strconv.Atoi(port)
	must(err)
	live.PortProbe = func(_ context.Context, host string, port int) service.PortProbeResult {
		if port == publicPort {
			return service.PortProbeResult{Owners: []service.PortOwner{{Host: host, Proc: "nginx", PID: 123}}}
		}
		return service.PortProbeResult{Free: true}
	}
	check := live.CheckPublicPort(ctx, service.SettingSubPort, "443", "")
	if !check.Available {
		t.Fatalf("check rejected the old proxy owning its port: %+v", check)
	}
	must(live.SetSetting(ctx, service.ActorCLI, service.SettingSubPort, "443"))
	changed, err := live.PanelNginxConfig(ctx)
	must(err)
	if !strings.Contains(changed, relocated) || !live.ProxyRebindPending() {
		t.Fatal("proxy did not first retarget its public port using the working upstream")
	}
	states, err = live.LiveDesiredStates(ctx)
	must(err)
	if got := states[local.ID].Nginx + string(states[local.ID].Caddy); !strings.Contains(got, relocated) {
		t.Fatal("AIO lost its serving upstream while the former public port remained open")
	}
	must(public.Close())
	changed, err = live.PanelNginxConfig(ctx)
	must(err)
	if !strings.Contains(changed, newSub) || live.ProxyRebindPending() {
		t.Fatal("proxy did not move to the intended upstream after its previous public port closed")
	}
	assertServes(newSub, newWeb)

	for _, change := range []struct {
		portKey, resetKey, resetValue, upstream string
		listener                                *rebindableHTTP
	}{
		{service.SettingSubPort, service.SettingSubAddress, "127.0.0.2", newSub, sub},
		{service.SettingWebPort, service.SettingWebPort, "443", newWeb, web},
	} {
		_, port, err := net.SplitHostPort(change.upstream)
		must(err)
		must(live.SetSetting(ctx, service.ActorCLI, change.portKey, port))
		oldUpstream := change.listener.Addr()
		if oldUpstream == change.upstream {
			t.Fatal("proxy did not relocate the upstream")
		}
		socket, err := net.Listen("tcp4", "0.0.0.0:"+port)
		must(err)
		t.Cleanup(func() { _ = socket.Close() })
		live.PortProbe = func(_ context.Context, host string, candidate int) service.PortProbeResult {
			if strconv.Itoa(candidate) == port {
				return service.PortProbeResult{Owners: []service.PortOwner{{Host: host, Proc: "nginx", PID: 123}}}
			}
			return service.PortProbeResult{Free: true}
		}
		must(live.SetSetting(ctx, service.ActorCLI, change.resetKey, change.resetValue))
		conf, err := live.PanelCaddyConfig(ctx)
		must(err)
		if !strings.Contains(string(conf), oldUpstream) || !live.ProxyRebindPending() {
			t.Fatal("Caddy did not use the active upstream while the former public socket remained open")
		}
		must(socket.Close())
		conf, err = live.PanelCaddyConfig(ctx)
		must(err)
		if !strings.Contains(string(conf), change.upstream) || live.ProxyRebindPending() {
			t.Fatal("Caddy did not switch to the intended upstream after the port was released")
		}
		assertServes(change.upstream)
		if change.resetKey == service.SettingSubAddress {
			must(live.SetSetting(ctx, service.ActorCLI, service.SettingSubPort, "443"))
			must(live.SetSetting(ctx, service.ActorCLI, service.SettingSubAddress, ""))
		}
	}
}

func TestPanelFirewallRestoresOnlyAppliedProxyPorts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &panelFirewallPorts{changed: make(chan struct{}, 1)}
	gateway := func() []firewall.Port { return []firewall.Port{{Port: 9443, Proto: "tcp"}} }
	results := make(chan []int, 1)
	go p.run(ctx, gateway, func(ports []firewall.Port) {
		var applied []int
		for _, port := range ports {
			applied = append(applied, port.Port)
		}
		results <- applied
	})
	expect := func(want ...int) {
		t.Helper()
		select {
		case got := <-results:
			if !slices.Equal(got, want) {
				t.Fatalf("firewall ports %v, want %v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("firewall did not apply current ports")
		}
	}
	p.update(nil)
	select {
	case got := <-results:
		t.Fatalf("firewall touched before a proxy config was applied: %v", got)
	case <-time.After(20 * time.Millisecond):
	}
	p.update([]firewall.Port{{Port: 443, Proto: "tcp"}})
	expect(443, 9443)
	// A periodic refresh still uses the installed config after a failed proxy publication.
	p.changed <- struct{}{}
	expect(443, 9443)
	p.update(nil)
	expect(9443)
}
