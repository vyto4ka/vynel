package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// PortOwner describes one OS listening socket on a checked TCP port.
type PortOwner struct {
	Addr string `json:"addr,omitempty"`
	Host string `json:"host,omitempty"`
	Proc string `json:"proc,omitempty"`
	PID  int    `json:"pid,omitempty"`
}

// PortProbeResult is the outcome of a live OS bind/socket probe on (bind, port).
type PortProbeResult struct {
	Free   bool
	Owner  string
	Owners []PortOwner
}

// PortProbe inspects whether a TCP port can be bound on the host OS.
// Service defaults to live net.Listen + ss inspection; tests may override Service.PortProbe.
type PortProbe func(ctx context.Context, bind string, port int) PortProbeResult

// PortCheckResult reports whether a public port can be used for sub.port or web.port.
type PortCheckResult struct {
	Key          string `json:"key"`
	Port         int    `json:"port"`
	Bind         string `json:"bind,omitempty"`
	Available    bool   `json:"available"`
	Current      bool   `json:"current,omitempty"`
	Shared       bool   `json:"shared,omitempty"`
	AutoRelocate bool   `json:"autoRelocate,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

func parsePortSetting(raw string, def int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 1 || p > 65535 {
		return 0, invalid("порт должен быть числом от 1 до 65535")
	}
	return p, nil
}

// SubPort returns the effective public subscription port (empty -> 443).
func (s *Service) SubPort(ctx context.Context) (int, error) {
	raw, err := s.Setting(ctx, SettingSubPort, "443")
	if err != nil {
		return 0, err
	}
	return parsePortSetting(raw, 443)
}

func (s *Service) subPortStr(ctx context.Context) string {
	p, err := s.SubPort(ctx)
	if err != nil {
		return "443"
	}
	return strconv.Itoa(p)
}

// WebPort returns the effective public panel port (empty -> sub.port, default 443).
func (s *Service) WebPort(ctx context.Context) (int, error) {
	raw, err := s.Setting(ctx, SettingWebPort, "")
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(raw) != "" {
		return parsePortSetting(raw, 443)
	}
	return s.SubPort(ctx)
}

// EffectiveSubListen returns the internal loopback listen address of the subscription HTTP server.
// When a public panel/subscription port collides with the configured loopback port (for example
// sub.port = 2096 with default sub.listen = 127.0.0.1:2096), the internal listener automatically
// relocates to a free loopback port so nginx/Caddy can bind the public port.
func (s *Service) EffectiveSubListen(ctx context.Context) string {
	if override, ok := ctx.Value(boundUpstreams{}).(map[string]string); ok {
		return override[SettingSubListen]
	}
	return s.effectiveInternalListen(ctx, SettingSubListen, DefaultSubListen, SettingWebListen, DefaultWebListen, 0)
}

// EffectiveWebListen returns the internal loopback listen address of the panel web UI HTTP server,
// relocating automatically when a public port collides with it (for example web.port = 2097).
func (s *Service) EffectiveWebListen(ctx context.Context) string {
	if override, ok := ctx.Value(boundUpstreams{}).(map[string]string); ok {
		return override[SettingWebListen]
	}
	subAddr := s.EffectiveSubListen(ctx)
	_, subPort := splitListenPort(subAddr)
	return s.effectiveInternalListen(ctx, SettingWebListen, DefaultWebListen, SettingSubListen, DefaultSubListen, subPort)
}

func (s *Service) effectiveInternalListen(ctx context.Context, key, def, otherKey, otherDef string, otherEffectivePort int) string {
	raw, _ := s.Setting(ctx, key, def)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = def
	}
	host, port := splitListenPort(raw)
	if port <= 0 || !xrayconf.IsLoopbackHost(host) {
		return raw
	}
	conflicts := s.loopbackConflictPorts(ctx, host)
	if !conflicts[port] && port != otherEffectivePort {
		return raw
	}
	otherRaw, _ := s.Setting(ctx, otherKey, otherDef)
	if _, op := splitListenPort(otherRaw); op > 0 {
		conflicts[op] = true
	}
	if otherEffectivePort > 0 {
		conflicts[otherEffectivePort] = true
	}
	for _, p := range s.reservedLoopbackPorts(ctx) {
		conflicts[p] = true
	}
	cand := 10000 + port
	if cand > 60000 {
		cand = 20000
	}
	for cand < 65000 && conflicts[cand] {
		cand++
	}
	return net.JoinHostPort(host, strconv.Itoa(cand))
}

func (s *Service) loopbackConflictPorts(ctx context.Context, loopbackHost string) map[int]bool {
	out := map[int]bool{}
	subBind, _ := s.Setting(ctx, SettingSubAddress, "")
	if p, err := s.SubPort(ctx); err == nil && xrayconf.ListenAddressesOverlap(subBind, loopbackHost) {
		out[p] = true
	}
	webBind, _ := s.Setting(ctx, SettingWebAddress, "")
	if strings.TrimSpace(webBind) == "" {
		webBind = subBind
	}
	if p, err := s.WebPort(ctx); err == nil && xrayconf.ListenAddressesOverlap(webBind, loopbackHost) {
		out[p] = true
	}
	return out
}

func (s *Service) reservedLoopbackPorts(ctx context.Context) []int {
	var out []int
	out = append(out, s.webHTTPPort(ctx))
	if _, gwPort := splitListenPort(s.gatewayListen(ctx)); gwPort > 0 {
		out = append(out, gwPort)
	}
	if p := s.xrayAPIPort(ctx); p > 0 {
		out = append(out, p)
	}
	if p := s.caddyAdminPort(ctx); p > 0 {
		out = append(out, p)
	}
	return out
}

func (s *Service) gatewayListen(ctx context.Context) string {
	v, _ := s.Setting(ctx, SettingGatewayListen, "")
	return strings.TrimSpace(v)
}

func (s *Service) xrayAPIPort(ctx context.Context) int {
	v, _ := s.Setting(ctx, SettingXrayAPIPort, strconv.Itoa(DefaultXrayAPIPort))
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || p < 1 || p > 65535 {
		return DefaultXrayAPIPort
	}
	return p
}

func (s *Service) caddyAdminPort(ctx context.Context) int {
	v, _ := s.Setting(ctx, SettingCaddyAdminPort, "2019")
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || p < 1 || p > 65535 {
		return 2019
	}
	return p
}

func splitListenPort(addr string) (string, int) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 1 || p > 65535 {
		return host, 0
	}
	return host, p
}

// setRealityLocalTargetPort rewrites realitySettings.target (and legacy dest) to 127.0.0.1:<port>
// when a public site claims the default local fallback port (for example sub.port = 8443).
func setRealityLocalTargetPort(in map[string]any, port int) {
	ss, _ := in["streamSettings"].(map[string]any)
	rs, _ := ss["realitySettings"].(map[string]any)
	if rs == nil {
		return
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	_, hasTarget := rs["target"]
	_, hasDest := rs["dest"]
	if hasTarget {
		rs["target"] = addr
	}
	if hasDest {
		rs["dest"] = addr
	}
	if !hasTarget && !hasDest {
		rs["target"] = addr
	}
}

// validatePublicPortSetting enforces valid port bounds and prevents colliding with fixed internal
// panel/node ports across CLI, API, and web transports.
func (s *Service) validatePublicPortSetting(ctx context.Context, key string) error {
	getPort := s.SubPort
	if key == SettingWebPort {
		getPort = s.WebPort
	}
	p, err := getPort(ctx)
	if err != nil {
		return err
	}
	bind := s.publicBindForKey(ctx, key)
	if reason := s.reservedPortReason(ctx, bind, p); reason != "" {
		return invalid("%s", reason)
	}
	return nil
}

func (s *Service) publicBindForKey(ctx context.Context, key string) string {
	subBind, _ := s.Setting(ctx, SettingSubAddress, "")
	if key == SettingWebPort {
		if wb, _ := s.Setting(ctx, SettingWebAddress, ""); strings.TrimSpace(wb) != "" {
			return xrayconf.NormalizeBind(wb)
		}
	}
	return xrayconf.NormalizeBind(subBind)
}

func (s *Service) reservedPortReason(ctx context.Context, bind string, port int) string {
	if port == s.webHTTPPort(ctx) {
		return "порт занят HTTP для выдачи сертификатов"
	}
	if gwHost, gwPort := splitListenPort(s.gatewayListen(ctx)); gwPort > 0 && port == gwPort && xrayconf.ListenAddressesOverlap(bind, gwHost) {
		return "порт занят шлюзом подключения нод"
	}
	if xrayconf.ListenAddressesOverlap(bind, "127.0.0.1") {
		if port == s.xrayAPIPort(ctx) {
			return "порт зарезервирован для локального API Xray"
		}
		if port == s.caddyAdminPort(ctx) {
			return "порт зарезервирован для локального API Caddy"
		}
	}
	return ""
}

type listenerSettings struct{}
type proxySettings struct{}
type boundUpstreams struct{}

func (s *Service) portProbe(ctx context.Context, host string, port int) PortProbeResult {
	if s.PortProbe != nil {
		return s.PortProbe(ctx, host, port)
	}
	return defaultPortProbe(ctx, host, port)
}

// proxyOwnsUpstream only defers bind conflicts that nginx or Caddy can resolve by
// applying the new public layout. Unknown and mixed ownership fail closed.
func (s *Service) proxyOwnsUpstream(ctx context.Context, addr string) bool {
	host, port := splitListenPort(addr)
	if port == 0 || !xrayconf.IsLoopbackHost(host) || s.loopbackConflictPorts(ctx, host)[port] {
		return false
	}
	probe := s.portProbe(ctx, host, port)
	return !probe.Free && len(probe.Owners) > 0 && !slices.ContainsFunc(probe.Owners, func(o PortOwner) bool { return o.Proc != "nginx" && o.Proc != "caddy" })
}

func (s *Service) proxySettingsContext(ctx context.Context) (context.Context, error) {
	settings, err := store.AllSettings(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, proxySettings{}, settings), nil
}

func (s *Service) syncProxySettings(ctx context.Context) (context.Context, error) {
	next, err := s.proxySettingsContext(ctx)
	if err != nil {
		return nil, err
	}
	return s.syncUpstreams(next)
}

func (s *Service) syncUpstreams(next context.Context) (context.Context, error) {
	if err := s.SyncListeners(next); err != nil {
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, invalid("не удалось открыть внутренний адрес: %v", err)
		}
		pair := map[string]string{SettingSubListen: s.EffectiveSubListen(next), SettingWebListen: s.EffectiveWebListen(next)}
		deferred := false
		for key, addr := range pair {
			if s.BoundListenerAddr != nil && s.proxyOwnsUpstream(next, addr) {
				if current := s.BoundListenerAddr(key); current != "" && current != addr {
					pair[key] = current
					deferred = true
				}
			}
		}
		if !deferred {
			return nil, invalid("не удалось открыть внутренний адрес: %v", err)
		}
		next = context.WithValue(next, boundUpstreams{}, pair)
		if err := s.SyncListeners(next); err != nil {
			return nil, invalid("не удалось открыть внутренний адрес: %v", err)
		}
		s.proxyRebindPending.Store(true)
		return next, nil
	}
	s.proxyRebindPending.Store(false)
	return next, nil
}

func (s *Service) ProxyRebindPending() bool {
	return s.proxyRebindPending.Load()
}

// liveProxyContext pins the configuration to the same settings snapshot as its upstreams.
func (s *Service) liveProxyContext(ctx context.Context) (context.Context, error) {
	if s.SyncListeners == nil {
		return ctx, nil
	}
	if _, inTx := s.st.DB.Transaction(ctx); inTx {
		return ctx, nil
	}
	s.portMu.Lock()
	defer s.portMu.Unlock()
	return s.syncProxySettings(ctx)
}

// Compute both targets with the proposed settings, including web.port inheriting sub.port.
func (s *Service) reserveUpstreams(ctx context.Context, values map[string]string, apply bool) (func(), error) {
	next := context.WithValue(ctx, listenerSettings{}, values)
	var releases []func()
	release := func() {
		for _, closeListener := range releases {
			closeListener()
		}
	}
	for _, item := range []struct{ key, old, addr string }{
		{SettingSubListen, s.EffectiveSubListen(ctx), s.EffectiveSubListen(next)},
		{SettingWebListen, s.EffectiveWebListen(ctx), s.EffectiveWebListen(next)},
	} {
		if item.old == item.addr && (!apply || s.ReserveListener == nil) {
			continue
		}
		var closeListener func()
		var err error
		if apply && s.ReserveListener != nil {
			closeListener, err = s.ReserveListener(item.key, item.addr)
		} else {
			var ln net.Listener
			ln, err = net.Listen("tcp", item.addr)
			if err == nil {
				closeListener = func() { _ = ln.Close() }
			}
		}
		if err != nil {
			host, port := splitListenPort(item.addr)
			if errors.Is(err, syscall.EADDRINUSE) && s.loopbackConflictPorts(ctx, host)[port] && s.proxyOwnsUpstream(next, item.addr) {
				continue
			}
			release()
			return nil, invalid("не удалось открыть внутренний адрес %s: %v", item.addr, err)
		}
		releases = append(releases, closeListener)
	}
	return release, nil
}

// CheckPublicPort verifies whether port is valid and free in the host OS and inside vynel's
// own layout for SettingSubPort or SettingWebPort.
func (s *Service) CheckPublicPort(ctx context.Context, key, rawPort, bindOverride string) PortCheckResult {
	key = strings.TrimSpace(key)
	if key == "" {
		key = SettingSubPort
	}
	res := PortCheckResult{Key: key}
	if key != SettingSubPort && key != SettingWebPort {
		res.Reason = "неизвестная настройка порта"
		return res
	}

	defPort := 443
	if key == SettingWebPort {
		if sp, err := s.SubPort(ctx); err == nil {
			defPort = sp
		}
	}
	port, err := parsePortSetting(rawPort, defPort)
	if err != nil {
		res.Reason = "порт должен быть числом от 1 до 65535"
		return res
	}
	res.Port = port

	bind := s.publicBindForKey(ctx, key)
	if strings.TrimSpace(bindOverride) != "" {
		if net.ParseIP(strings.TrimSpace(bindOverride)) == nil {
			res.Reason = "ожидается IP-адрес"
			return res
		}
		bind = xrayconf.NormalizeBind(bindOverride)
	}
	res.Bind = bind

	if reason := s.reservedPortReason(ctx, bind, port); reason != "" {
		res.Reason = reason
		return res
	}

	curPort := 443
	if key == SettingSubPort {
		if p, err := s.SubPort(ctx); err == nil {
			curPort = p
		}
	} else {
		if p, err := s.WebPort(ctx); err == nil {
			curPort = p
		}
	}
	curBind := s.publicBindForKey(ctx, key)
	if port == curPort && bind == curBind {
		res.Available = true
		res.Current = true
		res.Reason = "текущий порт"
		return res
	}

	values := map[string]string{key: rawPort}
	if bindOverride != "" {
		if key == SettingWebPort {
			values[SettingWebAddress] = bind
		} else {
			values[SettingSubAddress] = bind
		}
	}
	release, err := s.reserveUpstreams(ctx, values, false)
	if err != nil {
		res.Reason = strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
		return res
	}
	release()

	// Check local node TCP inbounds (AIO mode): plain TCP or external-target Reality blocks the port;
	// local-target Reality (self-steal) can share the port cleanly via nginx/Caddy.
	localInboundShared, localInboundConflict, localLoopbackPorts := s.inspectLocalNodePort(ctx, bind, port)
	if localInboundConflict != "" {
		res.Reason = localInboundConflict
		return res
	}

	// Check whether the other panel role (web.port vs sub.port) already listens on (bind, port).
	otherKey := SettingWebPort
	if key == SettingWebPort {
		otherKey = SettingSubPort
	}
	otherPort := 443
	if otherKey == SettingSubPort {
		if p, err := s.SubPort(ctx); err == nil {
			otherPort = p
		}
	} else {
		if p, err := s.WebPort(ctx); err == nil {
			otherPort = p
		}
	}
	otherBind := s.publicBindForKey(ctx, otherKey)
	sharedWithOtherPanelRole := port == otherPort && xrayconf.ListenAddressesOverlap(bind, otherBind)

	// Check whether port hits one of vynel's own internal loopback ports that auto-relocate.
	isOwnInternalLoopback := false
	cfgSubRaw, _ := s.Setting(ctx, SettingSubListen, DefaultSubListen)
	cfgWebRaw, _ := s.Setting(ctx, SettingWebListen, DefaultWebListen)
	listeners := []string{s.EffectiveSubListen(ctx), s.EffectiveWebListen(ctx), cfgSubRaw, cfgWebRaw}
	if s.BoundListenerAddr != nil {
		listeners = append(listeners, s.BoundListenerAddr(SettingSubListen), s.BoundListenerAddr(SettingWebListen))
	}
	for _, listen := range listeners {
		host, p := splitListenPort(listen)
		if p == port && xrayconf.IsLoopbackHost(host) && xrayconf.ListenAddressesOverlap(bind, host) {
			isOwnInternalLoopback = true
		}
	}
	isOwnInternalLoopback = isOwnInternalLoopback || localLoopbackPorts[port] && xrayconf.ListenAddressesOverlap(bind, "127.0.0.1")

	pr := s.portProbe(ctx, bind, port)

	if sharedWithOtherPanelRole || localInboundShared {
		if !pr.Free && hasForeignOwner(pr.Owners, false) {
			res.Owner = pr.Owner
			res.Reason = "порт занят в системе"
			return res
		}
		res.Available = true
		res.Shared = true
		if localInboundShared {
			res.Reason = "порт будет разделён с локальным инбаундом через nginx"
		} else {
			res.Reason = "порт будет разделён с панелью и подписками"
		}
		return res
	}

	if isOwnInternalLoopback {
		if !pr.Free && hasForeignOwner(pr.Owners, true) {
			res.Owner = pr.Owner
			res.Reason = "порт занят в системе"
			return res
		}
		res.Available = true
		res.AutoRelocate = true
		res.Reason = "внутренний сервис vynel освободит этот порт автоматически"
		return res
	}

	if !pr.Free {
		res.Owner = pr.Owner
		res.Reason = "порт занят в системе"
		return res
	}

	res.Available = true
	res.Reason = "порт свободен"
	return res
}

// inspectLocalNodePort checks active TCP inbounds on the panel's local node (AIO mode) and
// collects loopback ports used by nginx/Reality fallback targets that auto-relocate on collision.
func (s *Service) inspectLocalNodePort(ctx context.Context, bind string, port int) (shared bool, conflict string, loopbackPorts map[int]bool) {
	loopbackPorts = map[int]bool{}
	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return false, "", loopbackPorts
	}
	var local *store.Node
	for _, n := range nodes {
		if n.Local {
			local = n
			break
		}
	}
	if local == nil {
		return false, "", loopbackPorts
	}
	// Look at the rendered desired state of the local node to know its active listeners and
	// local Reality fallback ports without mutating state.
	ds, err := s.DesiredState(ctx, local.ID)
	if err != nil || ds == nil {
		return false, "", loopbackPorts
	}
	var cfg struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if len(ds.Config) > 0 && json.Unmarshal(ds.Config, &cfg) == nil {
		for _, in := range cfg.Inbounds {
			tag, _ := in["tag"].(string)
			if tag == "api" {
				continue
			}
			listen := normListen(str(in["listen"]))
			inPort := 0
			if f, ok := in["port"].(float64); ok {
				inPort = int(f)
			}
			if inPort <= 0 || !slices.Contains(xrayconf.Transports(in), "tcp") || xrayconf.IsUnixListenAddress(listen) {
				continue
			}
			ss, _ := in["streamSettings"].(map[string]any)
			sec, _ := ss["security"].(string)
			if sec == "reality" {
				rs, _ := ss["realitySettings"].(map[string]any)
				if lp := xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)); lp > 0 {
					loopbackPorts[lp] = true
				}
			}
			if inPort == port && xrayconf.ListenAddressesOverlap(listen, bind) {
				switch sec {
				case "reality":
					rs, _ := ss["realitySettings"].(map[string]any)
					if xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)) > 0 {
						shared = true
					} else {
						return false, fmt.Sprintf("порт занят инбаундом %s без локального target", tag), loopbackPorts
					}
				case "tls":
					if _, _, ok := canOffloadXHTTPTLS(in); ok {
						shared = true
					} else if doms, _ := extractTLSDomains(in); len(doms) > 0 && NodeUsesNginx(local) {
						shared = true
					} else {
						return false, fmt.Sprintf("порт занят инбаундом %s на сервере панели", tag), loopbackPorts
					}
				default:
					return false, fmt.Sprintf("порт занят инбаундом %s на сервере панели", tag), loopbackPorts
				}
			}
		}
	}
	// Local nginx fallback / certificate ports on 127.0.0.1 (e.g. 8443) auto-relocate too.
	for _, p := range parseNginxLoopbackListenPorts(ds.Nginx) {
		loopbackPorts[p] = true
	}
	return shared, "", loopbackPorts
}

var nginxLoopbackListenRe = regexp.MustCompile(`(?m)^\s*listen\s+127\.0\.0\.1:(\d+)\b`)

func parseNginxLoopbackListenPorts(conf string) []int {
	if conf == "" {
		return nil
	}
	matches := nginxLoopbackListenRe.FindAllStringSubmatch(conf, -1)
	var out []int
	for _, m := range matches {
		if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p <= 65535 && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func isOwnProcessName(proc string) bool {
	p := strings.ToLower(strings.TrimSpace(proc))
	if p == "" {
		return false
	}
	return p == "vynel" || p == "nginx" || p == "caddy" || p == "xray" || strings.HasPrefix(p, "vynel")
}

// hasForeignOwner reports whether any OS socket owner on the port belongs to an unrelated process.
// When loopbackOnly is true, a socket bound outside 127.0.0.1/::1 (e.g. 0.0.0.0:2096) is also
// treated as foreign because vynel's internal listeners bind loopback exclusively.
func hasForeignOwner(owners []PortOwner, loopbackOnly bool) bool {
	selfPID := os.Getpid()
	for _, o := range owners {
		if loopbackOnly && !xrayconf.IsLoopbackHost(o.Host) {
			return true
		}
		if o.PID > 0 && o.PID == selfPID {
			continue
		}
		if !isOwnProcessName(o.Proc) {
			return true
		}
	}
	return len(owners) == 0
}

func hasIPv6Loopback() bool {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// defaultPortProbe tests live TCP port availability on the current host via net.Listen,
// falling back to ss inspection on EACCES (privileged ports < 1024 without CAP_NET_BIND_SERVICE)
// and collecting socket owner info via ss when busy.
func defaultPortProbe(ctx context.Context, bind string, port int) PortProbeResult {
	bind = xrayconf.NormalizeBind(bind)
	var listenErr error
	var permDenied bool

	tryListen := func(network, addr string) bool {
		ln, err := net.Listen(network, addr)
		if err == nil {
			_ = ln.Close()
			return true
		}
		if errors.Is(err, syscall.EACCES) {
			permDenied = true
			return true
		}
		listenErr = err
		return false
	}

	if bind == "" {
		if tryListen("tcp4", fmt.Sprintf("0.0.0.0:%d", port)) && hasIPv6Loopback() {
			tryListen("tcp6", fmt.Sprintf("[::]:%d", port))
		}
	} else {
		tryListen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	}

	if listenErr == nil && !permDenied {
		return PortProbeResult{Free: true}
	}

	owners, inspected := matchingSSOwners(ctx, bind, port)
	if listenErr == nil && permDenied {
		// Unprivileged process probing a port < 1024: trust ss listening sockets.
		if inspected && len(owners) == 0 {
			return PortProbeResult{Free: true}
		}
		return PortProbeResult{Free: false, Owner: summarizePortOwners(owners), Owners: owners}
	}
	return PortProbeResult{Free: false, Owner: summarizePortOwners(owners), Owners: owners}
}

var ssPortUserRe = regexp.MustCompile(`"([^"]+)",pid=(\d+)`)

