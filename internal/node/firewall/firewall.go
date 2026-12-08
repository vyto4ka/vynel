// Package firewall keeps an nftables table that lets in only what this server really serves:
// SSH, the Xray inbounds, the nginx sites and the node gateway. Everything else is dropped
// silently, malformed stealth-scan packets are dropped before conntrack, open ports have soft
// per-IP flood limits (no IP bans, sized for VLESS+Vision, Hysteria2 and carrier NAT), and an
// address that knocks on many closed ports is taken for a scanner and dropped for 30 minutes
// (docs/INSTALL_GUIDE.md §10).
//
// Addresses that proved they are ours are never banned and skip every rate limit: a successful
// SSH login, an open web panel session, a connected VPN user, known node/panel peers, and any
// address or CIDR in Conf.Trusted. A browser retrying a port that has just moved or a client
// pinging every server of a subscription must not lock the admin or VPN users out.
//
// The table is built from the configs the node already runs, so a new inbound on another port
// opens that port by itself. It is switched on and off with `vynel firewall on|off`; the state
// lives in a small file shared by the panel and the node on the same server.
package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyto4ka/vynel/internal/nginxconf"
)

// Table is the nftables table vynel owns; nothing else is touched.
const Table = "vynel"

// DefaultConfPath is the on/off switch and the extra ports.
const DefaultConfPath = "/etc/vynel/firewall.json"

// ConfPath can be moved for tests (VYNEL_FIREWALL_CONF).
func ConfPath() string {
	if p := os.Getenv("VYNEL_FIREWALL_CONF"); p != "" {
		return p
	}
	return DefaultConfPath
}

// Port is something to let in.
type Port struct {
	Port  int    `json:"port"`
	Proto string `json:"proto"` // tcp | udp
	Why   string `json:"why,omitempty"`
	// From limits the port to these source addresses (the node gateway: only the nodes). Empty
	// = everyone. Conf.GatewayOpen opens such ports to everyone again.
	From []string `json:"from,omitempty"`
	// Restricted marks a port meant for From only: with From empty it is closed entirely.
	Restricted bool `json:"restricted,omitempty"`
}

func (p Port) String() string { return strconv.Itoa(p.Port) + "/" + p.Proto }

// Conf is what the admin decides (firewall.json).
type Conf struct {
	Enabled bool     `json:"enabled"`
	Allow   []string `json:"allow,omitempty"`   // extra ports: "8080", "5000/udp"
	Trusted []string `json:"trusted,omitempty"` // permanent whitelist: IP or CIDR, never banned or rate-limited
	NoTrap  bool     `json:"noTrap,omitempty"`  // do not ban port scanners
	NoPing  bool     `json:"noPing,omitempty"`  // do not answer ping
	NoDDoS  bool     `json:"noDdos,omitempty"`  // do not rate-limit open TCP/UDP ports
	SSHRate int      `json:"sshRate,omitempty"` // new SSH connections per minute per address, 0 = 10
	// GatewayOpen lets everyone reach ports limited to some addresses (the node gateway), e.g.
	// when a node's address changed: `vynel firewall gateway open`.
	GatewayOpen bool `json:"gatewayOpen,omitempty"`
}

