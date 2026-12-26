// Package app assembles the panel process: store, service, CA, reconciler, node gateway and,
// with --with-node, an in-process node agent.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyto4ka/vynel/internal/certs"
	"github.com/vyto4ka/vynel/internal/node/agent"
	"github.com/vyto4ka/vynel/internal/node/caddy"
	"github.com/vyto4ka/vynel/internal/node/firewall"
	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/node/nginx"
	"github.com/vyto4ka/vynel/internal/panel/bot"
	"github.com/vyto4ka/vynel/internal/panel/ca"
	"github.com/vyto4ka/vynel/internal/panel/gateway"
	"github.com/vyto4ka/vynel/internal/panel/reconciler"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/subscription"
	"github.com/vyto4ka/vynel/internal/panel/webapi"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/ready"
	"github.com/vyto4ka/vynel/internal/update"
	"github.com/vyto4ka/vynel/internal/vycheck"
	"github.com/vyto4ka/vynel/internal/warp"
	"github.com/vyto4ka/vynel/internal/xray"
)

// Config configures the panel process.
type Config struct {
	DataDir       string
	GatewayListen string // e.g. :9443
	GatewayAddr   string // public host:port for join tokens; stored in settings when set
	WithNode      bool
	LocalNode     service.NodeInput
	Xray          xray.Binary
	CaddyBin      string
	NginxBin      string
	WWWDir        string // nginx's public files; "" = under DataDir (tests)
	TuneSysctl    bool
	Firewall      bool // manage nftables (`vynel firewall on|off` decides whether rules are loaded)
	Version       string
	Commit        string
	Log           *slog.Logger
}

// Panel is a running panel (exposed for tests).
type Panel struct {
	Service       *service.Service
	CA            *ca.CA
	Reconciler    *reconciler.Reconciler
	Gateway       *gateway.Server
	Subscriptions *subscription.Handler
	Web           *webapi.Server
	Bot           *bot.Bot
	SNI           string
	LocalNode     *agent.Agent
}

// Open prepares everything without starting network listeners.
func Open(ctx context.Context, cfg Config) (*Panel, func(), error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, nil, err
	}
	st, err := store.Open(ctx, filepath.Join(cfg.DataDir, "panel.db"))
	if err != nil {
		return nil, nil, err
	}
	svc := service.New(st)
	paused, err := store.WritesPaused(ctx, st.DB)
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	if !paused {
		if err := svc.EnsureDefaults(ctx); err != nil {
			st.Close()
			return nil, nil, err
		}
		if err := svc.EnsureWebDefaults(ctx); err != nil {
			st.Close()
			return nil, nil, err
		}
	}
	authority, err := ca.LoadOrCreate(filepath.Join(cfg.DataDir, "ca"))
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	sni, err := svc.Setting(ctx, service.SettingGatewaySNI, "")
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	if sni == "" && !paused {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		sni = "gw-" + hex.EncodeToString(b) + ".internal"
		if err := svc.SetSetting(ctx, service.ActorSystem, service.SettingGatewaySNI, sni); err != nil {
			st.Close()
			return nil, nil, err
		}
	}
	for _, setting := range [][2]string{{service.SettingGatewayAddr, cfg.GatewayAddr}, {service.SettingGatewayListen, cfg.GatewayListen}} {
		key, value := setting[0], setting[1]
		if value != "" && !paused {
			cur, _ := svc.Setting(ctx, key, "")
			if cur != value {
				if err := svc.SetSetting(ctx, service.ActorSystem, key, value); err != nil {
					st.Close()
					return nil, nil, err
				}
			}
		}
	}
	rec := reconciler.New(svc, cfg.Log.With("component", "reconciler"))
	svc.OnChange = rec.Notify
	svc.NodeConnected = rec.Connected
	svc.WarpProvision = nodeWarpProvision(rec)
	svc.WarpCheck = nodeWarpCheck(rec)
	svc.NodeInventoryFetch = nodeInventoryFetch(rec)
	svc.NodeVycheckStart = nodeVycheckStart(rec)
	svc.NodeVycheckCancel = nodeVycheckCancel(rec)

	geoDir := filepath.Join(cfg.DataDir, "geo")
	sysAssetDir := cfg.Xray.AssetDir
	if sysAssetDir == "" {
		sysAssetDir = "/usr/local/share/xray"
	}
	if err := svc.InitGeoStore(geoDir, sysAssetDir); err != nil {
		cfg.Log.Warn("geostore init", "err", err)
	}
	testerBin := cfg.Xray
	testerBin.AssetDir = geoDir

	p := &Panel{Service: svc, CA: authority, Reconciler: rec, SNI: sni,
		Gateway:       gateway.New(svc, authority, rec, sni, cfg.Log.With("component", "gateway")),
		Subscriptions: subscription.NewHandler(svc, cfg.Log.With("component", "subscriptions"))}
	p.Bot = bot.New(bot.Config{Service: svc, DataDir: cfg.DataDir, Version: cfg.Version, Connected: rec.Connected,
		Log: cfg.Log.With("component", "bot"), API: os.Getenv("VYNEL_TELEGRAM_API")}) // own Bot API server / proxy if api.telegram.org is blocked
	p.Web = webapi.New(webapi.Config{Service: svc, DataDir: cfg.DataDir, CAFingerprint: authority.Fingerprint, Connected: rec.Connected,
		Version: cfg.Version, Commit: cfg.Commit, Log: cfg.Log.With("component", "web"), Bot: p.Bot, NodeAction: nodeAction(rec),
		UpdateStatus: rec.UpdateStatus, CertStatus: rec.CertStatus, RenewCerts: nodeRenewCerts(rec),
		SwitchNodes: switchRemoteNodes(svc, rec.Command), XrayTest: xrayTester(testerBin)})
	if st := update.LocalStatus(); st != nil {
		_ = svc.RecordUpdateStatus(ctx, 0, st)
	}
	return p, func() { st.Close() }, nil
}

