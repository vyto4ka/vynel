// Package sysctl applies the kernel tuning every node gets (docs/PROFILES.md §6) and reports
// what it could not fix as warnings for the panel.
package sysctl

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BootGrace suppresses the NTP warning right after a server boots while systemd-timesyncd or
// chronyd finishes its first network exchange; agent.factsTick re-checks once the grace elapses.
const BootGrace = 90 * time.Second

// Settings is the tuning applied on nodes.
var Settings = []struct{ Key, Value string }{
	{"net.core.default_qdisc", "fq"},
	{"net.ipv4.tcp_congestion_control", "bbr"},
	{"net.ipv4.tcp_fastopen", "3"},
}

// Harden are network safety settings: SYN cookies, loose RPF (safe for multi-IP/WARP), no
// ICMP redirects or source routing, TIME-WAIT assassination guard, tighter SYN-ACK/FIN and
// conntrack cleanup timeouts (leaving established VPN connections untouched). Applied with the
// tuning but never reported as warnings: some containers do not allow them, and nothing breaks
// without them.
var Harden = []struct{ Key, Value string }{
	{"net.ipv4.tcp_syncookies", "1"},
	{"net.ipv4.tcp_rfc1337", "1"},
	{"net.ipv4.tcp_synack_retries", "2"},
	{"net.ipv4.tcp_fin_timeout", "15"},
	// Loose reverse-path filtering (RFC 3704): drops unroutable spoofed packets without breaking
	// multi-IP nodes, policy routing or WARP/WireGuard interfaces.
	{"net.ipv4.conf.all.rp_filter", "2"},
	{"net.ipv4.conf.default.rp_filter", "2"},
	{"net.ipv4.conf.all.accept_redirects", "0"},
	{"net.ipv4.conf.default.accept_redirects", "0"},
	{"net.ipv4.conf.all.secure_redirects", "0"},
	{"net.ipv4.conf.default.secure_redirects", "0"},
	{"net.ipv6.conf.all.accept_redirects", "0"},
	{"net.ipv6.conf.default.accept_redirects", "0"},
	{"net.ipv4.conf.all.send_redirects", "0"},
	{"net.ipv4.conf.default.send_redirects", "0"},
	{"net.ipv4.conf.all.accept_source_route", "0"},
	{"net.ipv6.conf.all.accept_source_route", "0"},
	{"net.ipv4.icmp_echo_ignore_broadcasts", "1"},
	{"net.ipv4.icmp_ignore_bogus_error_responses", "1"},
	// Conntrack garbage-collection timeouts (applied only when nf_conntrack is loaded).
	// Established TCP and UDP stream timeouts stay at kernel defaults so idle VPN tunnels survive.
	{"net.netfilter.nf_conntrack_tcp_timeout_syn_recv", "20"},
	{"net.netfilter.nf_conntrack_tcp_timeout_syn_sent", "30"},
	{"net.netfilter.nf_conntrack_tcp_timeout_fin_wait", "30"},
	{"net.netfilter.nf_conntrack_tcp_timeout_time_wait", "30"},
	{"net.netfilter.nf_conntrack_tcp_timeout_close_wait", "20"},
	{"net.netfilter.nf_conntrack_tcp_timeout_unacknowledged", "60"},
	{"net.netfilter.nf_conntrack_icmp_timeout", "10"},
	// TCP latency and throughput tuning: avoid cwnd collapse after idle, enable RFC 4821 MTU
	// probing on blackholes, and cap unsent socket buffer bytes to prevent bufferbloat.
	{"net.ipv4.tcp_slow_start_after_idle", "0"},
	{"net.ipv4.tcp_mtu_probing", "1"},
	{"net.ipv4.tcp_notsent_lowat", "131072"},
}

// HardenMin are minimum queue and table sizes raised to absorb SYN/packet bursts without
// downgrading a host the admin already tuned higher.
var HardenMin = []struct {
	Key string
	Min int
}{
	{"net.ipv4.tcp_max_syn_backlog", 8192},
	{"net.core.somaxconn", 8192},
	{"net.core.netdev_max_backlog", 16384},
}

// ConfPath persists the settings across reboots.
const ConfPath = "/etc/sysctl.d/90-vynel.conf"

func procPath(key string) string {
	return filepath.Join("/proc/sys", strings.ReplaceAll(key, ".", "/"))
}

