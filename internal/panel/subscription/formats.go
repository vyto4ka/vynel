// Package subscription serves subscription URLs in the format each client understands
// (docs/ARCHITECTURE.md §8).
package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

// Format is a subscription body format.
type Format string

// Supported formats.
const (
	FormatBase64  Format = "base64"  // vless:// and hysteria2:// links, one per line, base64 (v2rayN/NG, v2RayTun, Streisand, Hiddify, keqwrt)
	FormatMihomo  Format = "mihomo"  // Clash Meta / Mihomo / FlClash / Stash YAML
	FormatSingBox Format = "singbox" // full sing-box JSON (SFA/SFI)
	FormatKaring  Format = "karing"  // sing-box outbounds + remote rule sets imported by Karing
	FormatHapp    Format = "happ"    // JSON array of full Xray configs in Happ format (meta, split DNS, routing, balancers)
	FormatXray    Format = "xray"    // JSON array of full Xray client configs
	FormatHTML    Format = "html"    // page for browsers
)

// ParseFormat accepts a format name or alias.
func ParseFormat(s string) (Format, bool) {
	switch strings.ToLower(s) {
	case "base64", "v2ray", "links", "raw":
		return FormatBase64, true
	case "mihomo", "clash", "clash-meta", "stash":
		return FormatMihomo, true
	case "singbox", "sing-box", "sb":
		return FormatSingBox, true
	case "karing":
		return FormatKaring, true
	case "happ", "happ-json":
		return FormatHapp, true
	case "xray", "json", "xray-json":
		return FormatXray, true
	case "html":
		return FormatHTML, true
	}
	return "", false
}

// Supports reports whether a format can express a host. Upstream sing-box gets plain TCP/Hysteria2
// hosts only: it has no XHTTP. Karing's sing-box-extended fork supports VLESS XHTTP. Mihomo gets
// XHTTP hosts only when the template opts in (host.mihomo). Hosts with REALITY ML-DSA-65 (pqv)
// require an Xray core and are not downgraded to cores that cannot verify pqv.
func (f Format) Supports(h service.Host) bool {
	if h.Balancer != nil {
		switch f {
		case FormatXray, FormatHapp, FormatMihomo, FormatSingBox:
			return len(compatibleMembers(f, h.Balancer)) > 0
		default:
			return false
		}
	}
	if f == FormatBase64 {
		return h.SupportsLink()
	}
	if h.Raw == "" && (h.Protocol == "vmess" || h.Protocol == "trojan") {
		switch f {
		case FormatMihomo, FormatSingBox, FormatKaring:
			return h.Network == "tcp" && h.PQV == "" && h.Security != "reality"
		}
	}
	switch f {
	case FormatMihomo:
		return h.Raw == "" && h.PQV == "" && (h.Network == "tcp" || h.Network == "hysteria" || (h.Network == "xhttp" && h.Mihomo))
	case FormatSingBox:
		return h.Raw == "" && h.PQV == "" && (h.Network == "tcp" || h.Network == "hysteria")
	case FormatKaring:
		if h.Raw != "" {
			_, ok := karingLink(h.Raw)
			return ok
		}
		return h.PQV == "" && (h.Network == "tcp" || h.Network == "hysteria" || h.Network == "xhttp")
	case FormatHapp:
		if h.Raw != "" {
			_, _, ok := xrayRawOutbound(h.Raw, "proxy")
			return ok
		}
		return true
	}
	return h.Raw == ""
}

// StubUUID marks a stub server carrying a message instead of a real endpoint.
const StubUUID = "00000000-0000-0000-0000-000000000000"

// Stub is a fake server whose name explains why there are no real ones.
func Stub(message string) service.Host {
	return service.Host{Tag: "stub", Remark: message, Protocol: "vless", Network: "tcp", Security: "none", Address: "0.0.0.0", Port: 1}
}

// Link renders a share link for the host's protocol.
func Link(h service.Host, uuid string) string {
	return service.HostLink(h, cred(h, uuid))
}