// nodeWarpProvision asks a connected node to register a Cloudflare WARP account (or bind WARP+).
func nodeWarpProvision(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, transport, licenseKey string, existing *warp.Credentials) (*warp.Credentials, error) {
	return func(ctx context.Context, nodeID int64, transport, licenseKey string, existing *warp.Credentials) (*warp.Credentials, error) {
		payload, _ := json.Marshal(map[string]any{"transport": transport, "licenseKey": licenseKey, "existing": existing})
		cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_WARP_PROVISION, Payload: payload})
		if err != nil {
			return nil, err
		}
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		var creds warp.Credentials
		if err := json.Unmarshal([]byte(res.Detail), &creds); err != nil {
			return nil, fmt.Errorf("parse warp provision result: %w", err)
		}
		return &creds, nil
	}
}

// nodeWarpCheck runs a live cdn-cgi/trace check through a node's WARP tunnel.
func nodeWarpCheck(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, req warp.CheckRequest) (*warp.CheckResult, error) {
	return func(ctx context.Context, nodeID int64, req warp.CheckRequest) (*warp.CheckResult, error) {
		payload, _ := json.Marshal(req)
		cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_WARP_CHECK, Payload: payload})
		if err != nil {
			return nil, err
		}
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		var out warp.CheckResult
		if err := json.Unmarshal([]byte(res.Detail), &out); err != nil {
			return nil, fmt.Errorf("parse warp check result: %w", err)
		}
		return &out, nil
	}
}

func nodeInventoryFetch(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64) (*inventory.Snapshot, error) {
	return func(ctx context.Context, nodeID int64) (*inventory.Snapshot, error) {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_INVENTORY})
		if err != nil {
			return nil, err
		}
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		var snap inventory.Snapshot
		if err := json.Unmarshal([]byte(res.Detail), &snap); err != nil {
			return nil, fmt.Errorf("parse node inventory: %w", err)
		}
		return &snap, nil
	}
}

func nodeVycheckStart(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, req vycheck.Request) error {
	return func(ctx context.Context, nodeID int64, req vycheck.Request) error {
		payload, err := json.Marshal(req)
		if err != nil {
			return err
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_VYCHECK_START, Payload: payload})
		if err != nil {
			return err
		}
		if res.Error != "" {
			return errors.New(res.Error)
		}
		return nil
	}
}

func nodeVycheckCancel(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, runID string) error {
	return func(ctx context.Context, nodeID int64, runID string) error {
		payload, _ := json.Marshal(vycheck.CancelRequest{RunID: runID})
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_VYCHECK_CANCEL, Payload: payload})
		if err != nil {
			return err
		}
		if res.Error != "" {
			return errors.New(res.Error)
		}
		return nil
	}
}

func localGeoFetcher(svc *service.Service) agent.GeoFetcher {
	return func(ctx context.Context, name, sha string) (io.ReadCloser, error) {
		rc, _, err := svc.OpenGeoAsset(ctx, name, sha)
		return rc, err
	}
}