// LoadConf reads the switch; a missing file means "off".
func LoadConf() (Conf, error) {
	var c Conf
	b, err := os.ReadFile(ConfPath())
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

// SaveConf writes the switch.
func SaveConf(c Conf) error {
	if err := os.MkdirAll(filepath.Dir(ConfPath()), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(ConfPath(), append(b, '\n'), 0o644)
}

// ParsePort reads "443", "443/udp".
func ParsePort(s string) (Port, error) {
	num, proto, _ := strings.Cut(strings.TrimSpace(s), "/")
	if proto == "" {
		proto = "tcp"
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 || n > 65535 || (proto != "tcp" && proto != "udp") {
		return Port{}, fmt.Errorf("%q: expected PORT or PORT/udp", s)
	}
	return Port{Port: n, Proto: proto, Why: "allowed by hand"}, nil
}

// ParseTrusted validates and normalizes a permanent whitelist entry (IPv4/IPv6 address or CIDR).
// Loopback, unspecified, multicast and /0 catch-all prefixes are rejected.
func ParseTrusted(s string) (string, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return "", fmt.Errorf("%q: expected IP or CIDR", s)
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return "", fmt.Errorf("%q: expected IP or CIDR", s)
		}
		addr := p.Addr()
		bits := p.Bits()
		if addr.Is4In6() {
			if bits < 96 {
				return "", fmt.Errorf("%q: invalid IPv4-mapped prefix", s)
			}
			addr = addr.Unmap()
			bits -= 96
		}
		if bits == 0 || addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() {
			return "", fmt.Errorf("%q: address or prefix cannot be whitelisted", s)
		}
		p = netip.PrefixFrom(addr, bits).Masked()
		if p.IsSingleIP() {
			return p.Addr().String(), nil
		}
		return p.String(), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", fmt.Errorf("%q: expected IP or CIDR", s)
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() {
		return "", fmt.Errorf("%q: address cannot be whitelisted", s)
	}
	return addr.String(), nil
}

// collapsePrefixes normalizes entries into non-overlapping IPv4 and IPv6 lists so nftables
// interval sets never fail with an overlap error.
func collapsePrefixes(entries []string) (v4, v6 []string) {
	var p4, p6 []netip.Prefix
	for _, raw := range entries {
		norm, err := ParseTrusted(raw)
		if err != nil {
			continue
		}
		var p netip.Prefix
		if strings.Contains(norm, "/") {
			p = netip.MustParsePrefix(norm)
		} else {
			a := netip.MustParseAddr(norm)
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Addr().Is4() {
			p4 = append(p4, p)
		} else {
			p6 = append(p6, p)
		}
	}
	collapse := func(ps []netip.Prefix) []string {
		sort.Slice(ps, func(i, j int) bool {
			if ps[i].Bits() != ps[j].Bits() {
				return ps[i].Bits() < ps[j].Bits()
			}
			return ps[i].Addr().Compare(ps[j].Addr()) < 0
		})
		var kept []netip.Prefix
		for _, p := range ps {
			covered := false
			for _, k := range kept {
				if k.Contains(p.Addr()) {
					covered = true
					break
				}
			}
			if !covered {
				kept = append(kept, p)
			}
		}
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].Addr().Compare(kept[j].Addr()) < 0
		})
		out := make([]string, 0, len(kept))
		for _, p := range kept {
			if p.IsSingleIP() {
				out = append(out, p.Addr().String())
			} else {
				out = append(out, p.String())
			}
		}
		return out
	}
	return collapse(p4), collapse(p6)
}

// ---- what the server serves ----