// linkForUA renders a URI link for the requesting client. v2RayTun supports the fm query parameter
// carrying a JSON finalmask object; other link clients receive the standard URI unchanged.
func linkForUA(h service.Host, uuid, ua string) string {
	l := Link(h, uuid)
	if h.Raw != "" || h.Protocol != "vless" || len(h.FinalMask) == 0 || !v2rayTunClient.MatchString(ua) {
		return l
	}
	b, err := json.Marshal(h.FinalMask)
	if err != nil {
		return l
	}
	fmParam := "fm=" + strings.ReplaceAll(url.QueryEscape(string(b)), "+", "%20")
	base, frag, hasFrag := strings.Cut(l, "#")
	sep := "&"
	if !strings.Contains(base, "?") {
		sep = "?"
	}
	if hasFrag {
		return base + sep + fmParam + "#" + frag
	}
	return base + sep + fmParam
}

// Base64 renders links for v2ray-style clients.
func Base64(hosts []service.Host, uuid string) []byte {
	lines := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if l := Link(h, uuid); l != "" {
			lines = append(lines, l)
		}
	}
	return []byte(base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n"))))
}

// uniqueNames makes remarks unique (Mihomo and sing-box key proxies by name): a repeated name
// gets the first free number, checked against every name given out, so "NL", "NL 2", "NL"
// become "NL", "NL 2", "NL 3".
func uniqueNames(hosts []service.Host, reserved ...string) []string {
	taken := map[string]bool{}
	for _, name := range reserved {
		taken[name] = true
	}
	out := make([]string, len(hosts))
	for i, h := range hosts {
		base := h.Remark
		if base == "" {
			base = h.Tag
		}
		name := base
		for n := 2; taken[name]; n++ {
			name = fmt.Sprintf("%s %d", base, n)
		}
		taken[name] = true
		out[i] = name
	}
	return out
}

// Mihomo renders a Clash Meta / Mihomo profile.
func Mihomo(hosts []service.Host, uuid string, r service.ClientRouting) ([]byte, error) {
	proxies, balancerGroups, topEntries, plainNames := buildMihomoEntries(hosts, uuid, "VPN", "Auto", "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL")
	vpnProxies := append([]string(nil), topEntries...)
	groups := []map[string]any{}
	if len(plainNames) > 0 {
		vpnProxies = append([]string{"Auto"}, vpnProxies...)
		groups = append(groups,
			map[string]any{"name": "VPN", "type": "select", "proxies": vpnProxies},
			map[string]any{"name": "Auto", "type": "url-test", "url": "https://www.gstatic.com/generate_204", "interval": 300, "tolerance": 50, "proxies": plainNames},
		)
	} else {
		groups = append(groups, map[string]any{"name": "VPN", "type": "select", "proxies": vpnProxies})
	}
	groups = append(groups, balancerGroups...)
	doc := map[string]any{
		"mixed-port": 7890, "allow-lan": false, "mode": "rule", "log-level": "warning", "ipv6": false,
		"unified-delay": true, "tcp-concurrent": true,
		"proxies":      proxies,
		"proxy-groups": groups,
		"rules":        mihomoRules(r, "VPN"),
	}
	if dns := mihomoDNS(r, "VPN"); dns != nil {
		doc["dns"] = dns
	}
	return yaml.Marshal(doc)
}

// mihomoProxies renders the hosts as Mihomo proxies, with their (unique) names.
func mihomoProxies(hosts []service.Host, uuid string, reserved ...string) ([]map[string]any, []string) {
	names := uniqueNames(hosts, reserved...)
	proxies := make([]map[string]any, 0, len(hosts))
	for i, h := range hosts {
		uuid := cred(h, uuid)
		if h.Protocol == "hysteria" {
			p := map[string]any{"name": names[i], "type": "hysteria2", "server": h.Address, "port": h.Port, "password": uuid, "udp": true}
			if h.SNI != "" {
				p["sni"] = h.SNI
			}
			if len(h.ALPN) > 0 {
				p["alpn"] = h.ALPN
			}
			proxies = append(proxies, p)
			continue
		}
		p := map[string]any{
			"name": names[i], "type": "vless", "server": h.Address, "port": h.Port, "uuid": uuid,
			"network": "tcp", "udp": true,
		}
		sniKey := "servername"
		switch h.Protocol {
		case "vmess":
			p["type"], p["alterId"], p["cipher"] = "vmess", 0, "auto"
		case "trojan":
			sniKey = "sni"
			p["type"], p["password"] = "trojan", uuid
			delete(p, "uuid")
		}
		switch h.Security {
		case "reality":
			p["tls"] = true
			p[sniKey] = h.SNI
			ro := map[string]any{"public-key": h.PublicKey, "short-id": h.ShortID}
			if h.MLKEM {
				ro["support-x25519mlkem768"] = true
			}
			p["reality-opts"] = ro
			p["client-fingerprint"] = mihomoFingerprint(h.Fingerprint)
		case "tls":
			p["tls"] = true
			p[sniKey] = h.SNI
			if h.Fingerprint != "" {
				p["client-fingerprint"] = mihomoFingerprint(h.Fingerprint)
			}
			if len(h.ALPN) > 0 {
				p["alpn"] = h.ALPN
			}
		}
		if h.Flow != "" {
			p["flow"] = h.Flow
		}
		if h.Network == "xhttp" {
			p["network"] = "xhttp"
			p["xhttp-opts"] = mihomoXHTTP(h)
		}
		proxies = append(proxies, p)
	}
	return proxies, names
}