// xrayTester lets this server's Xray read a config before the panel hands it to nodes; nil when
// the panel has no Xray of its own (a panel without a local node).
func xrayTester(bin xray.Binary) func(ctx context.Context, cfg []byte) error {
	if bin.Path == "" {
		return nil
	}
	if _, err := os.Stat(bin.Path); err != nil {
		return nil
	}
	return bin.Test
}

// nodeRenewCerts asks a connected node to force-renew one domain (or all when domain is empty).
func nodeRenewCerts(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, domain string) (string, error) {
	return func(ctx context.Context, nodeID int64, domain string) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute+15*time.Second)
		defer cancel()
		res, err := rec.Command(cctx, nodeID, &nodev1.Command{Action: nodev1.Command_ACTION_RENEW_CERTS, Domain: domain})
		switch {
		case errors.Is(err, reconciler.ErrNotConnected):
			return "", errors.New("нода не на связи")
		case err != nil:
			return "", err
		case res.Error != "":
			return "", errors.New(res.Error)
		}
		return res.Detail, nil
	}
}

// switchRemoteNodes tells connected external nodes to update panel.json to gatewayAddr and restart
// so they reconnect to the moved panel without manual SSH intervention.
func switchRemoteNodes(svc *service.Service, command func(context.Context, int64, *nodev1.Command) (*nodev1.CommandResult, error)) func(ctx context.Context, gatewayAddr string) (int, []string) {
	return func(ctx context.Context, gatewayAddr string) (int, []string) {
		nodes, err := svc.Nodes(ctx)
		if err != nil {
			return 0, []string{"node list unavailable"}
		}
		completed, err := svc.SwitchedNodes(ctx)
		if err != nil {
			return 0, []string{"switch history unavailable"}
		}
		payload, _ := json.Marshal(map[string]string{"addr": gatewayAddr})
		var (
			mu       sync.Mutex
			wg       sync.WaitGroup
			switched = len(completed)
			failed   []string
		)
		for _, n := range nodes {
			if n.Local || !n.Enabled || n.CertSerial == "" {
				continue
			}
			if completed[n.ID] {
				continue
			}
			wg.Add(1)
			go func(id int64, code string) {
				defer wg.Done()
				cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
				defer cancel()
				res, err := command(cctx, id, &nodev1.Command{
					Action:  nodev1.Command_ACTION_SET_PANEL,
					Payload: payload,
				})
				if err == nil && res != nil && res.Error == "" {
					saveCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					err = svc.MarkNodeSwitched(saveCtx, id)
					finish()
				}
				mu.Lock()
				defer mu.Unlock()
				if err != nil || res == nil || res.Error != "" {
					failed = append(failed, code)
					return
				}
				switched++
			}(n.ID, n.Code)
		}
		wg.Wait()
		slices.Sort(failed)
		return switched, failed
	}
}

// nodeAction runs the panel's node actions through the node's live session.
func nodeAction(rec *reconciler.Reconciler) func(ctx context.Context, nodeID int64, action string) (string, error) {
	commands := map[string]nodev1.Command_Action{
		"xray": nodev1.Command_ACTION_RESTART_XRAY, "caddy": nodev1.Command_ACTION_RESTART_CADDY,
		"service": nodev1.Command_ACTION_RESTART_AGENT, "reboot": nodev1.Command_ACTION_REBOOT, "update": nodev1.Command_ACTION_UPDATE,
	}
	return func(ctx context.Context, nodeID int64, action string) (string, error) {
		if action == "resync" {
			if err := rec.Resync(nodeID); err != nil {
				return "", errors.New("нода не на связи")
			}
			return "конфиг отправляется заново", nil
		}
		cmd, ok := commands[action]
		if !ok {
			return "", fmt.Errorf("unknown action %q", action)
		}
		c := &nodev1.Command{Action: cmd}
		if cmd == nodev1.Command_ACTION_UPDATE {
			// Nodes update to the release the panel follows, so the panel and its nodes run one version.
			src := update.LoadSource()
			c.Release, c.Ref = src.Release, src.Ref
			rec.ClearUpdateStatus(nodeID)
		}
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		res, err := rec.Command(ctx, nodeID, c)
		switch {
		case errors.Is(err, reconciler.ErrNotConnected):
			return "", errors.New("нода не на связи")
		case err != nil:
			return "", err
		case res.Error != "":
			return "", errors.New(res.Error)
		}
		return res.Detail, nil
	}
}

