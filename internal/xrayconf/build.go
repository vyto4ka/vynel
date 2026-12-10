package xrayconf

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// DefaultBaseJSON is the shared base config (docs/PROFILES.md §2): the same log/outbounds/routing
// as the working RemnaSetup profile.
const DefaultBaseJSON = `{
  "log": { "loglevel": "none" },
  "outbounds": [
    { "tag": "DIRECT", "protocol": "freedom", "settings": { "domainStrategy": "UseIPv4" } },
    { "tag": "BLOCK", "protocol": "blackhole" }
  ],
  "routing": {
    "rules": [
      { "ip": ["geoip:private"], "outboundTag": "BLOCK" },
      { "domain": ["geosite:private"], "outboundTag": "BLOCK" },
      { "protocol": ["bittorrent"], "outboundTag": "BLOCK" },
      { "network": "tcp,udp", "outboundTag": "DIRECT" }
    ]
  }
}`

// DirectTag is the default outbound the egress rules clone.
const DirectTag = "DIRECT"

// IPBlockTag is the blackhole outbound of addresses over a user's limit (docs/USER_GUIDE.md
// §6.1): the agent routes them there through the routing API.
const IPBlockTag = "VYNEL_BLOCK"

// WarpTag is the panel-managed Cloudflare WARP WireGuard/MASQUE outbound tag.
const WarpTag = "VYNEL_WARP"

// WarpProbeTag is the temporary loopback SOCKS5 inbound tag added via HandlerService during
// live WARP checks so the probe reuses the running VYNEL_WARP session without key collision.
const WarpProbeTag = "VYNEL_WARP_PROBE"

// WarpConfig describes the panel-managed MASQUE/WireGuard WARP outbound and routing rules for one node.
type WarpConfig struct {
	Transport      string // "masque-h3" | "masque-h2" | "wireguard" (empty defaults by key format)
	SecretKey      string
	Addresses      []string
	PeerPublicKey  string
	PresharedKey   string
	Reserved       []int
	Endpoint       string
	MTU            int
	Keepalive      int
	DomainStrategy string
	SendThrough    string
	RouteAll       bool
	Domains        []string
	IPs            []string
}

// Client is a user written into an inbound's clients list.
type Client struct {
	Email string `json:"email"` // stable user key for stats, never the username
	ID    string `json:"id"`    // VLESS UUID
	Flow  string `json:"flow,omitempty"`
}

// NodeConfig is the input to BuildConfig.
type NodeConfig struct {
	Base     map[string]any
	Inbounds []*RenderedInbound
	Clients  map[string][]Client // by inbound tag; may be nil (users added later via API)
	APIAddr  string              // e.g. 127.0.0.1:10085
	// Outbounds are added after the base ones (cascades to other nodes); FrontRules go before
	// the base routing rules, which usually end with a catch-all.
	Outbounds  []any
	FrontRules []any
	// Warp configures the optional panel-managed Cloudflare WARP outbound and routing rules.
	Warp *WarpConfig
}

// SystemKeys are the top-level sections the panel owns. They are hidden from the editor.
var SystemKeys = []string{"api", "stats", "policy"}

// ParseBase decodes a base config and rejects sections the panel manages itself.
func ParseBase(raw string) (map[string]any, error) {
	var base map[string]any
	if err := json.Unmarshal([]byte(raw), &base); err != nil {
		return nil, fmt.Errorf("base config: %w", err)
	}
	for _, k := range append([]string{"inbounds"}, SystemKeys...) {
		if _, ok := base[k]; ok {
			return nil, fmt.Errorf("base config: %q is managed by the panel and must not be set", k)
		}
	}
	return base, nil
}