// Read returns the current value of a sysctl.
func Read(key string) string {
	b, err := os.ReadFile(procPath(key))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// conntrackTarget picks a RAM-safe nf_conntrack_max floor (~300 B kernel slab per entry).
func conntrackTarget(memBytes uint64) int {
	const gib = 1 << 30
	switch {
	case memBytes >= 4*gib:
		return 524288
	case memBytes >= 2*gib:
		return 262144
	case memBytes >= gib:
		return 131072
	default:
		return 65536
	}
}

// tcpBufferTarget picks a RAM-safe socket buffer ceiling (bytes). Hosts with >= 1 GB RAM
// (MemTotal >= 900 MiB after kernel/BIOS reservation) get 32 MiB to saturate high-BDP links;
// smaller VPSes stay at 8 MiB.
func tcpBufferTarget(memBytes uint64) int {
	const oneGBFloor = 900 << 20
	if memBytes >= oneGBFloor {
		return 33554432 // 32 MiB
	}
	return 8388608 // 8 MiB
}

func parseMemTotalBytes(meminfo []byte) uint64 {
	for _, line := range strings.Split(string(meminfo), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}

func memTotalBytes() uint64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return parseMemTotalBytes(b)
}

// floorAction decides whether a capacity sysctl should be persisted and/or raised.
// Existing values strictly above min are left untouched so custom host tuning is preserved.
func floorAction(curRaw string, minVal int) (writeProc, writeConf bool, val string) {
	if curRaw == "" || minVal <= 0 {
		return false, false, ""
	}
	cur, err := strconv.Atoi(strings.TrimSpace(curRaw))
	if err != nil {
		return false, false, ""
	}
	if cur > minVal {
		return false, false, ""
	}
	val = strconv.Itoa(minVal)
	return cur < minVal, true, val
}

// tcpMemFloorAction applies a per-field floor to a 3-number sysctl ("min default max") such as
// net.ipv4.tcp_rmem or net.ipv4.tcp_wmem without lowering values an admin already raised.
func tcpMemFloorAction(curRaw string, wantMin, wantDef, wantMax int) (writeProc, writeConf bool, val string) {
	fields := strings.Fields(curRaw)
	if len(fields) != 3 || wantMin <= 0 || wantDef <= 0 || wantMax <= 0 {
		return false, false, ""
	}
	want := [3]int{wantMin, wantDef, wantMax}
	var cur [3]int
	raised := false
	above := false
	for i := range 3 {
		v, err := strconv.Atoi(fields[i])
		if err != nil {
			return false, false, ""
		}
		cur[i] = v
		if v < want[i] {
			cur[i] = want[i]
			raised = true
		} else if v > want[i] {
			above = true
		}
	}
	if !raised && above {
		return false, false, ""
	}
	val = strconv.Itoa(cur[0]) + " " + strconv.Itoa(cur[1]) + " " + strconv.Itoa(cur[2])
	return raised, true, val
}

// Tune applies the settings (needs root) and returns warnings for anything not in place.
func Tune(apply bool) []string {
	if apply {
		if !strings.Contains(Read("net.ipv4.tcp_available_congestion_control"), "bbr") {
			_ = exec.Command("modprobe", "tcp_bbr").Run()
		}
		var conf strings.Builder
		conf.WriteString("# managed by vynel\n")
		for _, s := range append(Settings[:len(Settings):len(Settings)], Harden...) {
			if Read(s.Key) == "" {
				continue // not in this kernel or container
			}
			conf.WriteString(s.Key + " = " + s.Value + "\n")
			_ = os.WriteFile(procPath(s.Key), []byte(s.Value), 0o644)
		}
		mem := memTotalBytes()
		bufMax := tcpBufferTarget(mem)
		floors := append([]struct {
			Key string
			Min int
		}(nil), HardenMin...)
		floors = append(floors,
			struct {
				Key string
				Min int
			}{"net.core.rmem_max", bufMax},
			struct {
				Key string
				Min int
			}{"net.core.wmem_max", bufMax},
			struct {
				Key string
				Min int
			}{"net.netfilter.nf_conntrack_max", conntrackTarget(mem)},
		)
		for _, f := range floors {
			writeProc, writeConf, val := floorAction(Read(f.Key), f.Min)
			if writeConf {
				conf.WriteString(f.Key + " = " + val + "\n")
			}
			if writeProc {
				_ = os.WriteFile(procPath(f.Key), []byte(val), 0o644)
			}
		}
		for _, key := range []string{"net.ipv4.tcp_rmem", "net.ipv4.tcp_wmem"} {
			writeProc, writeConf, val := tcpMemFloorAction(Read(key), 4096, 131072, bufMax)
			if writeConf {
				conf.WriteString(key + " = " + val + "\n")
			}
			if writeProc {
				_ = os.WriteFile(procPath(key), []byte(val), 0o644)
			}
		}
		_ = os.WriteFile(ConfPath, []byte(conf.String()), 0o644)
	}
	return Check()
}

// Check reports deviations without changing anything.
func Check() []string {
	var warnings []string
	for _, s := range Settings {
		if v := Read(s.Key); v != s.Value {
			warnings = append(warnings, s.Key+"="+orUnknown(v)+" (want "+s.Value+")")
		}
	}
	if w := checkClock(
		func() ([]byte, error) {
			return exec.Command("timedatectl", "show", "-p", "NTPSynchronized", "--value").Output()
		},
		systemUptime,
	); w != "" {
		warnings = append(warnings, w)
	}
	return warnings
}

func checkClock(ntpOut func() ([]byte, error), uptime func() (time.Duration, bool)) string {
	out, err := ntpOut()
	if err != nil || strings.TrimSpace(string(out)) != "no" {
		return ""
	}
	if up, ok := uptime(); ok && up < BootGrace {
		return ""
	}
	return "clock is not NTP-synchronized (Reality rejects clients when clocks drift)"
}

func systemUptime() (time.Duration, bool) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0, false
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || secs < 0 {
		return 0, false
	}
	return time.Duration(secs * float64(time.Second)), true
}

func orUnknown(v string) string {
	if v == "" {
		return "?"
	}
	return v
}