// The restored installation must not accept traffic or run workers before confirmation.
func waitForHandoff(ctx context.Context, svc *service.Service, dataDir string, probe func(context.Context) bool) error {
	_, _, phase, err := store.Handoff(ctx, svc.Store().DB)
	if err != nil || phase != "standby" {
		return err
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ready.Serve(wait, dataDir, "vynel-standby", probe) }()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			if err == nil {
				return ctx.Err()
			}
			return err
		case <-tick.C:
			_, _, phase, err = store.Handoff(ctx, svc.Store().DB)
			if err != nil {
				return err
			}
			if phase != "standby" {
				svc.Invalidate()
				return nil
			}
		}
	}
}

// Run runs the panel until ctx ends.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	p, closeFn, err := Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeFn()
	_, _, phase, err := store.Handoff(ctx, p.Service.Store().DB)
	if err != nil {
		return err
	}
	var standby atomic.Bool
	standby.Store(phase == "standby")
	guard := func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if standby.Load() {
				http.Error(w, "migration in progress", http.StatusServiceUnavailable)
				return
			}
			handler.ServeHTTP(w, r)
		})
	}
	gatewayReady, siteReady := make(chan struct{}), make(chan struct{})
	p.Gateway.Ready = func() { close(gatewayReady) }
	siteStarted := sync.OnceFunc(func() { close(siteReady) })
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 16) // one slot per runner: a failing runner never blocks
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil && ctx.Err() == nil {
				errs <- fmt.Errorf("%s: %w", name, err)
			}
		}()
	}
	subHTTP := newRebindableHTTP("subscriptions", guard(p.Subscriptions), p.Service.EffectiveSubListen, cfg.Log.With("component", "subscriptions"))
	webHTTP := newRebindableHTTP("web panel", guard(p.Web), p.Service.EffectiveWebListen, cfg.Log.With("component", "web"))
	p.Service.ReserveListener = func(key, addr string) (func(), error) {
		if key == service.SettingSubListen {
			return subHTTP.Reserve(addr)
		}
		return webHTTP.Reserve(addr)
	}
	p.Service.SyncListeners = func(settings context.Context) error {
		return syncHTTPPair(settings, subHTTP, webHTTP)
	}
	p.Service.BoundListenerAddr = func(key string) string {
		if key == service.SettingSubListen {
			return subHTTP.Addr()
		}
		return webHTTP.Addr()
	}
	p.Service.ProxyOnLocalNode = cfg.WithNode
	panelWebKick := make(chan struct{}, 1)
	rebindAfterProxyApply := func() {
		if p.Service.ProxyRebindPending() {
			select {
			case panelWebKick <- struct{}{}:
			default:
			}
		}
	}
	prevOnChange := p.Service.OnChange
	p.Service.OnChange = func() {
		if prevOnChange != nil {
			prevOnChange()
		}
		select {
		case panelWebKick <- struct{}{}:
		default:
		}
	}
	var fw *firewall.Manager
	var trustedVPN func() []string // set once the local node exists
	if cfg.Firewall {
		fw = &firewall.Manager{Log: cfg.Log.With("component", "firewall"), Trusted: func() []string {
			ips := p.Service.WebSessionIPs(ctx)
			if acc, err := p.Service.GatewayAccess(ctx); err == nil {
				ips = append(ips, acc.IPs...)
			}
			if trustedVPN != nil {
				ips = append(ips, trustedVPN()...)
			}
			return ips
		}}
	}
	var updateProxyPorts func([]firewall.Port)
	if fw != nil && !cfg.WithNode {
		ports := &panelFirewallPorts{changed: make(chan struct{}, 1)}
		updateProxyPorts = ports.update
		gw := gatewayPorts(ctx, p.Service, cfg.GatewayListen)
		run("firewall", func() error {
			ports.run(ctx, gw, func(ports []firewall.Port) {
				if err := fw.Sync(ctx, ports); err != nil {
					cfg.Log.Warn("firewall sync", "err", err)
				}
			})
			return nil
		})
	}
	decoySeed, _ := p.Service.Setting(ctx, service.SettingDecoySeed, "")
	if cfg.WithNode {
		node, err := p.Service.EnsureLocalNode(ctx, cfg.LocalNode)
		if err != nil {
			return err
		}
		a, err := agent.New(agent.Config{
			DataDir: filepath.Join(cfg.DataDir, "node"), Xray: cfg.Xray, Version: cfg.Version,
			Log: cfg.Log.With("component", "local-node"), Dial: LocalDialer(ctx, p.Reconciler, node.ID),
			FetchGeo: localGeoFetcher(p.Service), Ready: siteStarted,
			CaddyBin: cfg.CaddyBin, NginxBin: cfg.NginxBin, WWWDir: cfg.WWWDir, DecoySeed: decoySeed, TuneSysctl: cfg.TuneSysctl,
			Firewall: fw, ExtraPorts: gatewayPorts(ctx, p.Service, cfg.GatewayListen),
		})
		if err != nil {
			return err
		}
		defer a.Close()
		p.LocalNode = a
		trustedVPN = a.TrustedIPs
		p.Service.SelfCertStatus = a.CertStatus
		p.Service.SelfCertRenew = a.ForceRenewCerts
		cfg.Log.Info("local node enabled", "node", node.Code)
		run("local node", func() error { return a.Run(ctx) })
	} else if web := filepath.Join(cfg.DataDir, "web"); (&nginx.Manager{Bin: cfg.NginxBin}).Available() {
		// No local node: the panel runs nginx itself for the subscription and panel domains.
		m := &nginx.Manager{Bin: cfg.NginxBin, DataDir: web, WWWDir: cfg.WWWDir, DecoySeed: decoySeed, Log: cfg.Log.With("component", "nginx"),
			CaddyStorage: filepath.Join(web, "caddy", "caddy")}
		if err := m.Init(); err != nil {
			return err
		}
		defer m.Close()
		// The «Ноды» page shows this server's certificates: read them from the same manager.
		p.Service.SelfCertStatus = func(domain string) (certs.Status, bool) {
			st, err := m.Certs.Status(domain)
			return st, err == nil
		}
		p.Service.SelfCertRenew = m.ForceRenewCerts
		run("nginx", func() error {
			return panelNginxLoop(ctx, p.Service, m, panelWebKick, func(conf string) {
				if updateProxyPorts != nil {
					updateProxyPorts(firewall.NginxPorts(conf))
				}
				siteStarted()
				rebindAfterProxyApply()
			}, cfg.Log)
		})
	} else {
		// Without nginx (not installed yet): Caddy, as before.
		m := &caddy.Manager{Bin: cfg.CaddyBin, DataDir: web, DecoySeed: decoySeed, Log: cfg.Log.With("component", "caddy")}
		defer m.Close()
		run("caddy", func() error {
			return panelCaddyLoop(ctx, p.Service, m, panelWebKick, func(conf []byte) {
				if updateProxyPorts != nil {
					updateProxyPorts(firewall.CaddyPorts(conf))
				}
				siteStarted()
				rebindAfterProxyApply()
			}, cfg.Log)
		})
	}
	// Requests can read the certificate callbacks as soon as the listeners start.
	// Initialize the local node or web server above before exposing the service.
	geoStart := make(chan struct{})
	if !standby.Load() {
		close(geoStart)
	}
	run("geo files", func() error {
		select {
		case <-ctx.Done():
			return nil
		case <-geoStart:
		}
		if err := store.CheckWrites(ctx, p.Service.Store().DB); err == nil {
			p.Service.EnsureGeoFiles(ctx)
		}
		return nil
	})
	run("reconciler", func() error { return p.Reconciler.Run(ctx) })
	run("webhooks", func() error { return p.Service.RunWebhooks(ctx) })
	run("gateway", func() error { return p.Gateway.Serve(ctx, cfg.GatewayListen) })
	run("subscriptions", func() error { return subHTTP.Run(ctx) })
	run("readiness", func() error {
		if err := subHTTP.Sync(ctx); err != nil {
			return err
		}
		if err := webHTTP.Sync(ctx); err != nil {
			return err
		}
		for _, started := range []<-chan struct{}{gatewayReady, siteReady} {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-started:
			}
		}
		probe := func(c context.Context) bool {
			if p.Service.Store().DB.PingContext(c) != nil {
				return false
			}
			return p.LocalNode == nil || p.LocalNode.Healthy(c)
		}
		if standby.Load() {
			if err := waitForHandoff(ctx, p.Service, cfg.DataDir, probe); err != nil {
				return err
			}
			standby.Store(false)
			close(geoStart)
			p.Reconciler.Notify()
		}
		return ready.Serve(ctx, cfg.DataDir, "vynel", probe)
	})
	run("web", func() error { return webHTTP.Run(ctx) })
	run("bot", func() error { return p.Bot.Run(ctx) })
	run("web sessions", func() error { p.Service.WebSessionsLoop(ctx, 5*time.Second); return nil })
	cfg.Log.Info("panel started", "data", cfg.DataDir, "gateway", cfg.GatewayListen)
	select {
	case <-ctx.Done():
	case err = <-errs:
		cancel()
	}
	wg.Wait()
	return err
}