// BuildConfig assembles the full Xray config for a node.
func BuildConfig(nc NodeConfig) (map[string]any, error) {
	if nc.APIAddr == "" {
		return nil, fmt.Errorf("api address is required")
	}
	apiHost, apiPort, err := net.SplitHostPort(strings.TrimSpace(nc.APIAddr))
	if err != nil {
		return nil, fmt.Errorf("api address: %w", err)
	}
	apiHost, apiPort = NormalizeListenAddress(apiHost), strings.TrimSpace(apiPort)
	cfg := deepCopy(nc.Base)
	if cfg == nil {
		cfg = map[string]any{}
	}

	seenTags := map[string]bool{}
	type listener struct {
		address, transport, tag string
		ports                   portRange
	}
	var seenListen []listener
	seenSockets := map[string]string{}
	if port, err := net.LookupPort("tcp", apiPort); err == nil && port > 0 {
		seenListen = append(seenListen, listener{apiHost, "tcp", "api", portRange{port, port}})
	}
	inbounds := make([]any, 0, len(nc.Inbounds))
	for _, r := range nc.Inbounds {
		if seenTags[r.Tag] {
			return nil, fmt.Errorf("duplicate inbound tag %s", r.Tag)
		}
		seenTags[r.Tag] = true
		in := deepCopy(r.Inbound)
		address, hasListen := in["listen"].(string)
		address = nonEmpty(NormalizeListenAddress(address), "0.0.0.0")
		if hasListen {
			in["listen"] = address
		}
		if IsUnixListenAddress(address) {
			if other, ok := seenSockets[address]; ok {
				return nil, fmt.Errorf("inbounds %s and %s both listen on Unix socket %s", other, r.Tag, address)
			}
			seenSockets[address] = r.Tag
		} else {
			ranges := listenPortRanges(r.Inbound["port"])
			previous := seenListen
			for _, transport := range Transports(r.Inbound) {
				for _, ports := range ranges {
					for _, other := range previous {
						port := max(ports.first, other.ports.first)
						if other.transport == transport && port <= min(ports.last, other.ports.last) &&
							ListenAddressesOverlap(address, other.address) {
							return nil, fmt.Errorf("inbounds %s and %s both listen on %s %s", other.tag, r.Tag, transport, net.JoinHostPort(address, strconv.Itoa(port)))
						}
					}
					seenListen = append(seenListen, listener{address, transport, r.Tag, ports})
				}
			}
		}
		if AcceptsClients(r.Protocol) {
			settings, ok := in["settings"].(map[string]any)
			if !ok {
				settings = map[string]any{}
				in["settings"] = settings
			}
			settings["clients"] = clientsJSON(nc.Clients[r.Tag], r.Protocol, r.Flow)
		}
		inbounds = append(inbounds, in)
	}
	cfg["inbounds"] = inbounds

	// WARP rules go before DIRECT@<ip> egress rules and before the catch-all DIRECT rule,
	// while keeping base BLOCK rules and cascade FrontRules ahead of WARP.
	if err := addWarp(cfg, nc.Warp); err != nil {
		return nil, err
	}
	if err := addEgress(cfg, nc.Inbounds); err != nil {
		return nil, err
	}
	if len(nc.Outbounds) > 0 {
		obs, _ := cfg["outbounds"].([]any)
		cfg["outbounds"] = append(obs, deepCopy(map[string]any{"l": nc.Outbounds})["l"].([]any)...)
	}
	if len(nc.FrontRules) > 0 {
		routing, _ := cfg["routing"].(map[string]any)
		if routing == nil {
			routing = map[string]any{}
			cfg["routing"] = routing
		}
		rules, _ := routing["rules"].([]any)
		routing["rules"] = append(deepCopy(map[string]any{"l": nc.FrontRules})["l"].([]any), rules...)
	}

	obs, _ := cfg["outbounds"].([]any)
	hasBlock := false
	for _, o := range obs {
		if m, ok := o.(map[string]any); ok && m["tag"] == IPBlockTag {
			hasBlock = true
		}
	}
	if !hasBlock {
		// Last: the first outbound stays the default.
		cfg["outbounds"] = append(obs, map[string]any{"tag": IPBlockTag, "protocol": "blackhole"})
	}

	if routing, ok := cfg["routing"].(map[string]any); ok {
		rules, _ := routing["rules"].([]any)
		uniqueRuleTags(rules)
	}

	// Without a routing section Xray runs a stub router that refuses rules added through the API
	// (the blocks of addresses over the limit): there is always one.
	if _, ok := cfg["routing"].(map[string]any); !ok {
		cfg["routing"] = map[string]any{"rules": []any{}}
	}

	cfg["api"] = map[string]any{
		"tag":      "api",
		"listen":   net.JoinHostPort(apiHost, apiPort),
		"services": []any{"HandlerService", "StatsService", "LoggerService", "RoutingService"},
	}
	cfg["stats"] = map[string]any{}
	cfg["policy"] = map[string]any{
		"levels": map[string]any{
			"0": map[string]any{
				"statsUserUplink":   true,
				"statsUserDownlink": true,
				"statsUserOnline":   true,
			},
		},
		"system": map[string]any{
			"statsInboundUplink":    true,
			"statsInboundDownlink":  true,
			"statsOutboundUplink":   true,
			"statsOutboundDownlink": true,
		},
	}
	return cfg, nil
}

