package service

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// HostOutbound is an Xray outbound to a connection point: the client's proxy in subscriptions,
// and the entry node's way to the exit node in a cascade.
func HostOutbound(h Host, uuid, tag string) map[string]any {
	ss := map[string]any{"network": h.Network, "security": h.Security}
	if len(h.FinalMask) > 0 {
		ss["finalmask"] = h.FinalMask
	}
	if h.Protocol == "hysteria" {
		tls := map[string]any{"serverName": h.SNI}
		if len(h.ALPN) > 0 {
			tls["alpn"] = h.ALPN
		}
		ss["network"], ss["security"], ss["tlsSettings"] = "hysteria", "tls", tls
		ss["hysteriaSettings"] = map[string]any{"version": 2, "auth": uuid}
		return map[string]any{
			"tag": tag, "protocol": "hysteria",
			"settings":       map[string]any{"version": 2, "address": h.Address, "port": h.Port},
			"streamSettings": ss,
		}
	}
	if h.Network == "tcp" {
		ss["network"] = "raw"
	}
	switch h.Security {
	case "reality":
		rs := map[string]any{"serverName": h.SNI, "fingerprint": h.Fingerprint, "publicKey": h.PublicKey, "shortId": h.ShortID, "spiderX": h.SpiderX}
		if h.PQV != "" {
			rs["mldsa65Verify"] = h.PQV
		}
		ss["realitySettings"] = rs
	case "tls":
		tls := map[string]any{"serverName": h.SNI, "fingerprint": h.Fingerprint}
		if len(h.ALPN) > 0 {
			tls["alpn"] = h.ALPN
		}
		ss["tlsSettings"] = tls
	}
	switch h.Network {
	case "xhttp":
		xs := map[string]any{"path": h.Path, "mode": h.XHTTPMode()}
		if h.HostHeader != "" {
			xs["host"] = h.HostHeader
		}
		if len(h.Extra) > 0 {
			xs["extra"] = h.Extra
		}
		ss["xhttpSettings"] = xs
	case "ws", "httpupgrade":
		t := map[string]any{"path": h.Path}
		if h.HostHeader != "" {
			t["host"] = h.HostHeader
		}
		ss[h.Network+"Settings"] = t
	case "grpc":
		ss["grpcSettings"] = map[string]any{"serviceName": h.Path}
	}
	protocol := h.Protocol
	if protocol == "" {
		protocol = "vless"
	}
	settings := map[string]any{"address": h.Address, "port": h.Port}
	switch protocol {
	case "vmess":
		settings["id"] = uuid
		settings["security"] = "auto"
	case "trojan":
		settings["password"] = uuid
	default:
		settings["id"] = uuid
		settings["encryption"] = "none"
		if h.Flow != "" {
			settings["flow"] = h.Flow
		}
	}
	return map[string]any{
		"tag": tag, "protocol": protocol,
		"settings":       settings,
		"streamSettings": ss,
	}
}

// HostLink renders the connection point's protocol or passes through an external link.
func HostLink(h Host, uuid string) string {
	if h.Raw != "" {
		return h.Raw
	}
	if h.Protocol == "hysteria" {
		q := url.Values{}
		if h.SNI != "" {
			q.Set("sni", h.SNI)
		}
		if len(h.ALPN) > 0 {
			q.Set("alpn", strings.Join(h.ALPN, ","))
		}
		q.Set("insecure", "0")
		return fmt.Sprintf("hysteria2://%s@%s/?%s#%s", url.User(uuid), net.JoinHostPort(h.Address, strconv.Itoa(h.Port)), encodeQuery(q), url.PathEscape(h.Remark))
	}
	if h.Protocol == "vmess" {
		if !h.SupportsLink() {
			return ""
		}
		tls := ""
		if h.Security == "tls" {
			tls = "tls"
		}
		b, _ := json.Marshal(map[string]string{
			"v": "2", "ps": h.Remark, "add": h.Address, "port": strconv.Itoa(h.Port),
			"id": uuid, "aid": "0", "scy": "auto", "net": h.Network, "type": "none",
			"host": h.HostHeader, "path": h.Path, "tls": tls, "sni": h.SNI,
			"alpn": strings.Join(h.ALPN, ","), "fp": h.Fingerprint,
		})
		return "vmess://" + base64.StdEncoding.EncodeToString(b)
	}
	q := url.Values{}
	scheme := "vless"
	if h.Protocol == "trojan" {
		scheme = "trojan"
	} else {
		q.Set("encryption", "none")
	}
	q.Set("type", h.Network)
	q.Set("security", h.Security)
	if h.SNI != "" {
		q.Set("sni", h.SNI)
	}
	if h.Fingerprint != "" {
		q.Set("fp", h.Fingerprint)
	}
	switch h.Security {
	case "reality":
		q.Set("pbk", h.PublicKey)
		q.Set("sid", h.ShortID)
		if h.PQV != "" {
			q.Set("pqv", h.PQV)
		}
		if h.SpiderX != "" {
			q.Set("spx", h.SpiderX)
		}
	case "tls":
		if len(h.ALPN) > 0 {
			q.Set("alpn", strings.Join(h.ALPN, ","))
		}
	}
	if h.Flow != "" {
		q.Set("flow", h.Flow)
	}
	switch h.Network {
	case "xhttp":
		if h.HostHeader != "" {
			q.Set("host", h.HostHeader)
		}
		q.Set("path", h.Path)
		if mode := h.XHTTPMode(); mode != "" {
			q.Set("mode", mode)
		}
		if len(h.Extra) > 0 {
			b, _ := json.Marshal(h.Extra)
			q.Set("extra", string(b))
		}
	case "ws", "httpupgrade":
		q.Set("path", h.Path)
		if h.HostHeader != "" {
			q.Set("host", h.HostHeader)
		}
	case "grpc":
		q.Set("serviceName", h.Path)
	}
	return fmt.Sprintf("%s://%s@%s?%s#%s", scheme, url.User(uuid), net.JoinHostPort(h.Address, strconv.Itoa(h.Port)), encodeQuery(q), url.PathEscape(h.Remark))
}