// gatewayPorts is the node gateway port for the firewall: open to the nodes' addresses only,
// to everyone while a new node may join (service.GatewayAccess).
func gatewayPorts(ctx context.Context, svc *service.Service, listen string) func() []firewall.Port {
	return func() []firewall.Port {
		ps := firewall.ListenPort(listen, "node gateway")
		if len(ps) == 0 {
			return nil
		}
		acc, err := svc.GatewayAccess(ctx)
		if err != nil || acc.Open {
			return ps
		}
		ps[0].From, ps[0].Restricted = acc.IPs, true
		return ps
	}
}

// LocalDialer connects an in-process agent to the reconciler.
func LocalDialer(ctx context.Context, rec *reconciler.Reconciler, nodeID int64) agent.Dialer {
	return func(dctx context.Context) (agent.Conn, error) {
		panelEnd, nodeEnd := reconciler.Pipe(dctx)
		go func() {
			_ = rec.Serve(nodeID, panelEnd)
			nodeEnd.Close()
		}()
		return nodeEnd, nil
	}
}

// panelNginxLoop keeps the panel's own nginx in line with the subscription and panel settings
// and renews its certificates.
// panelFirewallPorts tracks installed proxy configurations while a new one cannot be bound.
type panelFirewallPorts struct {
	applied atomic.Pointer[[]firewall.Port]
	changed chan struct{}
}