func public(host string) bool {
	if host == "" || host == "0.0.0.0" || host == "::" {
		return true
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

func portOf(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

// XrayPorts lists the public inbounds of an Xray config. Hysteria (QUIC) is UDP, the rest TCP.
func XrayPorts(cfg []byte) []Port {
	var c struct {
		Inbounds []struct {
			Tag            string         `json:"tag"`
			Listen         string         `json:"listen"`
			Port           any            `json:"port"`
			Protocol       string         `json:"protocol"`
			StreamSettings map[string]any `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(cfg, &c) != nil {
		return nil
	}
	var out []Port
	for _, in := range c.Inbounds {
		p := portOf(in.Port)
		if p == 0 || !public(in.Listen) {
			continue
		}
		proto := "tcp"
		if in.Protocol == "hysteria" || in.StreamSettings["network"] == "hysteria" || in.StreamSettings["network"] == "kcp" {
			proto = "udp"
		}
		out = append(out, Port{Port: p, Proto: proto, Why: "Xray " + in.Tag})
	}
	return out
}

// CaddyPorts lists the public listeners of a Caddy JSON config.
func CaddyPorts(cfg []byte) []Port {
	var c struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Listen []string `json:"listen"`
				} `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if json.Unmarshal(cfg, &c) != nil {
		return nil
	}
	var out []Port
	for _, s := range c.Apps.HTTP.Servers {
		for _, l := range s.Listen {
			host, port, err := net.SplitHostPort(l)
			if err != nil || !public(host) {
				continue
			}
			if n, _ := strconv.Atoi(port); n > 0 {
				out = append(out, Port{Port: n, Proto: "tcp", Why: "Caddy"})
			}
		}
	}
	return out
}

// NginxPorts lists the public listeners of an nginx config built by package nginxconf.
func NginxPorts(conf string) []Port {
	var out []Port
	for _, l := range nginxconf.PublicListeners(conf) {
		out = append(out, Port{Port: l.Port, Proto: "tcp", Why: "nginx"})
	}
	return out
}

// ListenPort turns a listen address (":9443", "127.0.0.1:9443") into a public TCP port, if any.
func ListenPort(addr, why string) []Port {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !public(host) {
		return nil
	}
	n, _ := strconv.Atoi(port)
	if n == 0 {
		return nil
	}
	return []Port{{Port: n, Proto: "tcp", Why: why}}
}

var sshdListen = regexp.MustCompile(`:(\d+)\s`)

// SSHPorts finds the ports SSH listens on: the sshd processes, a socket-activated ssh.socket
// and the sshd config. Port 22 when nothing is found — the firewall never locks the admin out.
func SSHPorts(ctx context.Context) []int {
	set := map[int]bool{}
	if out, err := exec.CommandContext(ctx, "ss", "-Hltnp").Output(); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, `"sshd"`) || strings.Contains(l, `"sshd-session"`) {
				for _, m := range sshdListen.FindAllStringSubmatch(l+" ", -1) {
					if n, _ := strconv.Atoi(m[1]); n > 0 {
						set[n] = true
						break
					}
				}
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "show", "ssh.socket", "-p", "Listen", "--value").Output(); err == nil {
		for _, f := range strings.Fields(string(out)) {
			if i := strings.LastIndex(f, ":"); i >= 0 {
				if n, _ := strconv.Atoi(f[i+1:]); n > 0 {
					set[n] = true
				}
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "sshd", "-T").Output(); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "port" {
				if n, _ := strconv.Atoi(f[1]); n > 0 {
					set[n] = true
				}
			}
		}
	}
	if len(set) == 0 {
		set[22] = true
	}
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// ---- the ruleset ----

// Spec is everything Render needs.
type Spec struct {
	SSH         []int
	Ports       []Port
	Conf        Conf
	NoConnLimit bool // fallback when the kernel does not support nft_connlimit (ct count)
}

func dedupe(ps []Port) []Port {
	seen := map[string]Port{}
	for _, p := range ps {
		k := p.String()
		if old, ok := seen[k]; ok {
			// A port open to everyone (allowed by hand, served publicly) wins over a limited one.
			if old.Restricted && !p.Restricted {
				seen[k] = p
			}
			continue
		}
		seen[k] = p
	}
	out := make([]Port, 0, len(seen))
	for _, p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Proto < out[j].Proto
	})
	return out
}

func portSet(ps []Port, proto string, ssh []int) string {
	var ns []string
	for _, p := range ps {
		if p.Proto == proto && !slices.Contains(ssh, p.Port) {
			ns = append(ns, strconv.Itoa(p.Port))
		}
	}
	if len(ns) == 0 {
		return ""
	}
	return "{ " + strings.Join(ns, ", ") + " }"
}

func ints(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return "{ " + strings.Join(s, ", ") + " }"
}

// Render builds the nft script. It replaces the whole table in one transaction, so there is no
// moment without rules, and established connections (SSH sessions and active VPN tunnels) are
// never cut.
func Render(s Spec) string {
	ports := dedupe(s.Ports)
	var open, limited []Port
	for _, p := range ports {
		if (p.Restricted || len(p.From) > 0) && !s.Conf.GatewayOpen {
			limited = append(limited, p)
		} else {
			open = append(open, p)
		}
	}
	openTCP := portSet(open, "tcp", s.SSH)
	openUDP := portSet(open, "udp", nil)
	allow4, allow6 := collapsePrefixes(s.Conf.Trusted)
	rate := s.Conf.SSHRate
	if rate <= 0 {
		rate = 10
	}
	ssh := ints(s.SSH)

	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# managed by vynel: `vynel firewall status`, emergency off: `vynel firewall off`")
	w("table inet %s {}", Table)
	w("delete table inet %s", Table)
	w("table inet %s {", Table)
	w("  set scanners4 { type ipv4_addr; size 65535; flags dynamic,timeout; timeout 30m; }")
	w("  set scanners6 { type ipv6_addr; size 65535; flags dynamic,timeout; timeout 30m; }")
	w("  set trusted4 { type ipv4_addr; flags timeout; timeout 1h; }")
	w("  set trusted6 { type ipv6_addr; flags timeout; timeout 1h; }")
	if len(allow4) > 0 {
		w("  set allow4 { type ipv4_addr; flags interval; elements = { %s }; }", strings.Join(allow4, ", "))
	}
	if len(allow6) > 0 {
		w("  set allow6 { type ipv6_addr; flags interval; elements = { %s }; }", strings.Join(allow6, ", "))
	}
	w("  set ssh_rate4 { type ipv4_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
	w("  set ssh_rate6 { type ipv6_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
	if !s.Conf.NoDDoS && openTCP != "" {
		w("  set syn_rate4 { type ipv4_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
		w("  set syn_rate6 { type ipv6_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
		if !s.NoConnLimit {
			// ct count sets must not declare timeout: conntrack garbage-collects entries at count 0.
			w("  set conn_lim4 { type ipv4_addr; size 65535; flags dynamic; }")
			w("  set conn_lim6 { type ipv6_addr; size 65535; flags dynamic; }")
		}
	}
	if !s.Conf.NoDDoS && openUDP != "" {
		w("  set udp_rate4 { type ipv4_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
		w("  set udp_rate6 { type ipv6_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
	}
	if !s.Conf.NoTrap {
		w("  set trap_rate4 { type ipv4_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
		w("  set trap_rate6 { type ipv6_addr; size 65535; flags dynamic,timeout; timeout 1m; }")
	}

	// Pre-conntrack stateless filter: drops malformed stealth scans (NULL, XMAS, FIN, SYN+FIN,
	// SYN+RST, FIN+RST, URG/PSH without ACK) and bogus tiny MSS before conntrack allocates memory.
	// TFO SYN+DATA sets SYN+PSH without ACK, so the PSH rule explicitly excludes SYN.
	w("  chain prerouting {")
	w("    type filter hook prerouting priority raw - 5; policy accept;")
	w(`    iif "lo" accept`)
	w("    tcp flags & (fin | syn | rst | psh | ack | urg) == 0 drop")
	w("    tcp flags & (fin | syn | rst | psh | ack | urg) == fin | syn | rst | psh | ack | urg drop")
	w("    tcp flags & (fin | psh | urg) == fin | psh | urg drop")
	w("    tcp flags & (fin | syn) == fin | syn drop")
	w("    tcp flags & (syn | rst) == syn | rst drop")
	w("    tcp flags & (fin | rst) == fin | rst drop")
	w("    tcp flags & (fin | ack) == fin drop")
	w("    tcp flags & (urg | ack) == urg drop")
	w("    tcp flags & (syn | psh | ack) == psh drop")
	w("    tcp flags & (syn | ack) == syn tcp option maxseg size 1-535 drop")
	w("  }")

	// Trusted addresses (manual whitelist + SSH/panel/VPN/nodes) skip bans, rate limits and the
	// scanner trap on every port, while still reaching only the ports this server serves.
	w("  chain trusted_in {")
	if !s.Conf.NoPing {
		w("    icmp type echo-request accept")
		w("    icmpv6 type echo-request accept")
	}
	w("    icmp type { destination-unreachable, time-exceeded, parameter-problem } accept")
	w("    icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept")
	w("    ip6 saddr fe80::/10 udp dport 546 accept")
	w("    tcp dport %s accept", ssh)
	w("    jump open_ports")
	w("    drop")
	w("  }")

	w("  chain open_ports {")
	if openTCP != "" {
		w("    tcp dport %s accept", openTCP)
	}
	for _, p := range limited {
		var v4, v6 []string
		for _, a := range p.From {
			if ip := net.ParseIP(a); ip == nil {
				continue
			} else if ip.To4() != nil {
				v4 = append(v4, ip.String())
			} else {
				v6 = append(v6, ip.String())
			}
		}
		if len(v4) > 0 {
			w("    ip saddr { %s } %s dport %d accept", strings.Join(v4, ", "), p.Proto, p.Port)
		}
		if len(v6) > 0 {
			w("    ip6 saddr { %s } %s dport %d accept", strings.Join(v6, ", "), p.Proto, p.Port)
		}
	}
	if openUDP != "" {
		w("    udp dport %s accept", openUDP)
	}
	w("  }")

	w("  chain input {")
	w("    type filter hook input priority filter - 5; policy drop;")
	w(`    iif "lo" accept`)
	w("    ct state established,related accept")
	w("    ct state invalid drop")
	// Reject ACK/Window/Maimon scans and spoofed mid-stream packets before touching services.
	w("    ct state new tcp flags & (fin | syn | rst | ack) != syn drop")
	if len(allow4) > 0 {
		w("    ip saddr @allow4 goto trusted_in")
	}
	if len(allow6) > 0 {
		w("    ip6 saddr @allow6 goto trusted_in")
	}
	w("    ip saddr @trusted4 goto trusted_in")
	w("    ip6 saddr @trusted6 goto trusted_in")
	w("    ip saddr @scanners4 drop")
	w("    ip6 saddr @scanners6 drop")
	// ICMP: what a normal server answers. Ping and error packets are rate-limited; timestamps and
	// the rest are not answered (they fingerprint the host). IPv6 neighbor discovery stays open.
	if !s.Conf.NoPing {
		w("    icmp type echo-request limit rate 5/second burst 10 packets accept")
		w("    icmpv6 type echo-request limit rate 5/second burst 10 packets accept")
	}
	w("    icmp type { destination-unreachable, time-exceeded, parameter-problem } limit rate 50/second burst 100 packets accept")
	w("    icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem } limit rate 50/second burst 100 packets accept")
	w("    icmpv6 type { nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept")
	w("    ip6 saddr fe80::/10 udp dport 546 accept")
	// Drop unsolicited UDP reflection from well-known amplification source ports (< 1024 only,
	// so ephemeral CGNAT client ports 1024-65535 are never affected; replies to our own queries
	// already passed via ct state established).
	w("    udp sport { 17, 19, 53, 111, 123, 137, 161, 389 } ct state new drop")
	// SSH stays open on every port it listens on; new connections are rate-limited per address.
	w("    tcp dport %s ct state new update @ssh_rate4 { ip saddr limit rate over %d/minute burst %d packets } drop", ssh, rate, rate)
	w("    tcp dport %s ct state new update @ssh_rate6 { ip6 saddr limit rate over %d/minute burst %d packets } drop", ssh, rate, rate)
	w("    tcp dport %s accept", ssh)
	// Soft per-IP DDoS guards on open ports: excess new connections are dropped without banning
	// the IP, with headroom for VLESS+Vision multi-connection bursts and shared mobile CGNAT.
	if !s.Conf.NoDDoS && openTCP != "" {
		w("    tcp dport %s ct state new update @syn_rate4 { ip saddr limit rate over 120/second burst 240 packets } drop", openTCP)
		w("    tcp dport %s ct state new update @syn_rate6 { ip6 saddr limit rate over 120/second burst 240 packets } drop", openTCP)
		if !s.NoConnLimit {
			w("    tcp dport %s ct state new add @conn_lim4 { ip saddr ct count over 512 } drop", openTCP)
			w("    tcp dport %s ct state new add @conn_lim6 { ip6 saddr ct count over 512 } drop", openTCP)
		}
	}
	if !s.Conf.NoDDoS && openUDP != "" {
		// Established Hysteria2/QUIC tunnels already passed at ct state established; this caps
		// only bursts of new UDP flows (such as randomized-port UDP floods).
		w("    udp dport %s ct state new update @udp_rate4 { ip saddr limit rate over 30/second burst 60 packets } drop", openUDP)
		w("    udp dport %s ct state new update @udp_rate6 { ip6 saddr limit rate over 30/second burst 60 packets } drop", openUDP)
	}
	w("    jump open_ports")
	// Port scanners: many new TCP connections to closed ports in a minute -> silence for 30m.
	if !s.Conf.NoTrap {
		w("    tcp flags & (syn | ack) == syn update @trap_rate4 { ip saddr limit rate over 20/minute burst 20 packets } add @scanners4 { ip saddr } drop")
		w("    tcp flags & (syn | ack) == syn update @trap_rate6 { ip6 saddr limit rate over 20/minute burst 20 packets } add @scanners6 { ip6 saddr } drop")
	}
	w("  }")
	w("}")
	return b.String()
}

// ---- applying ----

// Runner runs nft; tests replace it.
var Runner = defaultRunner

func defaultRunner(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nft", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return cmd.CombinedOutput()
}

// Remove deletes the table (no-op when there is none).
func Remove(ctx context.Context) error {
	if _, err := Runner(ctx, "", "list", "table", "inet", Table); err != nil {
		return nil
	}
	out, err := Runner(ctx, "", "delete", "table", "inet", Table)
	if err != nil {
		return fmt.Errorf("nft delete table: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Present reports whether the table is loaded.
func Present(ctx context.Context) bool {
	_, err := Runner(ctx, "", "list", "table", "inet", Table)
	return err == nil
}

// AppliedPath keeps the last applied ruleset for `vynel firewall status`.
func AppliedPath() string { return strings.TrimSuffix(ConfPath(), ".json") + ".applied.nft" }

// Manager keeps the table in step with the configs it is given and with firewall.json.
type Manager struct {
	Log *slog.Logger
	// Trusted lists addresses that proved they are ours (web panel sessions, VPN users, node/panel peers);
	// SSH logins are found by the manager itself.
	Trusted func() []string

	mu          sync.Mutex
	applied     string // last script loaded
	broken      string // last error, logged once
	noConnLimit bool   // fallback when kernel lacks nft_connlimit
	sshAt       time.Time
	sshIPs      []string
}

// Sync applies the rules for these ports, or removes the table when the firewall is off. It is
// cheap to call often: nothing runs while the rules and the table are unchanged.
func (m *Manager) Sync(ctx context.Context, ports []Port) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	log := m.Log
	if log == nil {
		log = slog.Default()
	}
	conf, err := LoadConf()
	if err != nil {
		return fmt.Errorf("firewall: %s: %w", ConfPath(), err)
	}
	if !conf.Enabled {
		if m.applied != "" || Present(ctx) {
			if err := Remove(ctx); err != nil {
				return err
			}
			log.Info("firewall off: table removed")
		}
		m.applied = ""
		m.noConnLimit = false
		return nil
	}
	for _, a := range conf.Allow {
		p, err := ParsePort(a)
		if err != nil {
			log.Warn("firewall: bad allow entry", "entry", a, "err", err)
			continue
		}
		ports = append(ports, p)
	}
	sshPorts := SSHPorts(ctx)
	script := Render(Spec{SSH: sshPorts, Ports: ports, Conf: conf, NoConnLimit: m.noConnLimit})
	if script == m.applied && Present(ctx) {
		m.trust(ctx, false)
		return nil
	}
	out, err := Runner(ctx, script, "-f", "-")
	if err != nil && !conf.NoDDoS && !m.noConnLimit {
		fallback := Render(Spec{SSH: sshPorts, Ports: ports, Conf: conf, NoConnLimit: true})
		if out2, err2 := Runner(ctx, fallback, "-f", "-"); err2 == nil {
			log.Warn("firewall: kernel rejected connlimit rule, running without per-IP connection cap", "err", strings.TrimSpace(string(out)))
			m.noConnLimit = true
			script, out, err = fallback, out2, nil
		}
	}
	if err != nil {
		e := fmt.Sprintf("nft: %v: %s", err, bytes.TrimSpace(out))
		if e != m.broken {
			log.Error("firewall rules not applied", "err", e)
			m.broken = e
		}
		return fmt.Errorf("firewall: %s", e)
	}
	m.broken = ""
	m.applied = script
	m.trust(ctx, true)
	_ = os.WriteFile(AppliedPath(), []byte(script), 0o644)
	var open []string
	for _, p := range dedupe(ports) {
		open = append(open, p.String())
	}
	log.Info("firewall rules applied", "ssh", SSHPortsString(script), "open", strings.Join(open, " "))
	return nil
}

var acceptedRe = regexp.MustCompile(`Accepted \S+ for \S+ from (\S+) port`)

// SSHLogins are the addresses that logged in over SSH in the last day (sshd's journal, or
// auth.log on systems without one).
func SSHLogins(ctx context.Context) []string {
	out, err := exec.CommandContext(ctx, "journalctl", "-u", "ssh", "-u", "sshd", "--since", "-24h", "-o", "cat", "--no-pager").Output()
	if err != nil || len(out) == 0 {
		out, _ = os.ReadFile("/var/log/auth.log")
	}
	seen := map[string]bool{}
	var ips []string
	for _, m := range acceptedRe.FindAllStringSubmatch(string(out), -1) {
		if ip := net.ParseIP(m[1]); ip != nil && !seen[ip.String()] {
			seen[ip.String()] = true
			ips = append(ips, ip.String())
		}
	}
	return ips
}

// trust refreshes the trusted sets and lifts bans on those addresses (after the table was
// replaced, and on every tick to keep their hour fresh).
func (m *Manager) trust(ctx context.Context, fresh bool) {
	if time.Since(m.sshAt) > time.Minute || fresh {
		m.sshIPs, m.sshAt = SSHLogins(ctx), time.Now()
	}
	ips := append([]string(nil), m.sshIPs...)
	if m.Trusted != nil {
		ips = append(ips, m.Trusted()...)
	}
	script := TrustScript(ips)
	if script == "" {
		return
	}
	if out, err := Runner(ctx, script, "-f", "-"); err != nil && m.Log != nil {
		m.Log.Warn("firewall: cannot update trusted addresses", "err", err, "out", strings.TrimSpace(string(out)))
	}
}

// TrustScript adds addresses to the trusted sets with a fresh hour and takes them off the ban
// lists. Each element is added, deleted and added again: that works whether it was there or not,
// and resets its timeout.
func TrustScript(ips []string) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, raw := range ips {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil || ip.IsLoopback() || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		fam := "6"
		if ip.To4() != nil {
			fam = "4"
		}
		e := ip.String()
		fmt.Fprintf(&b, "add element inet %s trusted%s { %s }\n", Table, fam, e)
		fmt.Fprintf(&b, "delete element inet %s trusted%s { %s }\n", Table, fam, e)
		fmt.Fprintf(&b, "add element inet %s trusted%s { %s timeout 1h }\n", Table, fam, e)
		fmt.Fprintf(&b, "add element inet %s scanners%s { %s }\n", Table, fam, e)
		fmt.Fprintf(&b, "delete element inet %s scanners%s { %s }\n", Table, fam, e)
	}
	return b.String()
}

// Banned lists the addresses the scanner trap dropped, with what nft says about their expiry.
func Banned(ctx context.Context) []string {
	var out []string
	for _, set := range []string{"scanners4", "scanners6"} {
		raw, err := Runner(ctx, "", "list", "set", "inet", Table, set)
		if err != nil {
			continue
		}
		s := string(raw)
		i := strings.Index(s, "elements = {")
		if i < 0 {
			continue
		}
		body := s[i+len("elements = {"):]
		if j := strings.Index(body, "}"); j >= 0 {
			body = body[:j]
		}
		for _, e := range strings.Split(body, ",") {
			f := strings.Fields(e)
			if len(f) == 0 || net.ParseIP(f[0]) == nil {
				continue
			}
			out = append(out, strings.Join(f, " "))
		}
	}
	return out
}

// Unblock lifts the ban from one address, or from everyone with "all".
func Unblock(ctx context.Context, who string) error {
	if who == "all" {
		for _, set := range []string{"scanners4", "scanners6"} {
			if out, err := Runner(ctx, "", "flush", "set", "inet", Table, set); err != nil {
				return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
			}
		}
		return nil
	}
	ip := net.ParseIP(who)
	if ip == nil {
		return fmt.Errorf("%q is not an IP address", who)
	}
	set := "scanners6"
	if ip.To4() != nil {
		set = "scanners4"
	}
	if out, err := Runner(ctx, "", "delete", "element", "inet", Table, set, "{ "+ip.String()+" }"); err != nil {
		return fmt.Errorf("not banned or no firewall: %s", bytes.TrimSpace(out))
	}
	return nil
}

// SSHPortsString pulls the SSH ports out of a rendered script (for logs and status).
func SSHPortsString(script string) string {
	for _, l := range strings.Split(script, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "tcp dport {") && strings.HasSuffix(l, "} accept") &&
			!strings.Contains(l, "meter") && !strings.Contains(l, "update") && !strings.Contains(l, "add @") {
			return strings.TrimSuffix(strings.TrimPrefix(l, "tcp dport "), " accept")
		}
	}
	return ""
}

// Loop re-syncs every interval: it notices `vynel firewall on|off|allow` and a table flushed by
// someone else. ports is called each time for the current configs.
func (m *Manager) Loop(ctx context.Context, every time.Duration, ports func() []Port) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		_ = m.Sync(ctx, ports())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