// mihomoFingerprint maps uTLS names Mihomo does not know ("randomized") to its closest one.
func mihomoFingerprint(fp string) string {
	if fp == "randomized" || fp == "randomizednoalpn" {
		return "random"
	}
	return fp
}

// mihomoXHTTPKeys maps Xray xhttp extra keys to Mihomo xhttp-opts (adapter/outbound/vless.go).
// sessionIDPlacement/sessionIDKey have no Mihomo twin: session-placement/session-key cover both.
var mihomoXHTTPKeys = map[string]string{
	"noGRPCHeader": "no-grpc-header", "xPaddingBytes": "x-padding-bytes", "xPaddingObfsMode": "x-padding-obfs-mode",
	"xPaddingKey": "x-padding-key", "xPaddingHeader": "x-padding-header", "xPaddingPlacement": "x-padding-placement",
	"xPaddingMethod": "x-padding-method", "uplinkHTTPMethod": "uplink-http-method", "sessionPlacement": "session-placement",
	"sessionKey": "session-key", "seqPlacement": "seq-placement", "seqKey": "seq-key",
	"uplinkDataPlacement": "uplink-data-placement", "uplinkDataKey": "uplink-data-key", "uplinkChunkSize": "uplink-chunk-size",
	"scMaxEachPostBytes": "sc-max-each-post-bytes", "scMinPostsIntervalMs": "sc-min-posts-interval-ms",
	"headers": "headers",
}

var mihomoXmuxKeys = map[string]string{
	"maxConcurrency": "max-concurrency", "maxConnections": "max-connections", "cMaxReuseTimes": "c-max-reuse-times",
	"hMaxRequestTimes": "h-max-request-times", "hMaxReusableSecs": "h-max-reusable-secs", "hKeepAlivePeriod": "h-keep-alive-period",
}

// mihomoXHTTP converts the client xhttp settings into Mihomo xhttp-opts. Mihomo wants range
// fields as strings and h-keep-alive-period as a number; the mode must be explicit (the guide's
// warning: "mode" inside extra does not survive conversion on its own).
func mihomoXHTTP(h service.Host) map[string]any {
	// Xray clients add the trailing slash the server expects ("/sync" is served as "/sync/");
	// Mihomo sends the path verbatim and gets "failed to validate path".
	path := h.Path
	if !strings.HasSuffix(path, "/") && !strings.Contains(path, "?") {
		path += "/"
	}
	o := map[string]any{"path": path}
	if h.HostHeader != "" {
		o["host"] = h.HostHeader
	}
	mode := h.Mode
	if m, ok := h.Extra["mode"].(string); ok && m != "" {
		mode = m
	}
	if mode != "" {
		o["mode"] = mode
	}
	for k, v := range h.Extra {
		if mk, ok := mihomoXHTTPKeys[k]; ok {
			o[mk] = mihomoValue(v, mk != "x-padding-obfs-mode" && mk != "no-grpc-header" && mk != "headers")
		}
	}
	if xm, ok := h.Extra["xmux"].(map[string]any); ok {
		if rs := mihomoXmux(xm); len(rs) > 0 {
			o["reuse-settings"] = rs
		}
	}
	if ds, ok := h.Extra["downloadSettings"].(map[string]any); ok {
		if mds := mihomoDownloadSettings(ds, h.MLKEM); len(mds) > 0 {
			o["download-settings"] = mds
		}
	}
	return o
}

