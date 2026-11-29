import { PortRule } from './api'

export const DEFAULT_STARTER_JSON = `{
  "inbounds": [
    {
      "tag": "vless-reality",
      "listen": "0.0.0.0",
      "port": 443,
      "protocol": "vless",
      "settings": {
        "clients": [],
        "decryption": "none"
      },
      "streamSettings": {
        "network": "xhttp",
        "security": "reality",
        "realitySettings": {
          "target": "127.0.0.1:8443",
          "serverNames": ["$NODE_DOMAIN"],
          "privateKey": "$REALITY_PRIVATE_KEY",
          "shortIds": ["$REALITY_SHORT_ID"]
        },
        "xhttpSettings": {
          "path": "/xhttp",
          "mode": "auto"
        }
      },
      "sniffing": {
        "enabled": true,
        "destOverride": ["http", "tls", "quic"],
        "routeOnly": true
      }
    }
  ]
}`

export const DEFAULT_STARTER_PORTS: PortRule[] = [
  { kind: 'direct', inboundTag: 'vless-reality' },
  { kind: 'reality_fallback', inboundTag: 'vless-reality', domain: '$NODE_DOMAIN' },
]
