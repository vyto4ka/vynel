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
	if h.Protocol == "hysteria" {
		tls := map[string]any{"serverName": h.SNI}
		if len(h.ALPN) > 0 {
			tls["alpn"] = h.ALPN
		}
		return map[string]any{
			"tag": tag, "protocol": "hysteria",
			"settings": map[string]any{"version": 2, "address": h.Address, "port": h.Port},
			"streamSettings": map[string]any{"network": "hysteria", "security": "tls", "tlsSettings": tls,
				"hysteriaSettings": map[string]any{"version": 2, "auth": uuid}},
		}
	}
	user := map[string]any{"id": uuid, "encryption": "none"}
	if h.Flow != "" {
		user["flow"] = h.Flow
	}
	ss := map[string]any{"network": h.Network, "security": h.Security}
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
		xs := map[string]any{"path": h.Path, "mode": h.Mode}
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
	server := map[string]any{"address": h.Address, "port": h.Port}
	settings := map[string]any{"vnext": []any{server}}
	switch protocol {
	case "vmess":
		server["users"] = []any{map[string]any{"id": uuid, "security": "auto"}}
	case "trojan":
		server["password"] = uuid
		settings = map[string]any{"servers": []any{server}}
	default:
		server["users"] = []any{user}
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
		return fmt.Sprintf("hysteria2://%s@%s/?%s#%s", uuid, net.JoinHostPort(h.Address, strconv.Itoa(h.Port)), encodeQuery(q), url.PathEscape(h.Remark))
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
		if h.Mode != "" {
			q.Set("mode", h.Mode)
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