// SupportsLink reports whether the endpoint can be shared as a URI.
func (h Host) SupportsLink() bool {
	return h.Raw != "" || h.Protocol != "vmess" ||
		(h.Security != "reality" && (h.Network == "tcp" || h.Network == "ws" || h.Network == "grpc"))
}

func encodeQuery(q url.Values) string {
	return strings.ReplaceAll(q.Encode(), "+", "%20")
}

// WithFirstConfigUsername appends username to the first server's remark so shared or
// re-imported subscriptions identify their owner without adding a non-working stub server.
func WithFirstConfigUsername(hosts []Host, username string) []Host {
	username = strings.TrimSpace(username)
	if len(hosts) == 0 || username == "" {
		return hosts
	}
	out := make([]Host, len(hosts))
	copy(out, hosts)
	h := out[0]

	base := strings.TrimSpace(h.Remark)
	if h.Raw != "" && (base == "" || base == strings.TrimSpace(h.Raw)) {
		if ps, ok := vmessRawRemark(h.Raw); ok {
			base = strings.TrimSpace(ps)
		} else {
			base = ""
		}
	}
	if base == "" {
		base = strings.TrimSpace(h.Tag)
	}
	if base == "" {
		base = strings.TrimSpace(h.Address)
	}

	suffix := " · " + username
	nextRemark := username
	if base != "" {
		if base == username || strings.HasSuffix(base, suffix) {
			nextRemark = base
		} else {
			nextRemark = base + suffix
		}
	}
	h.Remark = nextRemark
	if h.Raw != "" {
		h.Raw = rewriteRawLinkRemark(h.Raw, nextRemark)
	}
	out[0] = h
	return out
}

func vmessRawRemark(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 8 || !strings.EqualFold(trimmed[:8], "vmess://") {
		return "", false
	}
	payload := strings.TrimSpace(trimmed[8:])
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		b, err := enc.DecodeString(payload)
		if err != nil {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(b, &doc) == nil {
			ps, _ := doc["ps"].(string)
			return ps, true
		}
	}
	return "", false
}

func rewriteRawLinkRemark(raw, remark string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (strings.Contains(trimmed, "[Interface]") && strings.Contains(trimmed, "[Peer]")) {
		return raw
	}
	if len(trimmed) >= 8 && strings.EqualFold(trimmed[:8], "vmess://") {
		payload := strings.TrimSpace(trimmed[8:])
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			b, err := enc.DecodeString(payload)
			if err != nil {
				continue
			}
			var doc map[string]any
			if json.Unmarshal(b, &doc) != nil {
				continue
			}
			doc["ps"] = remark
			out, err := json.Marshal(doc)
			if err != nil {
				return raw
			}
			return "vmess://" + base64.StdEncoding.EncodeToString(out)
		}
		return raw
	}
	if strings.Contains(trimmed, "://") {
		base, _, _ := strings.Cut(trimmed, "#")
		return base + "#" + url.PathEscape(remark)
	}
	return raw
}
