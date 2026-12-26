package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

// HappRouting is a subscription-bound Happ profile, not an Xray routing section.
// Keep its name stable: Happ updates profiles by name. Process rules and BitTorrent
// have no documented equivalent in this format.
func HappRouting(r service.ClientRouting) string {
	return buildHappRouting("happ", "Vynel", r, nil, nil)
}

var knownDoHBootstrap = map[string]string{
	"cloudflare-dns.com":        "1.1.1.1",
	"dns.google":                "8.8.8.8",
	"dns.quad9.net":             "9.9.9.9",
	"dns.adguard-dns.com":       "94.140.14.14",
	"common.dot.dns.yandex.net": "77.88.8.8",
	"freedns.controld.com":      "76.76.2.0",
}

func buildHappRouting(scheme, name string, r service.ClientRouting, extraSites, extraIPs []string) string {
	direct, directIP := split(r.Direct)
	proxy, proxyIP := split(r.Proxy)
	block, blockIP := split(r.Block)
	directIP = append([]string{"geoip:private"}, directIP...)
	if r.RUDirect {
		direct = append(append([]string{}, ruDomains...), direct...)
		directIP = append(directIP, "geoip:ru")
	}
	if r.BlockAds {
		block = append([]string{"geosite:category-ads-all"}, block...)
	}
	// Happ slices geosite.dat/geoip.dat using the Routing profile tags even in JSON mode
	// (useChunkFiles on iOS). Keep any extra geo tags referenced by JSON rules present in ProxySites/ProxyIp
	// unless already listed in direct/proxy/block, so trimmed geo databases never miss a required tag.
	hasTag := func(tag string, lists ...[]string) bool {
		for _, l := range lists {
			for _, v := range l {
				if strings.EqualFold(v, tag) {
					return true
				}
			}
		}
		return false
	}
	for _, s := range extraSites {
		if !hasTag(s, direct, proxy, block) {
			proxy = append(proxy, s)
		}
	}
	for _, ip := range extraIPs {
		if !hasTag(ip, directIP, proxyIP, blockIP) {
			proxyIP = append(proxyIP, ip)
		}
	}
	// Happ's lists must be arrays, including empty ones.
	list := func(v []string) []string {
		if v == nil {
			return []string{}
		}
		return v
	}
	p := map[string]any{
		"Name": name, "GlobalProxy": "true", "DomainStrategy": "IPIfNonMatch", "FakeDNS": "false",
		"RouteOrder":  "block-proxy-direct",
		"Geoipurl":    "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat",
		"Geositeurl":  "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat",
		"DirectSites": list(direct), "DirectIp": list(directIP),
		"ProxySites": list(proxy), "ProxyIp": list(proxyIP),
		"BlockSites": list(block), "BlockIp": list(blockIP),
	}
	dnsHosts := map[string]string{}
	happDNS(p, dnsHosts, "Domestic", r.DNSDirect)
	happDNS(p, dnsHosts, "Remote", r.DNSProxy)
	if len(dnsHosts) > 0 {
		p["DnsHosts"] = dnsHosts
	}
	b, _ := json.Marshal(p) // only strings, string slices and maps
	return scheme + "://routing/onadd/" + base64.StdEncoding.EncodeToString(b)
}

// Happ has one resolver per direction. Prefer the first representable resolver with a known
// bootstrap IP, falling back to any valid https:// DoH resolver if none has a bootstrap IP.
func happDNS(p map[string]any, dnsHosts map[string]string, prefix string, servers []string) {
	var fallbackDoH string
	for _, server := range servers {
		if net.ParseIP(server) != nil {
			p[prefix+"DNSType"], p[prefix+"DNSIP"] = "DoU", server
			p[prefix+"DNSDomain"] = ""
			return
		}
		u, err := url.Parse(server)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || (u.Port() != "" && u.Port() != "443") {
			continue
		}
		host := u.Hostname()
		if net.ParseIP(host) != nil {
			p[prefix+"DNSType"], p[prefix+"DNSIP"], p[prefix+"DNSDomain"] = "DoH", host, server
			return
		}
		if ip := knownDoHBootstrap[strings.ToLower(host)]; ip != "" {
			p[prefix+"DNSType"], p[prefix+"DNSIP"], p[prefix+"DNSDomain"] = "DoH", ip, server
			dnsHosts[host] = ip
			return
		}
		if fallbackDoH == "" {
			fallbackDoH = server
		}
	}
	if fallbackDoH != "" {
		p[prefix+"DNSType"], p[prefix+"DNSDomain"] = "DoH", fallbackDoH
	}
}