// AcceptsClients reports whether panel users should be injected into an inbound's settings.clients.
// Internal helpers like dokodemo-door, socks, http, or wireguard keep their own settings untouched.
func AcceptsClients(protocol string) bool {
	switch protocol {
	case "vless", "vmess", "trojan", "hysteria":
		return true
	}
	return false
}

// ClientJSON renders one client entry for the inbound's protocol. Hysteria2 and Trojan users
// authenticate with a password/auth string: the user's UUID is used as one, so a user has a
// single secret everywhere.
func ClientJSON(c Client, protocol, flow string) map[string]any {
	switch protocol {
	case "hysteria":
		return map[string]any{"auth": c.ID, "email": c.Email, "level": 0}
	case "trojan":
		return map[string]any{"password": c.ID, "email": c.Email, "level": 0}
	}
	m := map[string]any{"id": c.ID, "email": c.Email, "level": 0}
	if c.Flow != "" {
		flow = c.Flow
	}
	if flow != "" {
		m["flow"] = flow
	}
	return m
}

func clientsJSON(cs []Client, protocol, flow string) []any {
	sorted := append([]Client(nil), cs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Email < sorted[j].Email })
	out := make([]any, 0, len(sorted))
	for _, c := range sorted {
		out = append(out, ClientJSON(c, protocol, flow))
	}
	return out
}

// NormalizeListenAddress trims a listen address and normalizes the spelling of localhost.
func NormalizeListenAddress(address string) string {
	address = strings.TrimSpace(address)
	if strings.EqualFold(address, "localhost") {
		return "localhost"
	}
	return address
}

// NormalizeBind canonicalizes a web server bind. All wildcard spellings bind both families.
func NormalizeBind(bind string) string {
	bind = NormalizeListenAddress(bind)
	ip, err := netip.ParseAddr(bind)
	if err != nil {
		return bind
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() {
		return ""
	}
	return ip.String()
}

// IsUnixListenAddress reports whether the address names a filesystem or abstract socket.
func IsUnixListenAddress(address string) bool {
	return strings.HasPrefix(address, "/") || strings.HasPrefix(address, "@")
}

// ListenAddressesOverlap compares binds. Wildcards are dual-stack and localhost covers both loopbacks.
func ListenAddressesOverlap(a, b string) bool {
	a, b = NormalizeBind(a), NormalizeBind(b)
	switch {
	case a == b:
		return true
	case IsUnixListenAddress(a) || IsUnixListenAddress(b):
		return false
	case a == "" || b == "":
		return true
	case a == "localhost":
		return b == "127.0.0.1" || b == "::1"
	case b == "localhost":
		return a == "127.0.0.1" || a == "::1"
	}
	return false
}

// Transport returns the first transport, preferring TCP for inbounds that also listen on UDP.
func Transport(in map[string]any) string {
	return Transports(in)[0]
}

// Transports returns the socket protocols an inbound listens on.
func Transports(in map[string]any) []string {
	proto, _ := in["protocol"].(string)
	if proto == "hysteria" || proto == "wireguard" {
		return []string{"udp"}
	}
	ss, _ := in["streamSettings"].(map[string]any)
	switch ss["network"] {
	case "hysteria", "kcp", "mkcp":
		return []string{"udp"}
	}
	if proto == "dokodemo-door" || proto == "shadowsocks" {
		settings, _ := in["settings"].(map[string]any)
		networks := stringSlice(settings["network"])
		if network, ok := settings["network"].(string); ok {
			networks = strings.Split(network, ",")
		}
		var tcp, udp bool
		for _, name := range networks {
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "tcp":
				tcp = true
			case "udp":
				udp = true
			}
		}
		if udp {
			if tcp {
				return []string{"tcp", "udp"}
			}
			return []string{"udp"}
		}
	}
	return []string{"tcp"}
}