func matchingSSOwners(ctx context.Context, bind string, port int) ([]PortOwner, bool) {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "ss", "-Hltnp").Output()
	if err != nil {
		// Retry without -p in restricted environments where process info lookup fails.
		out, err = exec.CommandContext(tctx, "ss", "-Hltn").Output()
		if err != nil {
			return nil, false
		}
	}
	all := parseSSPortOwners(string(out))[port]
	var matched []PortOwner
	for _, o := range all {
		if ssOwnerConflicts(bind, o.Host) {
			matched = append(matched, o)
		}
	}
	return matched, true
}

func parseSSPortOwners(out string) map[int][]PortOwner {
	res := map[int][]PortOwner{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		addr := fields[3]
		sep := strings.LastIndexByte(addr, ':')
		if sep < 0 {
			continue
		}
		port, err := strconv.Atoi(addr[sep+1:])
		if err != nil || port <= 0 {
			continue
		}
		host := normalizeSSAddrHost(addr[:sep])
		procField := ""
		if len(fields) >= 6 {
			procField = strings.Join(fields[5:], " ")
		}
		matches := ssPortUserRe.FindAllStringSubmatch(procField, -1)
		if len(matches) == 0 {
			res[port] = append(res[port], PortOwner{Addr: addr, Host: host})
			continue
		}
		seen := map[string]bool{}
		for _, m := range matches {
			pid, _ := strconv.Atoi(m[2])
			k := m[1] + ":" + m[2]
			if seen[k] {
				continue
			}
			seen[k] = true
			res[port] = append(res[port], PortOwner{Addr: addr, Host: host, Proc: m[1], PID: pid})
		}
	}
	return res
}

