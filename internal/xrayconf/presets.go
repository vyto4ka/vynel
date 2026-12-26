package xrayconf

// XrayPreset is a built-in ready-to-use Xray template consisting of a plain Xray config.json
// and a separate sidecar list of PortRule items.
type XrayPreset struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Summary    string     `json:"summary"`
	ConfigJSON string     `json:"configJson"`
	Ports      []PortRule `json:"ports"`
}

const defaultRoutingTail = `,
  "outbounds": [
    {
      "tag": "DIRECT",
      "protocol": "freedom",
      "settings": { "domainStrategy": "UseIPv4" }
    },
    {
      "tag": "BLOCK",
      "protocol": "blackhole"
    }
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

var builtinPresets = []XrayPreset{
	{
		ID:      "vless-reality-selfsteal",
		Title:   "VLESS TCP + Reality (self-steal)",
		Summary: "Основной профиль. Нода маскируется под собственный сайт на своём домене.",
		ConfigJSON: `{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "vless-reality",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {
        "clients": [],
        "decryption": "none"
      },
      "sniffing": {
        "enabled": true,
        "routeOnly": true,
        "destOverride": ["http", "tls", "quic"]
      },
      "streamSettings": {
        "network": "raw",
        "sockopt": {
          "tcpFastOpen": true,
          "tcpcongestion": "bbr",
          "tcpKeepAliveIdle": 45,
          "tcpKeepAliveInterval": 45
        },
        "security": "reality",
        "realitySettings": {
          "xver": 0,
          "target": "127.0.0.1:8443",
          "shortIds": ["$REALITY_SHORT_ID"],
          "privateKey": "$REALITY_PRIVATE_KEY",
          "serverNames": ["$NODE_DOMAIN"],
          "minClientVer": "1.0.0"
        }
      }
    }
  ]` + defaultRoutingTail,
		Ports: []PortRule{
			{Kind: RuleDirect, InboundTag: "vless-reality"},
			{Kind: RuleRealityFallback, InboundTag: "vless-reality"},
		},
	},
	{
		ID:      "vless-xhttp-reality-std",
		Title:   "VLESS XHTTP + Reality (self-steal)",
		Summary: "XHTTP поверх REALITY на 443, маскировка под собственный сайт. Простой и совместимый. Без Vision.",
		ConfigJSON: `{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "vless-xhttp-reality",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {
        "clients": [],
        "decryption": "none"
      },
      "sniffing": {
        "enabled": true,
        "routeOnly": true,
        "destOverride": ["http", "tls", "quic"]
      },
      "streamSettings": {
        "network": "xhttp",
        "security": "reality",
        "sockopt": {
          "tcpFastOpen": true,
          "tcpcongestion": "bbr"
        },
        "realitySettings": {
          "xver": 0,
          "target": "127.0.0.1:8443",
          "serverNames": ["$NODE_DOMAIN"],
          "privateKey": "$REALITY_PRIVATE_KEY",
          "shortIds": ["$REALITY_SHORT_ID"],
          "minClientVer": "1.0.0"
        },
        "xhttpSettings": {
          "path": "/",
          "mode": "auto",
          "extra": {
            "mode": "auto",
            "xPaddingBytes": "150-1040",
            "noGRPCHeader": true
          }
        }
      }
    }
  ]` + defaultRoutingTail,
		Ports: []PortRule{
			{Kind: RuleDirect, InboundTag: "vless-xhttp-reality"},
			{Kind: RuleRealityFallback, InboundTag: "vless-xhttp-reality"},
		},
	},
	{
		ID:      "hysteria2",
		Title:   "Hysteria2 (сертификат ноды)",
		Summary: "QUIC на UDP 443 рядом с Reality, на том же домене и сертификате. Быстро на плохих каналах.",
		ConfigJSON: `{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "hysteria2",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "hysteria",
      "settings": {
        "version": 2,
        "clients": []
      },
      "sniffing": {
        "enabled": true,
        "routeOnly": true,
        "destOverride": ["http", "tls", "quic"]
      },
      "streamSettings": {
        "network": "hysteria",
        "security": "tls",
        "tlsSettings": {
          "alpn": ["h3"],
          "certificates": [
            {
              "certificateFile": "vynel:cert:$NODE_DOMAIN",
              "keyFile": "vynel:key:$NODE_DOMAIN"
            }
          ]
        },
        "hysteriaSettings": {
          "version": 2,
          "udpIdleTimeout": 60,
          "masquerade": {
            "type": "file",
            "dir": "vynel:decoy:cloud"
          }
        }
      }
    }
  ]` + defaultRoutingTail,
		Ports: []PortRule{
			{Kind: RuleDirect, InboundTag: "hysteria2"},
			{Kind: RuleCert, Domain: "$NODE_DOMAIN"},
		},
	},
	{
		ID:      "vless-xhttp-tls",
		Title:   "VLESS XHTTP Legacy (TLS, сертификат ноды)",
		Summary: "XHTTP поверх обычного TLS на сертификате ноды для совместимости со старыми клиентами, Karing 1.2.26+ и Mihomo 1.19+.",
		ConfigJSON: `{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "vless-xhttp-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {
        "clients": [],
        "decryption": "none"
      },
      "sniffing": {
        "enabled": true,
        "routeOnly": true,
        "destOverride": ["http", "tls", "quic"]
      },
      "streamSettings": {
        "network": "xhttp",
        "security": "tls",
        "sockopt": {
          "tcpFastOpen": true,
          "tcpcongestion": "bbr"
        },
        "tlsSettings": {
          "alpn": ["h2", "http/1.1"],
          "certificates": [
            {
              "certificateFile": "vynel:cert:$NODE_DOMAIN",
              "keyFile": "vynel:key:$NODE_DOMAIN"
            }
          ]
        },
        "xhttpSettings": {
          "path": "/api/stream",
          "mode": "stream-up",
          "extra": {
            "mode": "stream-up",
            "xPaddingBytes": "150-1040",
            "noGRPCHeader": true
          }
        }
      }
    }
  ]` + defaultRoutingTail,
		Ports: []PortRule{
			{Kind: RuleDirect, InboundTag: "vless-xhttp-tls"},
			{Kind: RuleCert, Domain: "$NODE_DOMAIN"},
		},
	},
}

// BuiltinPresets returns copies of all built-in Xray template presets.
func BuiltinPresets() []XrayPreset {
	out := make([]XrayPreset, len(builtinPresets))
	for i, p := range builtinPresets {
		cp := p
		cp.Ports = append([]PortRule(nil), p.Ports...)
		out[i] = cp
	}
	return out
}

// GetBuiltinPreset looks up a built-in preset by ID.
func GetBuiltinPreset(id string) (XrayPreset, bool) {
	for _, p := range builtinPresets {
		if p.ID == id {
			cp := p
			cp.Ports = append([]PortRule(nil), p.Ports...)
			return cp, true
		}
	}
	return XrayPreset{}, false
}

// IsBuiltinPreset reports whether id matches a built-in Xray template preset.
func IsBuiltinPreset(id string) bool {
	_, ok := GetBuiltinPreset(id)
	return ok
}