// RenderClientHeaders is shared by the response and the draft preview. The generated
// Happ profile is opt-in through {happ_routing}; manual headers remain authoritative.
func RenderClientHeaders(hs []service.SubHeader, vars Vars, userAgent string, format Format, r service.ClientRouting) []HeaderValue {
	copyVars := make(Vars, len(vars)+1)
	for k, v := range vars {
		copyVars[k] = v
	}
	copyVars["happ_routing"] = ""
	if (format == FormatBase64 || format == FormatXray || format == FormatHapp) && (format == FormatHapp || clientRe(`(?i)\bhapp\b`).MatchString(userAgent)) {
		copyVars["happ_routing"] = HappRouting(r)
	}
	return RenderHeaders(hs, copyVars, userAgent)
}

func happDefaultInbounds() []any {
	return []any{
		map[string]any{"tag": "socks", "listen": "127.0.0.1", "port": 10808, "protocol": "socks",
			"settings": map[string]any{"udp": true, "auth": "noauth"},
			"sniffing": map[string]any{"enabled": true, "routeOnly": true, "destOverride": []string{"http", "tls", "quic"}}},
		map[string]any{"tag": "http", "listen": "127.0.0.1", "port": 10809, "protocol": "http",
			"sniffing": map[string]any{"enabled": true, "routeOnly": true, "destOverride": []string{"http", "tls"}}},
	}
}

func happOutboundWithTag(h service.Host, uuid, tag string) map[string]any {
	if h.Raw != "" {
		if ob, _, ok := xrayRawOutbound(h.Raw, tag); ok {
			if len(h.FinalMask) > 0 {
				if ss, ok := ob["streamSettings"].(map[string]any); ok {
					ss["finalmask"] = h.FinalMask
				}
			}
			return ob
		}
	}
	return XrayOutboundWithTag(h, uuid, tag)
}

// HappJSON renders one full Happ JSON config per server or client-side balancer, carrying
// the subscription's DNS and routing (including RU direct, ad blocking, torrents and FinalMask).
func HappJSON(hosts []service.Host, uuid string, r service.ClientRouting) ([]byte, error) {
	configs := make([]map[string]any, 0, len(hosts))
	for _, h := range hosts {
		configs = append(configs, happClient(h, uuid, r))
	}
	return json.MarshalIndent(configs, "", "  ")
}

func happClient(h service.Host, uuid string, r service.ClientRouting) map[string]any {
	if h.Balancer != nil {
		return happBalancerClient(h, uuid, r)
	}
	remark := h.Remark
	if h.Raw != "" {
		if _, parsedRemark, ok := xrayRawOutbound(h.Raw, "proxy"); ok && (remark == "" || remark == h.Raw) {
			remark = parsedRemark
		}
	}
	if c := h.Client; c != nil {
		if c.Mode == "json" {
			if cfg, err := service.ParseHappClientConfig(c.Config); err == nil {
				hCopy := h
				hCopy.Remark = remark
				return applyHappTemplate(cfg, hCopy, uuid, r)
			}
		} else if c.Routing != nil {
			r = *c.Routing
		}
	}
	proxy := happOutboundWithTag(h, uuid, "proxy")
	cfg := map[string]any{
		"remarks":   remark,
		"log":       map[string]any{"loglevel": "warning"},
		"inbounds":  happDefaultInbounds(),
		"outbounds": []any{proxy, directOutbound(), blockOutbound(), dnsOutbound()},
		"routing":   map[string]any{"domainStrategy": "IPIfNonMatch", "rules": xrayRules(r)},
	}
	if dns := xrayDNS(r); dns != nil {
		cfg["dns"] = dns
	}
	return cfg
}

