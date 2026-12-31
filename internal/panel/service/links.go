package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// Subscription settings (docs/ARCHITECTURE.md §8, docs/STEALTH.md §2.4).
const (
	SettingSubDomain        = "sub.domain"       // required for subscription URLs
	SettingSubPort          = "sub.port"         // public port, default 443
	SettingSubPrefix        = "sub.prefix"       // path prefix, default /s/, "/" = links at the domain root
	SettingSubListen        = "sub.listen"       // internal listener behind Caddy, default 127.0.0.1:2096
	SettingSubTitle         = "sub.title"        // profile-title shown by clients
	SettingSubUpdateHours   = "sub.update_hours" // profile-update-interval
	SettingSubSupportURL    = "sub.support_url"
	SettingSubDecoy         = "sub.decoy"        // decoy site shown on the subscription domain
	SettingSubDecoyPath     = "sub.decoy_path"   // custom HTML file or directory path for the subscription decoy
	SettingSubPageEnabled   = "sub.page_enabled" // "false" = browsers get the decoy instead of the page
	SettingHWIDEnabled      = "hwid.enabled"
	SettingHWIDLimit        = "hwid.default_limit" // used when a user has no own limit; 0 = unlimited
	SettingHWIDAllowNone    = "hwid.allow_missing" // let clients without x-hwid through
	SettingHWIDInactiveDays = "hwid.inactive_days" // release HWID slot after N days without subscription fetch or traffic; 0 = off
)

// Defaults of the settings above.
const (
	DefaultSubPrefix        = "/s/"
	DefaultSubListen        = "127.0.0.1:2096"
	DefaultHWIDInactiveDays = 3
)

// Host is one connection point in a subscription (Remnawave "host"), built automatically from
// the template, the rendered inbound and per-inbound overrides (docs/ARCHITECTURE.md §6.3).
type Host struct {
	Tag         string
	NodeCode    string
	Remark      string
	Protocol    string // vless | vmess | trojan | hysteria for own endpoints
	Network     string // tcp | xhttp
	Security    string // reality | tls
	Address     string
	Port        int
	SNI         string
	HostHeader  string
	Path        string
	Mode        string // xhttp mode
	ALPN        []string
	Fingerprint string
	Flow        string
	PublicKey   string
	ShortID     string
	PQV         string         // mldsa65Verify (REALITY post-quantum certificate verification)
	SpiderX     string         // spiderX (spx)
	Extra       map[string]any // xhttp extra for the client (server extra + client-only xmux, or the template's full client extra)
	Hidden      bool
	// Mihomo: the host may be given to Mihomo/Clash Meta even when it is not plain TCP
	// (xhttp needs Mihomo 1.19+, so templates opt in). MLKEM: support-x25519mlkem768 in reality-opts.
	Mihomo bool
	MLKEM  bool
	// Client is the profile's own client config (Xray JSON format only); nil = the
	// subscription routing.
	Client *ProfileClient
	// UUID is the host's own secret (a cascade identity, a server from another subscription);
	// "" = the user's.
	UUID string
	// Raw is a link from another subscription that is passed on as it is (vmess, trojan, ss…):
	// only the links format can carry it.
	Raw string
	// FinalMask is the client's streamSettings.finalmask (Xray JSON only): the host's own from the
	// template or the connection point, else the subscription's fragment (WithFragment).
	FinalMask map[string]any
	// SubKey identifies the source subscription item ("node_inbound:<id>", "balancer:<id>",
	// "cascade:<id>", "external:<id>") for global ordering and preview overrides.
	SubKey string
	// Balancer is non-nil when this entry is a client-side load balancer grouping multiple hosts.
	Balancer *BalancerSpec
}

