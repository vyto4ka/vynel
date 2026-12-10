package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PortSpec describes one port that a fresh vynel installation needs free.
type PortSpec struct {
	Port     int
	Protocol string // empty means TCP
	Bind     string // "" = all interfaces (0.0.0.0 and [::]), "127.0.0.1" = loopback only
	Role     string // short Russian description shown in pre-flight errors
}

func (s PortSpec) protocol() string {
	if s.Protocol == "" {
		return "tcp"
	}
	return s.Protocol
}

// RequiredPorts returns the default ports reserved by a fresh installation in mode.
// Manual nodes and maintenance modes manage no default listeners here.
func RequiredPorts(mode string) []PortSpec {
	switch mode {
	case "aio":
		return []PortSpec{
			{Port: 80, Role: "HTTP и сертификаты Let's Encrypt"},
			{Port: 443, Role: "VPN и HTTPS"},
			{Port: 8443, Bind: "127.0.0.1", Role: "локальный nginx (self-steal / заглушка)"},
			{Port: 2096, Bind: "127.0.0.1", Role: "сервер подписок"},
			{Port: 2097, Bind: "127.0.0.1", Role: "веб-панель"},
			{Port: 9443, Role: "шлюз подключения нод"},
			{Port: 10085, Bind: "127.0.0.1", Role: "Xray API"},
			{Port: 443, Protocol: "udp", Role: "Hysteria2"},
		}
	case "panel":
		return []PortSpec{
			{Port: 80, Role: "HTTP и сертификаты Let's Encrypt"},
			{Port: 443, Role: "HTTPS панели и подписок"},
			{Port: 2096, Bind: "127.0.0.1", Role: "сервер подписок"},
			{Port: 2097, Bind: "127.0.0.1", Role: "веб-панель"},
			{Port: 9443, Role: "шлюз подключения нод"},
		}
	case "node":
		return []PortSpec{
			{Port: 80, Role: "HTTP и сертификаты Let's Encrypt"},
			{Port: 443, Role: "VPN и HTTPS"},
			{Port: 8443, Bind: "127.0.0.1", Role: "локальный nginx (self-steal / заглушка)"},
			{Port: 10085, Bind: "127.0.0.1", Role: "Xray API"},
			{Port: 443, Protocol: "udp", Role: "Hysteria2"},
		}
	case "restore":
		// Before the backup is unpacked we do not know whether it is aio or panel;
		// the ports common to both are checked upfront, and aio-only ports (8443/10085)
		// are checked once backup.InspectSetup reveals the mode.
		return []PortSpec{
			{Port: 80, Role: "HTTP и сертификаты Let's Encrypt"},
			{Port: 443, Role: "VPN и HTTPS"},
			{Port: 2096, Bind: "127.0.0.1", Role: "сервер подписок"},
			{Port: 2097, Bind: "127.0.0.1", Role: "веб-панель"},
			{Port: 9443, Role: "шлюз подключения нод"},
		}
	default:
		return nil
	}
}

// CheckPreflight verifies host prerequisites (systemd, disk space) and every default port
// required by mode before the installer asks questions or installs packages.
func CheckPreflight(mode string) error {
	sysProblems := checkSystem()
	portErr := CheckPortsForMode(mode)
	if len(sysProblems) == 0 && portErr == nil {
		return nil
	}
	var b strings.Builder
	if len(sysProblems) > 0 {
		b.WriteString("Проблемы окружения:\n")
		for _, p := range sysProblems {
			fmt.Fprintf(&b, "  • %s\n", p)
		}
	}
	if portErr != nil {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(portErr.Error())
	}
	return errors.New(strings.TrimRight(b.String(), "\n"))
}

// CheckPortsFree checks the full all-in-one port set, including UDP 443.
func CheckPortsFree() error {
	return CheckPortsForMode("aio")
}

// CheckPortsForMode makes sure every default port required by mode is free.
func CheckPortsForMode(mode string) error {
	specs := RequiredPorts(mode)
	if len(specs) == 0 {
		return nil
	}
	return checkPortSpecs(specs, listSSOwners)
}

func hasIPv6Loopback() bool {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	l.Close() //nolint:gosec // probe only
	return true
}

func probePort(spec PortSpec, ipv6 bool) bool {
	proto := spec.protocol()
	if spec.Bind == "127.0.0.1" {
		return probeBind(proto+"4", fmt.Sprintf("127.0.0.1:%d", spec.Port))
	}
	if !probeBind(proto+"4", fmt.Sprintf("0.0.0.0:%d", spec.Port)) {
		return false
	}
	return !ipv6 || probeBind(proto+"6", fmt.Sprintf("[::]:%d", spec.Port))
}

func probeBind(network, addr string) bool {
	var socket io.Closer
	var err error
	if strings.HasPrefix(network, "udp") {
		socket, err = net.ListenPacket(network, addr)
	} else {
		socket, err = net.Listen(network, addr)
	}
	if err != nil {
		return false
	}
	socket.Close() // opened only to check it is free
	return true
}

func checkPortSpecs(specs []PortSpec, ownersFn func(string) map[int][]portOwner) error {
	ipv6 := hasIPv6Loopback()
	var busy []PortSpec
	for _, spec := range specs {
		if !probePort(spec, ipv6) {
			busy = append(busy, spec)
		}
	}
	if len(busy) == 0 {
		return nil
	}
	owners := map[string]map[int][]portOwner{}
	if ownersFn != nil {
		for _, spec := range busy {
			proto := spec.protocol()
			if _, ok := owners[proto]; !ok {
				owners[proto] = ownersFn(proto)
			}
		}
	}
	return formatBusyPortsError(busy, owners)
}