// mihomoDownloadSettings translates Xray's streamSettings-shaped downloadSettings into Mihomo's
// flat XHTTPDownloadSettings (MetaCubeX/mihomo adapter/outbound/vless.go).
func mihomoDownloadSettings(ds map[string]any, mlkem bool) map[string]any {
	out := map[string]any{}
	if v, ok := ds["address"].(string); ok && v != "" {
		out["server"] = v
	}
	if v, ok := ds["port"]; ok {
		out["port"] = v
	}
	sec, _ := ds["security"].(string)
	switch sec {
	case "tls":
		out["tls"] = true
		if ts, ok := ds["tlsSettings"].(map[string]any); ok {
			if sni, ok := ts["serverName"].(string); ok && sni != "" {
				out["servername"] = sni
			}
			if fp, ok := ts["fingerprint"].(string); ok && fp != "" {
				out["client-fingerprint"] = mihomoFingerprint(fp)
			}
			if alpn, ok := ts["alpn"]; ok {
				out["alpn"] = alpn
			}
		}
	case "reality":
		out["tls"] = true
		if rs, ok := ds["realitySettings"].(map[string]any); ok {
			if sni, ok := rs["serverName"].(string); ok && sni != "" {
				out["servername"] = sni
			}
			if fp, ok := rs["fingerprint"].(string); ok && fp != "" {
				out["client-fingerprint"] = mihomoFingerprint(fp)
			}
			ro := map[string]any{}
			if pbk, ok := rs["publicKey"].(string); ok && pbk != "" {
				ro["public-key"] = pbk
			}
			if sid, ok := rs["shortId"].(string); ok {
				ro["short-id"] = sid
			}
			if mlkem {
				ro["support-x25519mlkem768"] = true
			}
			if len(ro) > 0 {
				out["reality-opts"] = ro
			}
		}
	}
	if xs, ok := ds["xhttpSettings"].(map[string]any); ok {
		if path, ok := xs["path"].(string); ok && path != "" {
			if !strings.HasSuffix(path, "/") && !strings.Contains(path, "?") {
				path += "/"
			}
			out["path"] = path
		}
		if host, ok := xs["host"].(string); ok && host != "" {
			out["host"] = host
		}
		if extra, ok := xs["extra"].(map[string]any); ok {
			for k, v := range extra {
				if mk, ok := mihomoXHTTPKeys[k]; ok {
					out[mk] = mihomoValue(v, mk != "x-padding-obfs-mode" && mk != "no-grpc-header" && mk != "headers")
				}
			}
			if xm, ok := extra["xmux"].(map[string]any); ok {
				if rs := mihomoXmux(xm); len(rs) > 0 {
					out["reuse-settings"] = rs
				}
			}
		}
	}
	return out
}

func mihomoXmux(xm map[string]any) map[string]any {
	rs := map[string]any{}
	for k, v := range xm {
		if mk, ok := mihomoXmuxKeys[k]; ok {
			rs[mk] = mihomoValue(v, mk != "h-keep-alive-period")
		}
	}
	normalizeXmuxConflict(rs, "max-concurrency", "max-connections")
	return rs
}

// mihomoValue renders numbers as strings for Mihomo's string range fields without scientific notation.
func mihomoValue(v any, asString bool) any {
	if !asString {
		return v
	}
	if s, ok := formatXHTTPNum(v); ok {
		return s
	}
	return v
}

// singBoxFingerprint normalizes Xray uTLS fingerprint names for sing-box / Karing.
func singBoxFingerprint(fp string) string {
	switch fp {
	case "":
		return "chrome"
	case "randomized", "randomizednoalpn":
		return "random"
	}
	return fp
}

// SingBox renders a sing-box (1.12+) profile with a TUN inbound.
func SingBox(hosts []service.Host, uuid string, r service.ClientRouting) ([]byte, error) {
	servers, balancers, topTags := buildSingBoxEntries(hosts, uuid, "proxy", "direct", "dns-direct", "dns-proxy")
	outbounds := []map[string]any{{"type": "selector", "tag": "proxy", "outbounds": topTags}}
	outbounds = append(outbounds, balancers...)
	outbounds = append(outbounds, servers...)
	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})
	route, dns := singBoxRouting(r)
	doc := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"inbounds":  []map[string]any{{"type": "tun", "tag": "tun-in", "address": []string{"172.19.0.1/30"}, "auto_route": true, "strict_route": true}},
		"outbounds": outbounds,
		"route":     route,
	}
	if dns != nil {
		doc["dns"] = dns
	}
	return json.MarshalIndent(doc, "", "  ")
}