// UserInbounds returns the enabled node inbounds (on enabled nodes) a user can use.
func (s *Service) UserInbounds(ctx context.Context, userID int64) ([]*store.NodeInbound, error) {
	groups, err := store.UserGroupIDs(ctx, s.st.DB, userID)
	if err != nil {
		return nil, err
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.userInbounds(userID, groups, s.now().Unix()), nil
}

// UserHosts builds the connection points of a user, ordered by node and inbound.
// Inbounds that fail to render are skipped (the panel log and `node list` show why).
func (s *Service) UserHosts(ctx context.Context, userID int64) ([]Host, error) {
	groups, err := store.UserGroupIDs(ctx, s.st.DB, userID)
	if err != nil {
		return nil, err
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.userHosts(userID, groups, s.now().Unix()), nil
}

// HostFor builds the connection point of one node inbound.
func (s *Service) HostFor(ctx context.Context, ni *store.NodeInbound) (Host, error) {
	q := s.st.DB
	if nc, err := store.GetNodeConfig(ctx, q, ni.NodeID); err == nil {
		return s.hostFromNodeConfig(ctx, q, ni, nc)
	} else if !errors.Is(err, store.ErrNotFound) {
		return Host{}, err
	}
	if err := s.syncTemplates(ctx); err != nil {
		return Host{}, err
	}
	r, err := s.renderNodeInbound(ctx, q, ni)
	if err != nil {
		return Host{}, err
	}
	node, err := store.GetNode(ctx, q, ni.NodeID)
	if err != nil {
		return Host{}, err
	}
	p, err := store.GetProfile(ctx, q, ni.ProfileID)
	if err != nil {
		return Host{}, err
	}
	tpl := r.Template // the profile's own connection point when it has one
	vals := copyMap(r.Values)
	port, _ := r.Inbound["port"].(int)
	vals["INBOUND_PORT"] = port
	hm, err := xrayconf.ExpandTree(tpl.Host, vals)
	if err != nil {
		return Host{}, err
	}
	if len(ni.Host) > 0 {
		hm = xrayconf.MergePatch(hm, copyMap(ni.Host))
	}
	remark, _ := xrayconf.Expand(p.RemarkPattern, vals)
	h := Host{
		Tag: ni.Tag, NodeCode: node.Code, Remark: strings.TrimSpace(remark), Protocol: r.Protocol, Flow: r.Flow,
		Address: str(hm["address"]), Port: toInt(hm["port"]), Security: str(hm["security"]),
		SNI: str(hm["sni"]), HostHeader: str(hm["host"]), Path: str(hm["path"]), Fingerprint: str(hm["fingerprint"]),
		Hidden: hm["hidden"] == true, Mihomo: hm["mihomo"] == true, MLKEM: hm["mihomo_x25519mlkem768"] == true,
	}
	if v := str(hm["remark"]); v != "" {
		h.Remark = v
	}
	if c := ClientOf(p); c.Custom {
		h.Client = &c
	}
	if fm, ok := hm["finalmask"].(map[string]any); ok && len(fm) > 0 {
		h.FinalMask = copyMap(fm)
	}
	if l, ok := hm["alpn"].([]any); ok {
		for _, a := range l {
			h.ALPN = append(h.ALPN, str(a))
		}
	}
	ss, _ := r.Inbound["streamSettings"].(map[string]any)
	h.Network = str(ss["network"])
	if h.Network == "raw" || h.Network == "" {
		h.Network = "tcp"
	}
	if h.Security == "reality" {
		rs, _ := ss["realitySettings"].(map[string]any)
		// The rendered inbound is the truth: profile overrides may change serverNames or shortIds.
		if _, overridden := ni.Host["sni"]; !overridden {
			if sn := firstString(rs["serverNames"]); sn != "" {
				h.SNI = sn
			}
		}
		h.ShortID = firstString(rs["shortIds"])
		priv := str(rs["privateKey"])
		if pub, err := xrayconf.X25519Public(priv); err == nil {
			h.PublicKey = pub
		}
	}
	if h.Network == "xhttp" {
		xs, _ := ss["xhttpSettings"].(map[string]any)
		h.Mode = str(xs["mode"])
		if _, overridden := ni.Host["path"]; !overridden {
			if xp := str(xs["path"]); xp != "" && (h.Path == "" || xhttpOverrideHas(p.Inbound, "path") || xhttpOverrideHas(p.Override, "path") || xhttpOverrideHas(ni.Override, "path")) {
				if strings.HasSuffix(h.Path, "/") && !strings.HasSuffix(xp, "/") && !strings.Contains(xp, "?") {
					xp += "/"
				}
				h.Path = xp
			}
		}
		if _, overridden := ni.Host["host"]; !overridden {
			if xh := str(xs["host"]); xh != "" && (h.HostHeader == "" || xhttpOverrideHas(p.Inbound, "host") || xhttpOverrideHas(p.Override, "host") || xhttpOverrideHas(ni.Override, "host")) {
				h.HostHeader = xh
			}
		}
		extra, _ := xs["extra"].(map[string]any)
		h.Extra = copyMap(extra)
		nodeExtra, _ := ni.Host["xhttp_client_extra"].(map[string]any)
		mode, _ := nodeExtra["mode"].(string)
		extraOverridden := mode != ""
		if full, ok := hm["xhttp_client_extra"].(map[string]any); ok {
			// A complete client object: the server extra holds keys a client must not get.
			h.Extra = full
		}
		if co, ok := hm["xhttp_client_only"].(map[string]any); ok {
			if h.Extra == nil {
				h.Extra = map[string]any{}
			}
			for k, v := range co {
				h.Extra[k] = v
			}
			nodeOnly, _ := ni.Host["xhttp_client_only"].(map[string]any)
			mode, _ := nodeOnly["mode"].(string)
			extraOverridden = extraOverridden || mode != ""
		}
		syncXHTTPMode(&h, extraOverridden)
	}
	if h.Address == "" || h.Port == 0 {
		return Host{}, fmt.Errorf("inbound %s: connection point has no address or port", ni.Tag)
	}
	return h, nil
}

func (s *Service) hostFromNodeConfig(ctx context.Context, q store.DBTX, ni *store.NodeInbound, nc *store.NodeXrayConfig) (Host, error) {
	node, err := store.GetNode(ctx, q, ni.NodeID)
	if err != nil {
		return Host{}, err
	}
	addrs, err := store.ListAddresses(ctx, q, ni.NodeID)
	if err != nil {
		return Host{}, err
	}
	allNIs, err := store.ListNodeInbounds(ctx, q, ni.NodeID, 0)
	if err != nil {
		return Host{}, err
	}
	enabledByTag := make(map[string]bool, len(allNIs))
	for _, item := range allNIs {
		enabledByTag[item.Tag] = item.Enabled
	}
	compiled, err := s.compileNodeConfigDoc(ctx, q, node, nc, addrs, allNIs, true)
	if err != nil {
		return Host{}, err
	}
	var target *xrayconf.RenderedInbound
	subCount := 0
	for _, r := range compiled.Inbounds {
		isEnabled, hasBind := enabledByTag[r.Tag]
		if (!hasBind || isEnabled) && !xrayconf.IsInternalInbound(r.Inbound, compiled.Ports) {
			subCount++
		}
		if r.Tag == ni.Tag {
			target = r
		}
	}
	if target == nil {
		return Host{}, fmt.Errorf("inbound %s not found in node config", ni.Tag)
	}
	fallbackIP := nodePrimaryOrListenIP(ni, addrs)
	return DeriveHostFromInbound(node, fallbackIP, target, compiled.Ports, subCount, nc.ClientForInbound(ni.Tag), ni.Host)
}

func nodePrimaryOrListenIP(ni *store.NodeInbound, addrs []*store.Address) string {
	if ni != nil && ni.ListenAddressID != nil {
		for _, a := range addrs {
			if a.ID == *ni.ListenAddressID {
				return a.IP
			}
		}
	}
	for _, a := range addrs {
		if a.IsPrimary && a.OnInterface {
			return a.IP
		}
	}
	for _, a := range addrs {
		if a.OnInterface {
			return a.IP
		}
	}
	if len(addrs) > 0 {
		return addrs[0].IP
	}
	return ""
}

// serverOnlyXHTTPKeys are Xray server-side xhttpSettings.extra fields that must not be sent to clients.
var serverOnlyXHTTPKeys = map[string]bool{
	"serverMaxHeaderBytes": true,
	"scMaxBufferedPosts":   true,
	"scStreamUpServerSecs": true,
	"scMaxEachPostBytes":   true,
	"scMinPostsIntervalMs": true,
}

// DeriveHostFromInbound builds a client subscription Host directly from a rendered inbound JSON,
// sidecar PortRule slice, node metadata, and optional per-inbound Host overrides.
func DeriveHostFromInbound(
	node *store.Node,
	fallbackIP string,
	r *xrayconf.RenderedInbound,
	ports []xrayconf.PortRule,
	totalSubInbounds int,
	clientJSON string,
	hostOverrides map[string]any,
) (Host, error) {
	if xrayconf.IsInternalInbound(r.Inbound, ports) {
		return Host{}, fmt.Errorf("inbound %s is internal (127.0.0.1) and not exposed in subscription", r.Tag)
	}
	ss, _ := r.Inbound["streamSettings"].(map[string]any)
	netw := str(ss["network"])
	if netw == "" || netw == "raw" {
		netw = "tcp"
	}

	h := Host{
		Tag:      r.Tag,
		NodeCode: node.Code,
		Protocol: r.Protocol,
		Network:  netw,
		Flow:     r.Flow,
	}

	var nginxRule *xrayconf.PortRule
	for i := range ports {
		if ports[i].Kind == xrayconf.RuleNginxTLS && ports[i].InboundTag == r.Tag {
			nginxRule = &ports[i]
			break
		}
	}

	if nginxRule != nil {
		extPort := nginxRule.Port
		if extPort == 0 {
			extPort = 443
		}
		addr := strings.TrimSpace(nginxRule.Domain)
		if len(nginxRule.ExtraDomains) > 0 && strings.TrimSpace(nginxRule.ExtraDomains[0]) != "" {
			// When CDN extraDomains are configured, clients connect to the first CDN domain unless overridden.
			addr = strings.TrimSpace(nginxRule.ExtraDomains[0])
		}
		if addr == "" {
			addr = firstNonEmpty(node.Domain, fallbackIP)
		}
		h.Port = extPort
		h.Security = "tls"
		h.Address = addr
		h.SNI = addr
		h.HostHeader = addr
		h.ALPN = []string{"h2", "http/1.1"}
		h.Fingerprint = "firefox"
		h.Mihomo = (netw == "xhttp")
	} else {
		h.Port = toInt(r.Inbound["port"])
		sec := str(ss["security"])
		switch sec {
		case "reality":
			rs, _ := ss["realitySettings"].(map[string]any)
			h.Security = "reality"
			h.SNI = firstString(rs["serverNames"])
			if node.Domain != "" && (strings.EqualFold(h.SNI, node.Domain) || xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)) > 0) {
				h.Address = node.Domain
			} else {
				h.Address = firstNonEmpty(fallbackIP, node.Domain)
			}
			h.ShortID = firstString(rs["shortIds"])
			if pub, err := xrayconf.X25519Public(str(rs["privateKey"])); err == nil {
				h.PublicKey = pub
			}
			h.SpiderX = str(rs["spiderX"])
			h.PQV = str(rs["mldsa65Verify"])
			h.Fingerprint = "firefox"
			h.MLKEM = true
			h.Mihomo = (netw == "xhttp")

		case "tls":
			ts, _ := ss["tlsSettings"].(map[string]any)
			h.Security = "tls"
			certDom := certDomainFromTLS(ts)
			h.Address = firstNonEmpty(certDom, firstNonEmpty(node.Domain, fallbackIP))
			h.SNI = firstNonEmpty(str(ts["serverName"]), firstNonEmpty(certDom, node.Domain))
			for _, a := range anyList(ts["alpn"]) {
				if as := str(a); as != "" {
					h.ALPN = append(h.ALPN, as)
				}
			}
			if r.Protocol != "hysteria" {
				h.Fingerprint = "firefox"
				if netw == "xhttp" || netw == "ws" || netw == "httpupgrade" {
					h.HostHeader = h.SNI
				}
			}
			h.Mihomo = (netw == "xhttp")

		default:
			h.Security = sec
			h.Address = firstNonEmpty(fallbackIP, node.Domain)
		}
	}

	switch netw {
	case "xhttp", "splithttp":
		xs, _ := ss["xhttpSettings"].(map[string]any)
		if xs == nil {
			xs, _ = ss["splithttpSettings"].(map[string]any)
		}
		h.Network = "xhttp"
		h.Mode = str(xs["mode"])
		xp := str(xs["path"])
		if h.Security == "tls" && xp != "" && xp != "/" && !strings.HasSuffix(xp, "/") && !strings.Contains(xp, "?") {
			xp += "/"
		}
		h.Path = xp
		if xh := str(xs["host"]); xh != "" {
			h.HostHeader = xh
		}
		if extra, ok := xs["extra"].(map[string]any); ok && len(extra) > 0 {
			h.Extra = map[string]any{}
			for k, v := range extra {
				if !serverOnlyXHTTPKeys[k] {
					h.Extra[k] = v
				}
			}
		}
	case "ws":
		ws, _ := ss["wsSettings"].(map[string]any)
		h.Path = str(ws["path"])
		if wh := str(ws["host"]); wh != "" {
			h.HostHeader = wh
		} else if hdrs, ok := ws["headers"].(map[string]any); ok {
			if wh := str(hdrs["Host"]); wh != "" {
				h.HostHeader = wh
			}
		}
	case "grpc":
		gs, _ := ss["grpcSettings"].(map[string]any)
		h.Path = str(gs["serviceName"])
	case "httpupgrade":
		hs, _ := ss["httpupgradeSettings"].(map[string]any)
		h.Path = str(hs["path"])
		if hh := str(hs["host"]); hh != "" {
			h.HostHeader = hh
		}
	}

	baseRemark := strings.TrimSpace(xrayconf.CountryFlag(node.Country) + " " + node.Name)
	if baseRemark == "" {
		baseRemark = node.Code
	}
	h.Remark = defaultInboundRemark(baseRemark, r.Protocol, h.Network, h.Security, r.Tag, totalSubInbounds)

	if clientJSON != "" {
		var c ProfileClient
		if json.Unmarshal([]byte(clientJSON), &c) == nil && c.Custom {
			h.Client = &c
		}
	}

	// Apply explicit per-inbound connection point overrides (host_json).
	if len(hostOverrides) > 0 {
		if v, ok := hostOverrides["remark"]; ok && v != nil {
			if s := str(v); s != "" {
				h.Remark = s
			}
		}
		if v, ok := hostOverrides["address"]; ok && v != nil {
			h.Address = str(v)
		}
		if v, ok := hostOverrides["port"]; ok && v != nil {
			if p := toInt(v); p > 0 {
				h.Port = p
			}
		}
		if v, ok := hostOverrides["security"]; ok && v != nil {
			h.Security = str(v)
		}
		if v, ok := hostOverrides["sni"]; ok && v != nil {
			h.SNI = str(v)
		}
		if v, ok := hostOverrides["host"]; ok && v != nil {
			h.HostHeader = str(v)
		}
		if v, ok := hostOverrides["path"]; ok && v != nil {
			h.Path = str(v)
		}
		if v, ok := hostOverrides["fingerprint"]; ok && v != nil {
			h.Fingerprint = str(v)
		}
		if v, ok := hostOverrides["flow"]; ok && v != nil {
			h.Flow = str(v)
		}
		if v, ok := hostOverrides["hidden"]; ok && v != nil {
			h.Hidden = v == true
		}
		if v, ok := hostOverrides["mihomo"]; ok && v != nil {
			h.Mihomo = v == true
		}
		if v, ok := hostOverrides["mihomo_x25519mlkem768"]; ok && v != nil {
			h.MLKEM = v == true
		}
		if l, ok := hostOverrides["alpn"].([]any); ok {
			h.ALPN = nil
			for _, a := range l {
				if as := str(a); as != "" {
					h.ALPN = append(h.ALPN, as)
				}
			}
		}
		if fm, ok := hostOverrides["finalmask"].(map[string]any); ok && len(fm) > 0 {
			h.FinalMask = copyMap(fm)
		}
		extraOverridden := false
		if full, ok := hostOverrides["xhttp_client_extra"].(map[string]any); ok {
			h.Extra = copyMap(full)
			mode, _ := full["mode"].(string)
			extraOverridden = mode != ""
		}
		if co, ok := hostOverrides["xhttp_client_only"].(map[string]any); ok {
			if h.Extra == nil {
				h.Extra = map[string]any{}
			}
			for k, v := range co {
				h.Extra[k] = v
			}
			mode, _ := co["mode"].(string)
			extraOverridden = extraOverridden || mode != ""
		}
		syncXHTTPMode(&h, extraOverridden)
	} else {
		syncXHTTPMode(&h, false)
	}

	if h.Address == "" || h.Port == 0 {
		return Host{}, fmt.Errorf("inbound %s: connection point has no address or port", r.Tag)
	}
	return h, nil
}