func directOutbound() map[string]any {
	return map[string]any{"tag": "direct", "protocol": "freedom"}
}

func blockOutbound() map[string]any {
	return map[string]any{"tag": "block", "protocol": "blackhole", "settings": map[string]any{"response": map[string]any{"type": "http"}}}
}

func dnsOutbound() map[string]any {
	return map[string]any{"tag": "dns-out", "protocol": "dns"}
}

func happBalancerClient(h service.Host, uuid string, r service.ClientRouting) map[string]any {
	proxies, bal, obs := buildXrayBalancerPartsFor(FormatHapp, h, uuid)
	if len(proxies) == 0 {
		return happClient(Stub(h.Remark), StubUUID, r)
	}
	if bal == nil {
		single := compatibleMembers(FormatHapp, h.Balancer)[0].Host
		single.Remark = h.Remark
		return happClient(single, uuid, r)
	}
	outbounds := make([]any, 0, len(proxies)+3)
	outbounds = append(outbounds, proxies...)
	outbounds = append(outbounds, directOutbound(), blockOutbound(), dnsOutbound())
	cfg := map[string]any{
		"remarks":   h.Remark,
		"log":       map[string]any{"loglevel": "warning"},
		"inbounds":  happDefaultInbounds(),
		"outbounds": outbounds,
		"routing": map[string]any{
			"domainStrategy": "IPIfNonMatch",
			"balancers":      []any{bal},
			"rules":          xrayRulesTarget(r, "", balancerTag),
		},
		"burstObservatory": obs,
		"stats":            map[string]any{},
	}
	if dns := xrayDNS(r); dns != nil {
		cfg["dns"] = dns
	}
	return cfg
}

// HappJSONFromTemplate builds one Happ JSON config per server or balancer from a custom Happ JSON
// template. Preserves Happ metadata ("meta": {"serverDescription": ...}), custom log/inbounds/mux,
// and automatically fills in the panel's routes (including RU direct) and split DNS whenever the
// template does not define its own routing.rules.
func HappJSONFromTemplate(hosts []service.Host, uuid, tpl string, r service.ClientRouting) ([]byte, error) {
	cfg, err := service.ParseHappClientConfig(tpl)
	if err != nil {
		return nil, err
	}
	includeRouting := false
	if rw, ok := cfg["remnawave"].(map[string]any); ok {
		includeRouting, _ = rw["includeRouting"].(bool)
	}
	delete(cfg, "remnawave")
	configs := make([]map[string]any, 0, len(hosts))
	for _, h := range hosts {
		var c map[string]any
		raw, _ := json.Marshal(cfg)
		_ = json.Unmarshal(raw, &c)
		if includeRouting {
			c["__include_panel_routing"] = true
		}
		configs = append(configs, applyHappTemplate(c, h, uuid, r))
	}
	return json.MarshalIndent(configs, "", "  ")
}