// findDirectOutbound locates the primary direct outbound in cfg["outbounds"]: matching tag
// "DIRECT" case-insensitively ("DIRECT", "direct") or an untagged "freedom" outbound.
func findDirectOutbound(cfg map[string]any) (map[string]any, string) {
	outbounds, _ := cfg["outbounds"].([]any)
	for _, o := range outbounds {
		m, ok := o.(map[string]any)
		if !ok {
			continue
		}
		if tag, _ := m["tag"].(string); strings.EqualFold(tag, DirectTag) {
			return m, tag
		}
	}
	for _, o := range outbounds {
		m, ok := o.(map[string]any)
		if !ok {
			continue
		}
		proto, _ := m["protocol"].(string)
		tag, _ := m["tag"].(string)
		if proto == "freedom" && tag == "" {
			m["tag"] = DirectTag
			return m, DirectTag
		}
	}
	return nil, DirectTag
}

// addEgress makes traffic from inbounds with an egress IP leave through that IP
// (docs/INBOUNDS.md §2.4): a DIRECT@ip outbound with sendThrough plus an inboundTag rule
// inserted before the first DIRECT rule for each inbound, so block rules still apply first.
func addEgress(cfg map[string]any, inbounds []*RenderedInbound) error {
	byIP := map[string][]string{}
	var ips []string
	for _, r := range inbounds {
		if r.EgressIP == "" {
			continue
		}
		if net.ParseIP(r.EgressIP) == nil {
			return fmt.Errorf("inbound %s: bad egress IP %q", r.Tag, r.EgressIP)
		}
		if _, ok := byIP[r.EgressIP]; !ok {
			ips = append(ips, r.EgressIP)
		}
		byIP[r.EgressIP] = append(byIP[r.EgressIP], r.Tag)
	}
	if len(ips) == 0 {
		return nil
	}
	direct, directTag := findDirectOutbound(cfg)
	if direct == nil {
		return fmt.Errorf("base config has no %q outbound to clone for egress", DirectTag)
	}
	outbounds, _ := cfg["outbounds"].([]any)
	var rules []any
	for _, ip := range ips {
		tag := directTag + "@" + ip
		o := deepCopy(direct)
		o["tag"] = tag
		o["sendThrough"] = ip
		outbounds = append(outbounds, o)
		tags := make([]any, 0, len(byIP[ip]))
		for _, t := range byIP[ip] {
			tags = append(tags, t)
		}
		rules = append(rules, map[string]any{"inboundTag": tags, "outboundTag": tag})
	}
	cfg["outbounds"] = outbounds

	routing, _ := cfg["routing"].(map[string]any)
	if routing == nil {
		routing = map[string]any{}
		cfg["routing"] = routing
	}
	insertBeforeDirectRules(routing, directTag, rules)
	return nil
}