// syncXHTTPMode keeps Host.Mode aligned with extra.mode when the server leaves mode at
// "auto"/"" or when host overrides supply client-specific extra. Xray's SplitHTTPConfig.Build
// overwrites extra.Mode with the outer xhttpSettings.mode (or URI ?mode=), so leaving Host.Mode
// at "auto" would silently discard extra.mode in Xray/Happ JSON and vless:// links.
func syncXHTTPMode(h *Host, extraOverridden bool) {
	mode, _ := h.Extra["mode"].(string)
	if h.Network == "xhttp" && extraOverridden && mode != "" {
		h.Mode = mode
	} else if h.Network == "xhttp" {
		h.Mode = h.XHTTPMode()
	}
}

// XHTTPMode gives the outer mode precedence, with extra.mode as the fallback for auto.
func (h Host) XHTTPMode() string {
	if mode, _ := h.Extra["mode"].(string); mode != "" && (h.Mode == "" || h.Mode == "auto") {
		return mode
	}
	return h.Mode
}

func certDomainFromTLS(ts map[string]any) string {
	if ts == nil {
		return ""
	}
	certs, _ := ts["certificates"].([]any)
	for _, raw := range certs {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cf := str(cm["certificateFile"])
		if strings.HasPrefix(cf, "vynel:cert:") {
			return strings.TrimSpace(strings.TrimPrefix(cf, "vynel:cert:"))
		}
	}
	return ""
}