func applyHappTemplate(cfg map[string]any, h service.Host, uuid string, r service.ClientRouting) map[string]any {
	forcePanelRouting, _ := cfg["__include_panel_routing"].(bool)
	delete(cfg, "__include_panel_routing")

	effRouting := r
	if h.Balancer == nil && h.Client != nil && h.Client.Mode == "routing" && h.Client.Routing != nil {
		effRouting = *h.Client.Routing
	}

	remark := h.Remark
	if h.Raw != "" {
		if _, parsedRemark, ok := xrayRawOutbound(h.Raw, "proxy"); ok && (remark == "" || remark == h.Raw) {
			remark = parsedRemark
		}
	}

	// Extract any template-level mux/sendThrough from the placeholder "proxy" outbound before replacement.
	var tplMux, tplSendThrough any
	if obs, ok := cfg["outbounds"].([]any); ok {
		for _, item := range obs {
			if m, ok := item.(map[string]any); ok && m["tag"] == "proxy" {
				tplMux = m["mux"]
				tplSendThrough = m["sendThrough"]
				break
			}
		}
	}
	decorateProxy := func(ob map[string]any) map[string]any {
		if tplMux != nil && ob["mux"] == nil {
			ob["mux"] = tplMux
		}
		if tplSendThrough != nil && ob["sendThrough"] == nil {
			ob["sendThrough"] = tplSendThrough
		}
		return ob
	}

	// Determine whether the template supplies its own non-empty routing.rules.
	rtMap, _ := cfg["routing"].(map[string]any)
	tplRules, _ := rtMap["rules"].([]any)
	usePanelRouting := forcePanelRouting || len(tplRules) == 0

	var out map[string]any
	isBalancer := false
	if h.Balancer != nil {
		proxies, bal, obs := buildXrayBalancerPartsFor(FormatHapp, h, uuid)
		for i := range proxies {
			if pm, ok := proxies[i].(map[string]any); ok {
				proxies[i] = decorateProxy(pm)
			}
		}
		if len(proxies) == 0 {
			out = withProxy(cfg, decorateProxy(happOutboundWithTag(Stub(remark), StubUUID, "proxy")), remark)
		} else if bal == nil {
			out = withProxy(cfg, proxies[0].(map[string]any), remark)
		} else {
			isBalancer = true
			out = withBalancerParts(cfg, remark, proxies, bal, obs)
		}
	} else {
		out = withProxy(cfg, decorateProxy(happOutboundWithTag(h, uuid, "proxy")), remark)
	}

	if out["log"] == nil {
		out["log"] = map[string]any{"loglevel": "warning"}
	}
	if inbs, _ := out["inbounds"].([]any); len(inbs) == 0 {
		out["inbounds"] = happDefaultInbounds()
	}

	// Ensure direct / block / dns-out outbounds exist so panel or template rules never dangle.
	ensurehappAuxOutbounds(out, usePanelRouting)

	routingSection, _ := out["routing"].(map[string]any)
	if routingSection == nil {
		routingSection = map[string]any{}
	}
	if ds, _ := routingSection["domainStrategy"].(string); ds == "" {
		routingSection["domainStrategy"] = "IPIfNonMatch"
	}
	if usePanelRouting {
		var panelRules []any
		if isBalancer {
			panelRules = xrayRulesTarget(effRouting, "", balancerTag)
		} else {
			panelRules = xrayRules(effRouting)
		}
		if forcePanelRouting && len(tplRules) > 0 {
			// Place custom template rules before panel rules (so custom rules take priority while keeping RU direct & catch-all).
			merged := make([]any, 0, len(tplRules)+len(panelRules))
			for _, tr := range tplRules {
				if isBalancer {
					if m, ok := tr.(map[string]any); ok && m["outboundTag"] == "proxy" {
						mc := make(map[string]any, len(m))
						for k, v := range m {
							mc[k] = v
						}
						delete(mc, "outboundTag")
						mc["balancerTag"] = balancerTag
						tr = mc
					}
				}
				merged = append(merged, tr)
			}
			merged = append(merged, panelRules...)
			routingSection["rules"] = merged
		} else {
			routingSection["rules"] = panelRules
		}
	}
	out["routing"] = routingSection

	if out["dns"] == nil && usePanelRouting {
		if dns := xrayDNS(effRouting); dns != nil {
			out["dns"] = dns
		}
	}
	if (out["burstObservatory"] != nil || out["observatory"] != nil) && out["stats"] == nil {
		out["stats"] = map[string]any{}
	}
	return out
}

func ensurehappAuxOutbounds(cfg map[string]any, needDNSOut bool) {
	obs, _ := cfg["outbounds"].([]any)
	have := map[string]bool{}
	for _, item := range obs {
		if m, ok := item.(map[string]any); ok {
			if tag, _ := m["tag"].(string); tag != "" {
				have[tag] = true
			}
		}
	}
	if !have["direct"] {
		obs = append(obs, directOutbound())
	}
	if !have["block"] {
		obs = append(obs, blockOutbound())
	}
	if needDNSOut && !have["dns-out"] {
		obs = append(obs, dnsOutbound())
	}
	cfg["outbounds"] = obs
}