type portOwner struct {
	addr string
	host string
	proc string
	pid  int
}

var ssUserRe = regexp.MustCompile(`"([^"]+)",pid=(\d+)`)

func listSSOwners(protocol string) map[int][]portOwner {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ss", ssPortFlag(protocol)).Output()
	if err != nil {
		return nil
	}
	return parseSSOwners(string(out))
}

func ssPortFlag(protocol string) string {
	if protocol == "udp" {
		return "-Hlunp"
	}
	return "-Hltnp"
}

func parseSSOwners(out string) map[int][]portOwner {
	res := map[int][]portOwner{}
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
		host := normalizeSSHost(addr[:sep])
		procField := ""
		if len(fields) >= 6 {
			procField = strings.Join(fields[5:], " ")
		}
		matches := ssUserRe.FindAllStringSubmatch(procField, -1)
		if len(matches) == 0 {
			res[port] = append(res[port], portOwner{addr: addr, host: host})
			continue
		}
		seen := map[string]bool{}
		for _, m := range matches {
			pid, _ := strconv.Atoi(m[2])
			key := m[1] + ":" + m[2]
			if seen[key] {
				continue
			}
			seen[key] = true
			res[port] = append(res[port], portOwner{addr: addr, host: host, proc: m[1], pid: pid})
		}
	}
	return res
}

func normalizeSSHost(raw string) string {
	// Strip interface scope ("127.0.0.53%lo" or "[::1]%lo") and IPv6 brackets.
	if i := strings.IndexByte(raw, '%'); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	return raw
}

func ownerConflicts(bind, host string) bool {
	if bind != "127.0.0.1" {
		return true
	}
	switch host {
	case "127.0.0.1", "0.0.0.0", "*", "::", "::ffff:0.0.0.0", "::ffff:127.0.0.1":
		return true
	default:
		return false
	}
}

var knownWebServers = map[string]string{
	"nginx":   "nginx",
	"apache2": "apache2",
	"httpd":   "apache2",
	"caddy":   "caddy",
	"haproxy": "haproxy",
}

func formatBusyPortsError(busy []PortSpec, owners map[string]map[int][]portOwner) error {
	var b strings.Builder
	b.WriteString("Нужные для установки порты уже заняты:\n")
	var webSvcs []string
	var otherPID int
	for _, spec := range busy {
		label := strconv.Itoa(spec.Port)
		if spec.Bind != "" {
			label = fmt.Sprintf("%s:%d", spec.Bind, spec.Port)
		}
		label += "/" + spec.protocol()
		desc := label
		if spec.Role != "" {
			desc = fmt.Sprintf("%s (%s)", label, spec.Role)
		}
		var matching []portOwner
		for _, o := range owners[spec.protocol()][spec.Port] {
			if ownerConflicts(spec.Bind, o.host) {
				matching = append(matching, o)
			}
		}
		if len(matching) == 0 {
			fmt.Fprintf(&b, "  • %s — занят\n", desc)
			continue
		}
		fmt.Fprintf(&b, "  • %s — %s\n", desc, summarizeOwners(matching))
		for _, o := range matching {
			if svc, ok := knownWebServers[o.proc]; ok {
				if !slices.Contains(webSvcs, svc) {
					webSvcs = append(webSvcs, svc)
				}
			} else if o.pid > 0 && otherPID == 0 {
				otherPID = o.pid
			}
		}
	}
	b.WriteString("\nОсвободите порты и запустите установщик заново:")
	if len(webSvcs) > 0 {
		fmt.Fprintf(&b, "\n  systemctl disable --now %s", strings.Join(webSvcs, " "))
	}
	if otherPID > 0 {
		fmt.Fprintf(&b, "\n  ps -fp %d && systemctl status %d", otherPID, otherPID)
	} else if len(webSvcs) == 0 {
		var flags []string
		for _, spec := range busy {
			flag := ssPortFlag(spec.protocol())
			if !slices.Contains(flags, flag) {
				flags = append(flags, flag)
				fmt.Fprintf(&b, "\n  ss %s   # посмотреть, какой процесс держит порт", flag)
			}
		}
	}
	return errors.New(b.String())
}

func summarizeOwners(owners []portOwner) string {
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
		if o.proc == "" {
			if o.addr != "" && !slices.Contains(bareAddrs, o.addr) {
				bareAddrs = append(bareAddrs, o.addr)
			}
			continue
		}
		g, ok := byProc[o.proc]
		if !ok {
			g = &group{proc: o.proc, pid: o.pid, pids: map[int]bool{}}
			byProc[o.proc] = g
			groups = append(groups, g)
		}
		if o.pid > 0 {
			g.pids[o.pid] = true
		}
		if o.addr != "" && !slices.Contains(g.addrs, o.addr) {
			g.addrs = append(g.addrs, o.addr)
		}
	}
	var parts []string
	for _, g := range groups {
		var s strings.Builder
		s.WriteString(g.proc)
		extra := len(g.pids) - 1
		if g.pid > 0 {
			fmt.Fprintf(&s, " (pid %d", g.pid)
			if extra > 0 {
				fmt.Fprintf(&s, ", +%d", extra)
			}
			if len(g.addrs) > 0 {
				fmt.Fprintf(&s, ", %s", strings.Join(g.addrs, ", "))
			}
			s.WriteByte(')')
		} else if len(g.addrs) > 0 {
			fmt.Fprintf(&s, " (%s)", strings.Join(g.addrs, ", "))
		}
		parts = append(parts, s.String())
	}
	if len(parts) == 0 && len(bareAddrs) > 0 {
		return strings.Join(bareAddrs, ", ")
	}
	return strings.Join(parts, "; ")
}