func defaultInboundRemark(base, proto, netw, sec, tag string, total int) string {
	if total <= 1 {
		return base
	}
	switch {
	case proto == "hysteria":
		return base + " · Hysteria2"
	case netw == "xhttp" && sec == "tls":
		return base + " · XHTTP TLS"
	case netw == "xhttp":
		return base + " · XHTTP"
	case netw == "ws":
		return base + " · WS"
	case netw == "grpc":
		return base + " · gRPC"
	case sec == "reality":
		return base
	default:
		return base + " · " + tag
	}
}

func xhttpOverrideHas(override map[string]any, key string) bool {
	ss, _ := override["streamSettings"].(map[string]any)
	xs, _ := ss["xhttpSettings"].(map[string]any)
	_, ok := xs[key]
	return ok
}

// SetHostOverride changes the connection point overrides of a node inbound
// (keys: remark, address, port, security, sni, host, path, fingerprint, flow, hidden, alpn, mihomo, ...; null deletes).
func (s *Service) SetHostOverride(ctx context.Context, actor Actor, niID int64, patch map[string]any) error {
	allowed := map[string]bool{
		"remark": true, "address": true, "port": true, "security": true,
		"sni": true, "host": true, "path": true, "fingerprint": true, "flow": true,
		"hidden": true, "alpn": true, "mihomo": true, "mihomo_x25519mlkem768": true,
		"finalmask": true, "xhttp_client_extra": true, "xhttp_client_only": true,
	}
	for k := range patch {
		if !allowed[k] {
			return invalid("connection point field %q cannot be overridden", k)
		}
	}
	if fm, ok := patch["finalmask"]; ok && fm != nil {
		if err := CheckFinalMask(fm); err != nil {
			return err
		}
	}
	return s.mutate(ctx, change{actor: actor, action: "host.update", entity: "node_inbound", entityID: func() int64 { return niID }, event: EvInboundChanged, diff: patch},
		func(q store.DBTX) error {
			ni, err := store.GetNodeInbound(ctx, q, niID)
			if err != nil {
				return err
			}
			ni.Host = xrayconf.MergePatch(ni.Host, patch)
			return store.UpdateNodeInbound(ctx, q, ni)
		})
}

