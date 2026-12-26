package sysctl

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckClockBootGrace(t *testing.T) {
	unsynced := func() ([]byte, error) { return []byte("no\n"), nil }
	synced := func() ([]byte, error) { return []byte("yes\n"), nil }
	missing := func() ([]byte, error) { return nil, errors.New("no timedatectl") }

	if w := checkClock(unsynced, func() (time.Duration, bool) { return 30 * time.Second, true }); w != "" {
		t.Fatalf("expected boot grace to suppress NTP warning at 30s, got %q", w)
	}
	if w := checkClock(unsynced, func() (time.Duration, bool) { return BootGrace, true }); !strings.Contains(w, "not NTP-synchronized") {
		t.Fatalf("expected NTP warning once boot grace elapsed, got %q", w)
	}
	if w := checkClock(unsynced, func() (time.Duration, bool) { return 0, false }); !strings.Contains(w, "not NTP-synchronized") {
		t.Fatalf("expected NTP warning when uptime is unavailable, got %q", w)
	}
	if w := checkClock(synced, func() (time.Duration, bool) { return 5 * time.Hour, true }); w != "" {
		t.Fatalf("expected no warning when synced, got %q", w)
	}
	if w := checkClock(missing, func() (time.Duration, bool) { return 5 * time.Hour, true }); w != "" {
		t.Fatalf("expected no warning when timedatectl is unavailable, got %q", w)
	}
}

func TestConntrackTargetAndMeminfo(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		mem  uint64
		want int
	}{
		{0, 65536},
		{512 << 20, 65536},
		{gib, 131072},
		{2 * gib, 262144},
		{4 * gib, 524288},
		{16 * gib, 524288},
	}
	for _, tc := range cases {
		if got := conntrackTarget(tc.mem); got != tc.want {
			t.Errorf("conntrackTarget(%d) = %d, want %d", tc.mem, got, tc.want)
		}
	}
	sample := []byte("MemTotal:       2097152 kB\nMemFree:         512000 kB\n")
	if got := parseMemTotalBytes(sample); got != 2*gib {
		t.Fatalf("parseMemTotalBytes = %d, want %d", got, uint64(2*gib))
	}
	if got := parseMemTotalBytes([]byte("NoMemTotalHere\n")); got != 0 {
		t.Fatalf("parseMemTotalBytes missing = %d, want 0", got)
	}
}

func TestFloorAction(t *testing.T) {
	cases := []struct {
		cur                string
		min                int
		wantProc, wantConf bool
		wantVal            string
	}{
		{"", 8192, false, false, ""},
		{"bad", 8192, false, false, ""},
		{"4096", 8192, true, true, "8192"},
		{"8192", 8192, false, true, "8192"},
		{"65536", 8192, false, false, ""},
	}
	for _, tc := range cases {
		wp, wc, val := floorAction(tc.cur, tc.min)
		if wp != tc.wantProc || wc != tc.wantConf || val != tc.wantVal {
			t.Errorf("floorAction(%q, %d) = (%v, %v, %q), want (%v, %v, %q)",
				tc.cur, tc.min, wp, wc, val, tc.wantProc, tc.wantConf, tc.wantVal)
		}
	}
}

func TestHardenKeepsVPNSafeSettings(t *testing.T) {
	vals := map[string]string{}
	for _, h := range Harden {
		vals[h.Key] = h.Value
	}
	// Loose rp_filter avoids breaking multi-IP / WARP / policy-routed VPN nodes.
	if vals["net.ipv4.conf.all.rp_filter"] != "2" || vals["net.ipv4.conf.default.rp_filter"] != "2" {
		t.Fatalf("expected loose rp_filter=2, got all=%q default=%q", vals["net.ipv4.conf.all.rp_filter"], vals["net.ipv4.conf.default.rp_filter"])
	}
	for key, want := range map[string]string{
		"net.ipv4.tcp_slow_start_after_idle": "0",
		"net.ipv4.tcp_mtu_probing":           "1",
		"net.ipv4.tcp_notsent_lowat":         "131072",
	} {
		if vals[key] != want {
			t.Errorf("Harden[%q] = %q, want %q", key, vals[key], want)
		}
	}
	// Never disable tcp_timestamps (needed by SYN cookies/BBR) or shrink established conntrack timeout.
	for _, forbidden := range []string{
		"net.ipv4.tcp_timestamps",
		"net.netfilter.nf_conntrack_tcp_timeout_established",
		"net.netfilter.nf_conntrack_tcp_loose",
		"net.ipv6.conf.all.accept_ra",
	} {
		if _, exists := vals[forbidden]; exists {
			t.Errorf("unsafe sysctl %q must not be in Harden", forbidden)
		}
	}
}

func TestTCPBufferTargetAndFloorAction(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		mem  uint64
		want int
	}{
		{0, 8388608},
		{512 << 20, 8388608},
		{950 << 20, 33554432}, // 1 GB KVM VPS after kernel reservation
		{gib, 33554432},
		{2 * gib, 33554432},
	} {
		if got := tcpBufferTarget(tc.mem); got != tc.want {
			t.Errorf("tcpBufferTarget(%d) = %d, want %d", tc.mem, got, tc.want)
		}
	}

	for _, tc := range []struct {
		cur                string
		wantProc, wantConf bool
		wantVal            string
	}{
		{"", false, false, ""},
		{"4096 131072", false, false, ""},
		{"4096 bad 33554432", false, false, ""},
		{"4096\t16384\t4194304", true, true, "4096 131072 33554432"},
		{"4096\t131072\t33554432", false, true, "4096 131072 33554432"},
		{"4096\t262144\t67108864", false, false, ""},
		{"4096\t262144\t4194304", true, true, "4096 262144 33554432"},
	} {
		wp, wc, val := tcpMemFloorAction(tc.cur, 4096, 131072, 33554432)
		if wp != tc.wantProc || wc != tc.wantConf || val != tc.wantVal {
			t.Errorf("tcpMemFloorAction(%q) = (%v, %v, %q), want (%v, %v, %q)",
				tc.cur, wp, wc, val, tc.wantProc, tc.wantConf, tc.wantVal)
		}
	}
}