// addWarp appends the VYNEL_WARP WireGuard outbound (always with noKernelTun=true) and inserts
// WARP routing rules before the first DIRECT rule for each inbound.
func addWarp(cfg map[string]any, w *WarpConfig) error {
	if w == nil || w.SecretKey == "" {
		return nil
	}
	if len(w.Addresses) == 0 {
		return fmt.Errorf("warp: at least one interface address is required")
	}
	if w.Endpoint == "" {
		return fmt.Errorf("warp: endpoint is required")
	}
	if !w.RouteAll && len(w.Domains) == 0 && len(w.IPs) == 0 {
		return nil
	}

	outbounds, _ := cfg["outbounds"].([]any)
	for _, o := range outbounds {
		if m, ok := o.(map[string]any); ok && m["tag"] == WarpTag {
			return fmt.Errorf("base config already defines outbound %q", WarpTag)
		}
	}

	addrs := make([]any, 0, len(w.Addresses))
	for _, a := range w.Addresses {
		addrs = append(addrs, a)
	}
	mtu := w.MTU
	if mtu <= 0 {
		mtu = 1280
	}
	ds := w.DomainStrategy
	if ds == "" {
		ds = "ForceIPv4v6"
	}

	transport := w.Transport
	if transport == "" {
		if strings.Contains(w.SecretKey, "PRIVATE KEY") {
			transport = "masque-h3"
		} else {
			transport = "wireguard"
		}
	}

	var outbound map[string]any
	if transport == "masque-h3" || transport == "masque-h2" {
		if w.PeerPublicKey == "" {
			return fmt.Errorf("warp masque: peerPublicKey is required")
		}
		epHost, epPortStr, err := net.SplitHostPort(w.Endpoint)
		if err != nil {
			epHost = w.Endpoint
			epPortStr = "443"
		}
		epPort, err := strconv.Atoi(epPortStr)
		if err != nil || epPort <= 0 {
			epPort = 443
		}
		alpn := "h3"
		if transport == "masque-h2" {
			alpn = "h2"
		}
		outbound = map[string]any{
			"tag":            WarpTag,
			"protocol":       "masque",
			"targetStrategy": ds,
			"settings": map[string]any{
				"address": epHost,
				"port":    epPort,
			},
			"streamSettings": map[string]any{
				"network":  "masque",
				"security": "tls",
				"sockopt": map[string]any{
					"domainStrategy": ds,
				},
				"tlsSettings": map[string]any{
					"serverName": "consumer-masque.cloudflareclient.com",
					"alpn":       []any{alpn},
				},
				"masqueSettings": map[string]any{
					"warp": map[string]any{
						"privateKey": w.SecretKey,
						"publicKey":  w.PeerPublicKey,
						"address":    addrs,
					},
				},
			},
		}
	} else {
		peerPub := w.PeerPublicKey
		if peerPub == "" {
			peerPub = "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
		}
		peer := map[string]any{
			"publicKey":  peerPub,
			"endpoint":   w.Endpoint,
			"allowedIPs": []any{"0.0.0.0/0", "::/0"},
		}
		if w.Keepalive > 0 {
			peer["keepAlive"] = w.Keepalive
		}
		if w.PresharedKey != "" {
			peer["preSharedKey"] = w.PresharedKey
		}
		settings := map[string]any{
			"noKernelTun":    true,
			"secretKey":      w.SecretKey,
			"address":        addrs,
			"peers":          []any{peer},
			"mtu":            mtu,
			"domainStrategy": ds,
		}
		if len(w.Reserved) == 3 {
			settings["reserved"] = []any{w.Reserved[0], w.Reserved[1], w.Reserved[2]}
		}
		outbound = map[string]any{
			"tag":            WarpTag,
			"protocol":       "wireguard",
			"targetStrategy": ds,
			"streamSettings": map[string]any{
				"sockopt": map[string]any{
					"domainStrategy": ds,
				},
			},
			"settings": settings,
		}
	}
	if w.SendThrough != "" {
		if net.ParseIP(w.SendThrough) == nil {
			return fmt.Errorf("warp: bad sendThrough IP %q", w.SendThrough)
		}
		outbound["sendThrough"] = w.SendThrough
	}
	cfg["outbounds"] = append(outbounds, outbound)

	rules := []any{
		map[string]any{
			"ruleTag":     "WARP_PROBE",
			"inboundTag":  []any{WarpProbeTag},
			"outboundTag": WarpTag,
		},
	}
	if w.RouteAll {
		rules = append(rules, map[string]any{
			"ruleTag":     "WARP_ALL",
			"network":     "tcp,udp",
			"outboundTag": WarpTag,
		})
	} else {
		if len(w.Domains) > 0 {
			doms := make([]any, 0, len(w.Domains))
			for _, d := range w.Domains {
				doms = append(doms, d)
			}
			rules = append(rules, map[string]any{
				"ruleTag":     "WARP_DOM",
				"domain":      doms,
				"outboundTag": WarpTag,
			})
		}
		if len(w.IPs) > 0 {
			ips := make([]any, 0, len(w.IPs))
			for _, ip := range w.IPs {
				ips = append(ips, ip)
			}
			rules = append(rules, map[string]any{
				"ruleTag":     "WARP_IP",
				"ip":          ips,
				"outboundTag": WarpTag,
			})
		}
	}

	routing, _ := cfg["routing"].(map[string]any)
	if routing == nil {
		routing = map[string]any{}
		cfg["routing"] = routing
	}
	if len(w.IPs) > 0 {
		if cur, _ := routing["domainStrategy"].(string); cur == "" {
			routing["domainStrategy"] = "IPIfNonMatch"
		}
	}
	_, directTag := findDirectOutbound(cfg)
	insertBeforeDirectRules(routing, directTag, rules)
	return nil
}