// SubscriptionURL is the user's subscription link.
// SubPrefix is the path of subscription links: "/…/" normally, "/" when the links live at
// the domain root (a "/sub" set by hand becomes "/sub/").
func (s *Service) SubPrefix(ctx context.Context) string {
	p, _ := s.Setting(ctx, SettingSubPrefix, DefaultSubPrefix)
	if p = normalizePath(p); p == "" {
		// The prefix is set to the domain root: https://sub.example.com/<link end>.
		return "/"
	}
	return p
}

// SubBase is the subscription link without the user's part.
func (s *Service) SubBase(ctx context.Context) (string, error) {
	return s.SubscriptionURL(ctx, &store.User{})
}

func (s *Service) SubscriptionURL(ctx context.Context, u *store.User) (string, error) {
	domain, err := s.Setting(ctx, SettingSubDomain, "")
	if err != nil {
		return "", err
	}
	if domain == "" {
		return "", fmt.Errorf("subscription domain is not set: `vynel admin setting %s sub.example.com`", SettingSubDomain)
	}
	port := s.subPortStr(ctx)
	prefix := s.SubPrefix(ctx)
	host := domain
	if port != "" && port != "443" {
		host += ":" + port
	}
	return "https://" + host + prefix + u.SubToken, nil
}

// DeviceInfo is what a client tells about itself in subscription request headers.
type DeviceInfo struct {
	HWID, Platform, OSVersion, Model, UserAgent, IP string
}