func normalizeSSAddrHost(raw string) string {
	if i := strings.IndexByte(raw, '%'); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	if raw == "*" || raw == "::ffff:0.0.0.0" {
		return "0.0.0.0"
	}
	if strings.HasPrefix(raw, "::ffff:") {
		return strings.TrimPrefix(raw, "::ffff:")
	}
	return raw
}

func ssOwnerConflicts(bind, host string) bool {
	bind = xrayconf.NormalizeBind(bind)
	if bind == "" {
		return true
	}
	return xrayconf.ListenAddressesOverlap(bind, host)
}

func summarizePortOwners(owners []PortOwner) string {
	type group struct {
		proc  string
		pid   int
		pids  map[int]bool
		addrs []string
	}
	var groups []*group
	byProc := map[string]*group{}
	var bareAddrs []string
	for _, o := range owners {
		if o.Proc == "" {
			if o.Addr != "" && !slices.Contains(bareAddrs, o.Addr) {
				bareAddrs = append(bareAddrs, o.Addr)
			}
			continue
		}
		g, ok := byProc[o.Proc]
		if !ok {
			g = &group{proc: o.Proc, pid: o.PID, pids: map[int]bool{}}
			byProc[o.Proc] = g
			groups = append(groups, g)
		}
		if o.PID > 0 {
			g.pids[o.PID] = true
		}
		if o.Addr != "" && !slices.Contains(g.addrs, o.Addr) {
			g.addrs = append(g.addrs, o.Addr)
		}
	}
	var parts []string
	for _, g := range groups {
		var b strings.Builder
		b.WriteString(g.proc)
		extra := len(g.pids) - 1
		if g.pid > 0 {
			fmt.Fprintf(&b, " (pid %d", g.pid)
			if extra > 0 {
				fmt.Fprintf(&b, ", +%d", extra)
			}
			if len(g.addrs) > 0 {
				fmt.Fprintf(&b, ", %s", strings.Join(g.addrs, ", "))
			}
			b.WriteByte(')')
		} else if len(g.addrs) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(g.addrs, ", "))
		}
		parts = append(parts, b.String())
	}
	if len(parts) == 0 && len(bareAddrs) > 0 {
		return strings.Join(bareAddrs, ", ")
	}
	return strings.Join(parts, "; ")
}