// collectHappGeoTags scans rendered Xray/Happ JSON configs (or a raw JSON template) for
// geosite: and geoip: tags so Happ's Routing header keeps them when useChunkFiles trims geo data.
func collectHappGeoTags(rawJSON []byte) (sites, ips []string) {
	var v any
	if len(rawJSON) == 0 || json.Unmarshal(rawJSON, &v) != nil {
		return nil, nil
	}
	seenS, seenI := map[string]bool{}, map[string]bool{}
	var walk func(x any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for _, val := range t {
				walk(val)
			}
		case []any:
			for _, val := range t {
				walk(val)
			}
		case string:
			low := strings.ToLower(strings.TrimSpace(t))
			switch {
			case strings.HasPrefix(low, "geosite:") && len(low) > len("geosite:"):
				if !seenS[low] {
					seenS[low] = true
					sites = append(sites, low)
				}
			case strings.HasPrefix(low, "geoip:") && len(low) > len("geoip:"):
				if !seenI[low] {
					seenI[low] = true
					ips = append(ips, low)
				}
			}
		}
	}
	walk(v)
	return sites, ips
}

// xrayRawOutbound translates an external share link (vless:// with ws/grpc/httpupgrade/xhttp/tcp,
// vmess://, trojan://, hysteria2:// / hy2://, ss://, socks://) into an Xray outbound for Happ JSON.
func xrayRawOutbound(raw, tag string) (map[string]any, string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "vmess://") {
		return xrayVMessOutbound(strings.TrimPrefix(raw, "vmess://"), tag)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "ss" && u.User == nil {
		encoded, _, _ := strings.Cut(strings.TrimPrefix(raw, "ss://"), "#")
		if b, ok := decodeLinkBase64(encoded); ok {
			if decoded, err := url.Parse("ss://" + string(b)); err == nil {
				decoded.Fragment = u.Fragment
				u = decoded
			}
		}
	}
	noAuth := scheme == "socks" || scheme == "socks5" || scheme == "socks5h"
	if (u.User == nil && !noAuth) || u.Hostname() == "" {
		return nil, "", false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || q.Get("pinSHA256") != "" || q.Get("ech") != "" || q.Get("serverName") != "" ||
		!xrayVerifiedTLS(q.Get("allowInsecure"), q.Get("insecure")) {
		return nil, "", false
	}
	if hasUnsupportedTLSAlias(q) || q.Get("allow_insecure") != "" {
		return nil, "", false
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, "", false
		}
	}
	port, err := strconv.Atoi(u.Port())
	if u.Port() == "" && (scheme == "hy2" || scheme == "hysteria2" || scheme == "trojan") {
		port, err = 443, nil
	}
	if err != nil || port < 1 || port > 65535 {
		return nil, "", false
	}
	remark, _ := url.PathUnescape(u.Fragment)
	if idx := strings.Index(remark, "?serverDescription="); idx >= 0 {
		remark = remark[:idx]
	}
	if remark == "" {
		remark = u.Hostname()
	}
	userStr := ""
	if u.User != nil {
		userStr = u.User.Username()
	}
	switch scheme {
	case "hy2", "hysteria2":
		if _, hasPass := u.User.Password(); hasPass || q.Get("fm") != "" || q.Get("ports") != "" || q.Get("mport") != "" || q.Get("peer") != "" {
			return nil, "", false
		}
		if obfs := q.Get("obfs"); obfs != "" && (obfs != "salamander" || q.Get("obfs-password") == "") {
			return nil, "", false
		}
		sni := q.Get("sni")
		if sni == "" && net.ParseIP(u.Hostname()) == nil {
			sni = u.Hostname()
		}
		tls := map[string]any{"serverName": sni}
		if pcs := q.Get("pcs"); pcs != "" {
			tls["pinnedPeerCertSha256"] = pcs
		} else if pin := q.Get("pinSHA256"); pin != "" {
			tls["pinnedPeerCertSha256"] = pin
		}
		if vcn := q.Get("vcn"); vcn != "" {
			tls["verifyPeerCertByName"] = vcn
		}
		if a := q.Get("alpn"); a != "" {
			tls["alpn"] = strings.Split(a, ",")
		}
		ss := map[string]any{
			"network":          "hysteria",
			"security":         "tls",
			"tlsSettings":      tls,
			"hysteriaSettings": map[string]any{"version": 2, "auth": userStr},
		}
		if q.Get("obfs") == "salamander" {
			ss["finalmask"] = map[string]any{"udp": []any{map[string]any{"type": "salamander", "settings": map[string]any{"password": q.Get("obfs-password")}}}}
		}
		return map[string]any{
			"tag":            tag,
			"protocol":       "hysteria",
			"settings":       map[string]any{"version": 2, "address": u.Hostname(), "port": port},
			"streamSettings": ss,
		}, remark, true

	case "vless", "trojan":
		if _, hasPass := u.User.Password(); hasPass {
			return nil, "", false
		}
		if scheme == "vless" {
			if enc := q.Get("encryption"); enc != "" && enc != "none" {
				return nil, "", false
			}
		}
		netType := strings.ToLower(q.Get("type"))
		switch netType {
		case "", "tcp", "raw":
			if ht := q.Get("headerType"); ht != "" && ht != "none" {
				return nil, "", false
			}
			netType = "tcp"
		case "ws", "httpupgrade", "grpc", "xhttp":
		default:
			return nil, "", false
		}
		sec := strings.ToLower(q.Get("security"))
		if sec == "" {
			if scheme == "trojan" {
				sec = "tls"
			} else {
				sec = "none"
			}
		}
		if sec != "none" && sec != "tls" && sec != "reality" {
			return nil, "", false
		}
		if sec != "tls" && (q.Get("pcs") != "" || q.Get("vcn") != "") {
			return nil, "", false
		}
		sni := q.Get("sni")
		if sni == "" {
			sni = q.Get("peer")
		}
		if sni == "" && sec == "tls" && net.ParseIP(u.Hostname()) == nil {
			sni = u.Hostname()
		}
		h := service.Host{
			Remark: remark, Protocol: scheme, Network: netType, Security: sec,
			Address: u.Hostname(), Port: port, SNI: sni, Fingerprint: q.Get("fp"),
			HostHeader: q.Get("host"), Path: q.Get("path"), Mode: q.Get("mode"),
			Flow: q.Get("flow"), PublicKey: q.Get("pbk"), ShortID: q.Get("sid"),
			PQV: q.Get("pqv"), SpiderX: q.Get("spx"),
		}
		if netType == "grpc" && h.Path == "" {
			h.Path = q.Get("serviceName")
		}
		if a := q.Get("alpn"); a != "" {
			h.ALPN = strings.Split(a, ",")
		}
		if sec == "reality" && h.PublicKey == "" {
			return nil, "", false
		}
		if netType == "xhttp" && q.Get("extra") != "" {
			if json.Unmarshal([]byte(q.Get("extra")), &h.Extra) != nil {
				return nil, "", false
			}
		}
		if fm := q.Get("fm"); fm != "" {
			if json.Unmarshal([]byte(fm), &h.FinalMask) != nil || service.CheckFinalMask(h.FinalMask) != nil {
				return nil, "", false
			}
		}
		ob := service.HostOutbound(h, userStr, tag)
		if sec == "tls" && (q.Get("pcs") != "" || q.Get("pinSHA256") != "" || q.Get("vcn") != "") {
			if ss, ok := ob["streamSettings"].(map[string]any); ok {
				if ts, ok := ss["tlsSettings"].(map[string]any); ok {
					if pcs := q.Get("pcs"); pcs != "" {
						ts["pinnedPeerCertSha256"] = pcs
					} else if pin := q.Get("pinSHA256"); pin != "" {
						ts["pinnedPeerCertSha256"] = pin
					}
					if vcn := q.Get("vcn"); vcn != "" {
						ts["verifyPeerCertByName"] = vcn
					}
				}
			}
		}
		return ob, remark, true

	case "ss":
		if q.Get("plugin") != "" || q.Get("fm") != "" || q.Get("pcs") != "" || q.Get("vcn") != "" {
			return nil, "", false
		}
		method, secret := userStr, ""
		if p, ok := u.User.Password(); ok {
			secret = p
		} else if b, ok := decodeLinkBase64(userStr); ok {
			var hasColon bool
			method, secret, hasColon = strings.Cut(string(b), ":")
			if !hasColon {
				return nil, "", false
			}
		} else {
			return nil, "", false
		}
		return map[string]any{
			"tag":      tag,
			"protocol": "shadowsocks",
			"settings": map[string]any{
				"address":  u.Hostname(),
				"port":     port,
				"method":   method,
				"password": secret,
			},
		}, remark, true

	case "socks", "socks5", "socks5h":
		if q.Get("fm") != "" || q.Get("pcs") != "" || q.Get("vcn") != "" {
			return nil, "", false
		}
		settings := map[string]any{"address": u.Hostname(), "port": port}
		if u.User != nil && (userStr != "" || func() bool { _, ok := u.User.Password(); return ok }()) {
			pass, hasPass := u.User.Password()
			if !hasPass {
				if b, ok := decodeLinkBase64(userStr); ok {
					if usr, pw, has := strings.Cut(string(b), ":"); has {
						userStr, pass = usr, pw
					}
				}
			}
			settings["user"] = userStr
			settings["pass"] = pass
		}
		return map[string]any{
			"tag":      tag,
			"protocol": "socks",
			"settings": settings,
		}, remark, true
	}
	return nil, "", false
}

