package setup

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckPortsFreeFree(t *testing.T) {
	if err := CheckPortsFree(); err != nil {
		t.Skipf("default vynel ports busy on this machine: %v", err)
	}
}

func TestDefaultUDPPorts(t *testing.T) {
	for _, mode := range []string{"aio", "node", "panel", "restore", "node-manual"} {
		var udpPorts []int
		for _, spec := range RequiredPorts(mode) {
			if spec.protocol() == "udp" {
				udpPorts = append(udpPorts, spec.Port)
			}
		}
		var want []int
		if mode == "aio" || mode == "node" {
			want = []int{443}
		}
		if !slices.Equal(udpPorts, want) {
			t.Errorf("%s UDP ports = %v, want %v", mode, udpPorts, want)
		}
	}
}

func TestCheckPortSpecsUDP(t *testing.T) {
	held, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	port := held.LocalAddr().(*net.UDPAddr).Port
	addr := held.LocalAddr().String()
	specs := []PortSpec{{Port: port}, {Port: port, Protocol: "udp"}}

	err = checkPortSpecs(specs, func(proto string) map[int][]portOwner {
		if proto != "udp" {
			t.Errorf("looked up %s owners for a UDP-only conflict", proto)
		}
		return parseSSOwners(fmt.Sprintf(`UNCONN 0 0 %s 0.0.0.0:* users:(("hysteria",pid=4242,fd=7))`, addr))
	})
	want := fmt.Sprintf("%d/udp — hysteria (pid 4242, %s)", port, addr)
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "/tcp") {
		t.Fatalf("want only %q, got %v", want, err)
	}
}

func TestRequiredPorts(t *testing.T) {
	portsOf := func(mode string) []int {
		var out []int
		for _, s := range RequiredPorts(mode) {
			if s.protocol() == "tcp" {
				out = append(out, s.Port)
			}
		}
		return out
	}
	cases := []struct {
		mode string
		want []int
	}{
		{"aio", []int{80, 443, 8443, 2096, 2097, 9443, 10085}},
		{"panel", []int{80, 443, 2096, 2097, 9443}},
		{"node", []int{80, 443, 8443, 10085}},
		{"restore", []int{80, 443, 2096, 2097, 9443}},
		{"node-manual", nil},
		{"update", nil},
		{"harden", nil},
		{"uninstall", nil},
	}
	for _, tc := range cases {
		got := portsOf(tc.mode)
		if !slices.Equal(got, tc.want) {
			t.Errorf("RequiredPorts(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
	// 8443 must be checked as loopback (nginx self-steal target).
	for _, s := range RequiredPorts("aio") {
		if s.Port == 8443 && s.Bind != "127.0.0.1" {
			t.Fatalf("aio port 8443 bind = %q, want 127.0.0.1", s.Bind)
		}
	}
}

func TestCheckPortSpecsBusy(t *testing.T) {
	// A wildcard listener on 0.0.0.0:PORT blocks both a public listener and a loopback 127.0.0.1:PORT
	// listener (the exact failure mode when another service holds 0.0.0.0:8443).
	held, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	heldPort := held.Addr().(*net.TCPAddr).Port

	// A port we just released can be grabbed by another process on a busy CI runner
	// between Close and the check, so a released port is tried a few times.
	freePort := 0
	for i := 0; i < 10; i++ {
		free, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := free.Addr().(*net.TCPAddr).Port
		free.Close()
		if err := checkPortSpecs([]PortSpec{{Port: p}, {Port: p, Bind: "127.0.0.1"}}, nil); err == nil {
			freePort = p
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if freePort == 0 {
		t.Fatal("every released port reported busy")
	}

	fakeOwners := func(_ string) map[int][]portOwner {
		return map[int][]portOwner{
			heldPort: {{addr: fmt.Sprintf("0.0.0.0:%d", heldPort), host: "0.0.0.0", proc: "python", pid: 415781}},
		}
	}
	err = checkPortSpecs([]PortSpec{
		{Port: freePort, Role: "free"},
		{Port: heldPort, Bind: "127.0.0.1", Role: "локальный nginx (self-steal / заглушка)"},
	}, fakeOwners)
	if err == nil {
		t.Fatal("busy loopback port shadowed by 0.0.0.0 listener was not reported")
	}
	for _, want := range []string{
		fmt.Sprintf("127.0.0.1:%d", heldPort),
		"python",
		"pid 415781",
		"ps -fp 415781 && systemctl status 415781",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), fmt.Sprintf("• %d/tcp ", freePort)) {
		t.Fatalf("free port %d unexpectedly listed:\n%v", freePort, err)
	}
}

func TestParseSSOwnersAndHints(t *testing.T) {
	sample := strings.Join([]string{
		`LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:(("python",pid=415781,fd=7))`,
		`LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=101,fd=6),("nginx",pid=102,fd=6))`,
		`LISTEN 0 511 [::]:80 [::]:* users:(("nginx",pid=101,fd=7))`,
		`LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:* users:(("systemd-resolve",pid=512,fd=14))`,
		`LISTEN 0 128 203.0.113.10:8443 0.0.0.0:* users:(("other",pid=900,fd=5))`,
		`LISTEN 0 128 127.0.0.1:2097 0.0.0.0:*`,
	}, "\n")

	owners := parseSSOwners(sample)
	if len(owners[80]) != 3 {
		t.Fatalf("port 80 owners = %+v", owners[80])
	}
	if len(owners[53]) != 1 || owners[53][0].host != "127.0.0.53" {
		t.Fatalf("port 53 host normalization failed: %+v", owners[53])
	}

	// Loopback spec on 8443 must match 0.0.0.0:8443 (python) and ignore unrelated 203.0.113.10:8443 (other).
	err := formatBusyPortsError([]PortSpec{
		{Port: 80, Role: "HTTP и сертификаты Let's Encrypt"},
		{Port: 8443, Bind: "127.0.0.1", Role: "локальный nginx (self-steal / заглушка)"},
		{Port: 2097, Bind: "127.0.0.1", Role: "веб-панель"},
	}, map[string]map[int][]portOwner{"tcp": owners})
	msg := err.Error()
	for _, want := range []string{
		"80/tcp (HTTP и сертификаты Let's Encrypt) — nginx (pid 101, +1, 0.0.0.0:80, [::]:80)",
		"127.0.0.1:8443/tcp (локальный nginx (self-steal / заглушка)) — python (pid 415781, 0.0.0.0:8443)",
		"127.0.0.1:2097/tcp (веб-панель) — 127.0.0.1:2097",
		"systemctl disable --now nginx",
		"ps -fp 415781 && systemctl status 415781",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("formatted error missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "other") {
		t.Fatalf("unrelated public IP owner leaked into loopback 8443 report:\n%s", msg)
	}
}