// singBoxOutbounds renders the hosts as sing-box outbounds, with their (unique) tags.
func singBoxOutbounds(hosts []service.Host, uuid string) ([]map[string]any, []string) {
	names := uniqueNames(hosts)
	var outbounds []map[string]any
	for i, h := range hosts {
		uuid := cred(h, uuid)
		if h.Protocol == "hysteria" {
			tls := map[string]any{"enabled": true, "server_name": h.SNI}
			if len(h.ALPN) > 0 {
				tls["alpn"] = h.ALPN
			}
			outbounds = append(outbounds, map[string]any{"type": "hysteria2", "tag": names[i], "server": h.Address,
				"server_port": h.Port, "password": uuid, "tls": tls})
			continue
		}
		o := map[string]any{"type": "vless", "tag": names[i], "server": h.Address, "server_port": h.Port, "uuid": uuid}
		switch h.Protocol {
		case "vmess":
			o["type"], o["security"], o["alter_id"] = "vmess", "auto", 0
		case "trojan":
			o["type"], o["password"] = "trojan", uuid
			delete(o, "uuid")
		}
		if h.Flow != "" {
			o["flow"] = h.Flow
		}
		switch h.Security {
		case "reality":
			o["tls"] = map[string]any{
				"enabled": true, "server_name": h.SNI,
				"utls":    map[string]any{"enabled": true, "fingerprint": singBoxFingerprint(h.Fingerprint)},
				"reality": map[string]any{"enabled": true, "public_key": h.PublicKey, "short_id": h.ShortID},
			}
		case "tls":
			tls := map[string]any{"enabled": true, "server_name": h.SNI}
			if h.Fingerprint != "" {
				tls["utls"] = map[string]any{"enabled": true, "fingerprint": singBoxFingerprint(h.Fingerprint)}
			}
			if len(h.ALPN) > 0 {
				tls["alpn"] = h.ALPN
			}
			o["tls"] = tls
		}
		outbounds = append(outbounds, o)
	}
	return outbounds, names
}

// XrayOutbound renders the proxy outbound of a host, with its finalmask (the ClientHello
// fragment) when it has one.
func XrayOutbound(h service.Host, uuid string) map[string]any {
	out := service.HostOutbound(h, cred(h, uuid), "proxy")
	if len(h.FinalMask) > 0 {
		if ss, ok := out["streamSettings"].(map[string]any); ok {
			ss["finalmask"] = h.FinalMask
		}
	}
	return out
}

// cred is the secret a host takes: its own (a cascade, another subscription) or the user's.
func cred(h service.Host, uuid string) string {
	if h.UUID != "" && uuid != StubUUID {
		return h.UUID
	}
	return uuid
}

// XrayJSON renders one full Xray client config per host (KeqDroid, Happ, v2RayTun, v2rayN
// "JSON" subscriptions), with DNS and routing: a profile's own client config wins over r.
func XrayJSON(hosts []service.Host, uuid string, r service.ClientRouting) ([]byte, error) {
	configs := make([]map[string]any, 0, len(hosts))
	for _, h := range hosts {
		configs = append(configs, xrayClient(h, uuid, r))
	}
	return json.MarshalIndent(configs, "", "  ")
}

func hasRawHosts(hosts []service.Host) bool {
	for _, h := range hosts {
		if !h.Hidden && h.Raw != "" {
			return true
		}
	}
	return false
}

// KeqMixed preserves full client configs alongside external links KeqDroid can parse itself.
// Each JSON config occupies one line, as required by its mixed subscription parser.
func KeqMixed(hosts []service.Host, uuid string, r service.ClientRouting, template string) ([]byte, error) {
	var base map[string]any
	if template != "" {
		var err error
		base, err = service.ParseClientConfig(template)
		if err != nil {
			return nil, err
		}
		delete(base, "remnawave")
	}
	var lines []string
	for _, h := range hosts {
		if h.Raw != "" {
			lines = append(lines, Link(h, uuid))
			continue
		}
		var cfg map[string]any
		if base != nil {
			var c map[string]any
			raw, _ := json.Marshal(base)
			_ = json.Unmarshal(raw, &c)
			if h.Balancer != nil {
				cfg = withBalancer(c, h, uuid)
			} else {
				cfg = withProxy(c, XrayOutbound(h, uuid), h.Remark)
			}
		} else {
			cfg = xrayClient(h, uuid, r)
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		lines = append(lines, string(b))
	}
	return []byte(strings.Join(lines, "\n")), nil
}