// DeviceVerdict is the HWID decision for a subscription request.
type DeviceVerdict struct {
	OK     bool   `json:"ok"`
	Off    bool   `json:"off"`
	NoHWID bool   `json:"noHwid"`
	Links  bool   `json:"links"` // legacy flag, kept for API compatibility
	Full   bool   `json:"full"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
	Limit  int    `json:"limit"`
}

// devicePolicy is shared by inspection and registration. A terminal verdict does not
// need a lookup or a write; otherwise the caller checks the registered devices.
func (s *Service) devicePolicy(ctx context.Context, u *store.User, d DeviceInfo) (DeviceVerdict, bool) {
	enabled, _ := s.Setting(ctx, SettingHWIDEnabled, "true")
	if enabled != "true" || u.HWIDOff {
		return DeviceVerdict{OK: true, Off: true}, true
	}
	limit := 0
	if v, _ := s.Setting(ctx, SettingHWIDLimit, "0"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	if u.HWIDLimit != nil {
		limit = int(*u.HWIDLimit)
	}
	if d.HWID == "" {
		// No device limit: an app without HWID has nothing to count against, so let it in
		// while preserving its native subscription format (Mihomo, sing-box, Xray, Karing…).
		if limit == 0 {
			return DeviceVerdict{OK: true, NoHWID: true}, true
		}
		allow, _ := s.Setting(ctx, SettingHWIDAllowNone, "false")
		if allow == "true" {
			return DeviceVerdict{OK: true, NoHWID: true, Limit: limit}, true
		}
		return DeviceVerdict{NoHWID: true, Limit: limit,
			Reason: "Нет HWID: включите в настройках приложения или используйте Happ / KeqDroid / v2RayTun"}, true
	}
	return DeviceVerdict{Limit: limit}, false
}

// HWIDInactiveDays returns how many days of silence (no subscription fetch and no traffic)
// free a device's HWID slot; 0 disables automatic release.
func (s *Service) HWIDInactiveDays(ctx context.Context) int {
	v, _ := s.Setting(ctx, SettingHWIDInactiveDays, strconv.Itoa(DefaultHWIDInactiveDays))
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultHWIDInactiveDays
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return DefaultHWIDInactiveDays
	}
	if n <= 0 {
		return 0
	}
	return n
}

func pruneInactiveDevicesTx(ctx context.Context, q store.DBTX, userID, cutoff int64) (int, error) {
	stale, err := store.InactiveDevices(ctx, q, userID, cutoff)
	if err != nil || len(stale) == 0 {
		return 0, err
	}
	deleted := 0
	for _, d := range stale {
		if err := store.DeleteDevice(ctx, q, d.UserID, d.ID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return deleted, err
		}
		deleted++
		diff, _ := json.Marshal(map[string]any{"device": d.ID, "hwid": d.HWID, "reason": "inactive"})
		if err := store.AddAudit(ctx, q, store.AuditEntry{
			Actor:    ActorSystem.Kind,
			Action:   "device.auto_delete",
			Entity:   "user",
			EntityID: d.UserID,
			Diff:     string(diff),
		}); err != nil {
			return deleted, err
		}
		if err := store.AddEvent(ctx, q, "device.expired", d.UserID, map[string]string{"hwid": d.HWID, "model": d.Model}); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// PruneInactiveDevices removes HWID devices that have neither fetched a subscription nor
// generated traffic for SettingHWIDInactiveDays days, freeing their HWID slots.
// Live IP/connection limits are unaffected.
func (s *Service) PruneInactiveDevices(ctx context.Context) (int, error) {
	if enabled, _ := s.Setting(ctx, SettingHWIDEnabled, "true"); enabled != "true" {
		return 0, nil
	}
	days := s.HWIDInactiveDays(ctx)
	if days <= 0 {
		return 0, nil
	}
	cutoff := s.now().Unix() - int64(days)*86400
	stale, err := store.InactiveDevices(ctx, s.st.DB, 0, cutoff)
	if err != nil || len(stale) == 0 {
		return 0, err
	}
	var deleted int
	err = s.st.Tx(ctx, func(q store.DBTX) error {
		n, err := pruneInactiveDevicesTx(ctx, q, 0, cutoff)
		deleted = n
		return err
	})
	if err == nil && deleted > 0 {
		s.Invalidate()
	}
	return deleted, err
}

// PreviewDevice evaluates access without registering or touching a device.
func (s *Service) PreviewDevice(ctx context.Context, u *store.User, d DeviceInfo) (DeviceVerdict, error) {
	v, done := s.devicePolicy(ctx, u, d)
	if done {
		return v, nil
	}
	devices, err := s.Devices(ctx, u.ID)
	if err != nil {
		return v, err
	}
	v.Count = len(devices)
	for _, device := range devices {
		if device.HWID == d.HWID {
			v.OK = true
			return v, nil
		}
	}
	if days := s.HWIDInactiveDays(ctx); days > 0 {
		cutoff := s.now().Unix() - int64(days)*86400
		stale, err := store.InactiveDevices(ctx, s.st.DB, u.ID, cutoff)
		if err != nil {
			return v, err
		}
		v.Count = max(0, v.Count-len(stale))
	}
	if v.Limit > 0 && v.Count >= v.Limit {
		v.Full = true
		v.Reason = fmt.Sprintf("Лимит устройств (%d/%d): удалите старое на странице подписки", v.Count, v.Limit)
		return v, nil
	}
	v.OK = true
	return v, nil
}

// CheckDevice applies the HWID policy (docs/ARCHITECTURE.md §8.2) and registers new devices.
func (s *Service) CheckDevice(ctx context.Context, u *store.User, d DeviceInfo) (DeviceVerdict, error) {
	v, done := s.devicePolicy(ctx, u, d)
	if done {
		return v, nil
	}
	limit := v.Limit
	if count, ok := s.knownDevice(u.ID, d.HWID); ok {
		return DeviceVerdict{OK: true, Limit: limit, Count: count}, nil // seen a moment ago: nothing to write
	}
	inactiveDays := s.HWIDInactiveDays(ctx)
	pruned := false
	err := s.st.Tx(ctx, func(q store.DBTX) error {
		now := s.now().Unix()
		dev := &store.Device{UserID: u.ID, HWID: d.HWID, Platform: d.Platform, OSVersion: d.OSVersion, Model: d.Model,
			UserAgent: d.UserAgent, FirstSeen: now, LastSeen: now, LastIP: d.IP}
		known, err := store.TouchDevice(ctx, q, dev)
		if err != nil {
			return err
		}
		if !known && inactiveDays > 0 {
			n, err := pruneInactiveDevicesTx(ctx, q, u.ID, now-int64(inactiveDays)*86400)
			if err != nil {
				return err
			}
			pruned = n > 0
		}
		if v.Count, err = store.CountDevices(ctx, q, u.ID); err != nil {
			return err
		}
		if known {
			v.OK = true
			return nil
		}
		if limit > 0 && v.Count >= limit {
			v.Reason, v.Full = fmt.Sprintf("Лимит устройств (%d/%d): удалите старое на странице подписки", v.Count, limit), true
			return store.AddEvent(ctx, q, "device.limit_reached", u.ID, map[string]string{"hwid": d.HWID, "model": d.Model})
		}
		if err := store.AddDevice(ctx, q, dev); err != nil {
			return err
		}
		v.OK, v.Count = true, v.Count+1
		return store.AddEvent(ctx, q, "device.added", u.ID, map[string]string{"hwid": d.HWID, "model": d.Model})
	})
	if err == nil && pruned {
		s.Invalidate()
	}
	if err == nil && v.OK {
		s.rememberDevice(u.ID, d.HWID, v.Count)
	}
	return v, err
}

// Devices lists a user's devices.
func (s *Service) Devices(ctx context.Context, userID int64) ([]*store.Device, error) {
	return store.ListDevices(ctx, s.st.DB, userID)
}

// DeleteDevice frees a device slot.
func (s *Service) DeleteDevice(ctx context.Context, actor Actor, userID, deviceID int64) error {
	return s.mutate(ctx, change{actor: actor, action: "device.delete", entity: "user", entityID: func() int64 { return userID }, diff: map[string]int64{"device": deviceID}},
		func(q store.DBTX) error { return store.DeleteDevice(ctx, q, userID, deviceID) })
}

// TouchSubscription records a subscription fetch.
// A fetch less than a minute after the last recorded one is not written again: apps refresh
// often, and the panel only shows "last updated".
func (s *Service) TouchSubscription(ctx context.Context, userID int64, ua string) error {
	now := s.now()
	if s.subscriptionTouched(userID, now) {
		return nil
	}
	return store.TouchSubscription(ctx, s.st.DB, userID, now.Unix(), ua)
}

// UserBySubToken loads a user by subscription token.
func (s *Service) UserBySubToken(ctx context.Context, token string) (*store.User, error) {
	return store.GetUserBySubToken(ctx, s.st.DB, token)
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func firstString(v any) string {
	if l, ok := v.([]any); ok && len(l) > 0 {
		s, _ := l[0].(string)
		return s
	}
	return ""
}