func xrayVMessOutbound(encoded, tag string) (map[string]any, string, bool) {
	b, ok := decodeLinkBase64(strings.TrimSpace(encoded))
	if !ok {
		return nil, "", false
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil, "", false
	}
	str := func(k string) string {
		switch v := m[k].(type) {
		case string:
			return strings.TrimSpace(v)
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			return strconv.FormatBool(v)
		case nil:
			return ""
		default:
			return fmt.Sprint(v)
		}
	}
	addr, id := str("add"), str("id")
	port, err := strconv.Atoi(str("port"))
	if addr == "" || id == "" || err != nil || port < 1 || port > 65535 {
		return nil, "", false
	}
	netType := strings.ToLower(str("net"))
	switch netType {
	case "", "tcp":
		if t := str("type"); t != "" && t != "none" {
			return nil, "", false
		}
		netType = "tcp"
	case "ws", "httpupgrade", "grpc":
	default:
		return nil, "", false
	}
	if !xrayVerifiedTLS(str("allowInsecure"), str("insecure")) {
		return nil, "", false
	}
	for _, key := range []string{"pcs", "pinSHA256", "vcn", "ech", "fm"} {
		if str(key) != "" {
			return nil, "", false
		}
	}
	sec := strings.ToLower(str("tls"))
	switch sec {
	case "":
		sec = "none"
	case "none", "tls":
	default:
		return nil, "", false
	}
	remark := str("ps")
	if remark == "" {
		remark = addr
	}
	sni := str("sni")
	if sni == "" && sec == "tls" {
		sni = str("host")
		if sni == "" && net.ParseIP(addr) == nil {
			sni = addr
		}
	}
	scy := str("scy")
	if scy == "" {
		scy = "auto"
	}
	h := service.Host{
		Remark: remark, Protocol: "vmess", Network: netType, Security: sec,
		Address: addr, Port: port, SNI: sni, Fingerprint: str("fp"),
		HostHeader: str("host"), Path: str("path"),
	}
	if a := str("alpn"); a != "" {
		h.ALPN = strings.Split(a, ",")
	}
	ob := service.HostOutbound(h, id, tag)
	if settings, ok := ob["settings"].(map[string]any); ok {
		settings["security"] = scy
	}
	return ob, remark, true
}

func xrayVerifiedTLS(values ...string) bool {
	for _, v := range values {
		switch v {
		case "", "0", "false":
		default:
			return false
		}
	}
	return true
}