func insertBeforeDirectRules(routing map[string]any, directTag string, rules []any) {
	existing, _ := routing["rules"].([]any)
	merged := make([]any, 0, len(existing)+len(rules))
	covered := map[string]bool{}
	insert := func(directScope []string) {
		for _, raw := range rules {
			rule := raw.(map[string]any)
			scope := routingInboundTags(rule)
			candidates := scope
			if len(directScope) > 0 {
				candidates = directScope
			} else if len(scope) == 0 {
				// Earlier scoped rules already handle their tags for this unscoped rule.
				merged = append(merged, rule)
				continue
			}
			var tags []any
			for _, tag := range candidates {
				if !covered[tag] && (len(scope) == 0 || slices.Contains(scope, tag)) {
					tags = append(tags, tag)
				}
			}
			if len(tags) > 0 {
				if len(directScope) > 0 || len(tags) != len(scope) {
					rule = maps.Clone(rule)
					rule["inboundTag"] = tags
				}
				merged = append(merged, rule)
			}
		}
	}
	for i, r := range existing {
		rule, _ := r.(map[string]any)
		if tag, _ := rule["outboundTag"].(string); strings.EqualFold(tag, directTag) {
			directScope := routingInboundTags(rule)
			insert(directScope)
			if len(directScope) == 0 {
				routing["rules"] = append(merged, existing[i:]...)
				return
			}
			for _, tag := range directScope {
				covered[tag] = true
			}
		}
		merged = append(merged, r)
	}
	insert(nil)
	routing["rules"] = merged
}

// uniqueRuleTags renames repeated ruleTags (Xray refuses duplicates); the first occurrence keeps its name.
func uniqueRuleTags(rules []any) {
	taken := map[string]bool{}
	for _, raw := range rules {
		if rule, ok := raw.(map[string]any); ok {
			if tag, _ := rule["ruleTag"].(string); tag != "" {
				taken[tag] = true
			}
		}
	}
	seen := map[string]bool{}
	for i, raw := range rules {
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := rule["ruleTag"].(string)
		if tag == "" {
			continue
		}
		if !seen[tag] {
			seen[tag] = true
			continue
		}
		next := tag
		for n := 2; taken[next]; n++ {
			next = fmt.Sprintf("%s-%d", tag, n)
		}
		taken[next], seen[next] = true, true
		rule = maps.Clone(rule)
		rule["ruleTag"] = next
		rules[i] = rule
	}
}

func routingInboundTags(rule map[string]any) []string {
	switch tags := rule["inboundTag"].(type) {
	case string:
		var out []string
		for _, tag := range strings.Split(tags, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				out = append(out, tag)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(tags))
		for _, tag := range tags {
			if s, ok := tag.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