func (p *panelFirewallPorts) update(ports []firewall.Port) {
	if len(ports) == 0 && p.applied.Load() == nil {
		return
	}
	p.applied.Store(&ports)
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

func (p *panelFirewallPorts) run(ctx context.Context, gateway func() []firewall.Port, syncPorts func([]firewall.Port)) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		if applied := p.applied.Load(); applied != nil {
			syncPorts(append(slices.Clone(*applied), gateway()...))
		}
		select {
		case <-ctx.Done():
			return
		case <-p.changed:
		case <-tick.C:
		}
	}
}

func panelNginxLoop(ctx context.Context, svc *service.Service, m *nginx.Manager, kick <-chan struct{}, onApplied func(string), log *slog.Logger) error {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	certKick := make(chan struct{}, 1)
	lastConf, lastErr := "\x00", ""
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-certKick:
			case <-time.After(time.Minute):
			}
			if err := m.RenewCerts(ctx); err != nil {
				log.Warn("panel certificates", "err", err)
			}
		}
	}()
	for {
		conf, err := svc.PanelNginxConfig(ctx)
		if err == nil {
			err = m.Apply(ctx, conf)
		}
		if err == nil && conf != lastConf {
			lastConf = conf
			if onApplied != nil {
				onApplied(conf)
			}
			select {
			case certKick <- struct{}{}:
			default:
			}
		}
		if err != nil && err.Error() != lastErr {
			log.Error("panel nginx", "err", err)
		}
		lastErr = ""
		if err != nil {
			lastErr = err.Error()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-kick:
		case <-t.C:
		}
	}
}

// panelCaddyLoop keeps the panel's own Caddy in line with the subscription settings.
func panelCaddyLoop(ctx context.Context, svc *service.Service, m *caddy.Manager, kick <-chan struct{}, onApplied func([]byte), log *slog.Logger) error {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	lastConf, lastErr := "\x00", ""
	for {
		cfg, err := svc.PanelCaddyConfig(ctx)
		if err == nil && len(cfg) > 0 && !m.Available() {
			err = errors.New("caddy is not installed; the subscription domain is not served")
		}
		if err == nil {
			err = m.Apply(ctx, cfg)
		}
		if err == nil && string(cfg) != lastConf {
			lastConf = string(cfg)
			if onApplied != nil {
				onApplied(cfg)
			}
		}
		if err != nil && err.Error() != lastErr {
			log.Error("panel caddy", "err", err)
		}
		lastErr = ""
		if err != nil {
			lastErr = err.Error()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-kick:
		case <-t.C:
		}
	}
}
