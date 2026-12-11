package firewall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPortsFromConfigs(t *testing.T) {
	xray := []byte(`{"inbounds":[
		{"tag":"api","listen":"127.0.0.1","port":10085,"protocol":"dokodemo-door"},
		{"tag":"VLESS_NL","listen":"0.0.0.0","port":443,"protocol":"vless","streamSettings":{"network":"tcp"}},
		{"tag":"HY_NL","port":443,"protocol":"hysteria","streamSettings":{"network":"hysteria"}},
		{"tag":"MKCP_NL","port":2443,"protocol":"vless","streamSettings":{"network":"mkcp"}},
		{"tag":"XHTTP_NL","listen":"203.0.113.5","port":"8443","protocol":"vless","streamSettings":{"network":"xhttp"}}]}`)
	got := map[string]bool{}
	for _, p := range XrayPorts(xray) {
		got[p.String()] = true
	}
	if len(got) != 4 || !got["443/tcp"] || !got["443/udp"] || !got["8443/tcp"] || !got["2443/udp"] {
		t.Fatalf("xray ports %v", got)
	}
	caddy := []byte(`{"apps":{"http":{"servers":{"https0":{"listen":["127.0.0.1:8443"]},"https1":{"listen":[":47321"]},"http":{"listen":[":80"]}}}}}`)
	got = map[string]bool{}
	for _, p := range CaddyPorts(caddy) {
		got[p.String()] = true
	}
	if len(got) != 2 || !got["47321/tcp"] || !got["80/tcp"] {
		t.Fatalf("caddy ports %v", got)
	}
	if len(ListenPort("127.0.0.1:9443", "gw")) != 0 || ListenPort(":9443", "gw")[0].Port != 9443 {
		t.Fatal("gateway port")
	}
}

func TestXrayPortsByTransport(t *testing.T) {
	cfg := []byte(`{"inbounds":[
		{"tag":"both","port":1443,"protocol":"shadowsocks","settings":{"network":"tcp,udp"}},
		{"tag":"udp","port":2443,"protocol":"dokodemo-door","settings":{"network":"udp"}},
		{"tag":"wg","port":3443,"protocol":"wireguard"},
		{"tag":"local","listen":" localhost ","port":4443,"protocol":"vless"},
		{"tag":"socket","listen":"/dev/shm/vless.sock","port":5443,"protocol":"vless"}
	]}`)
	got := map[string]bool{}
	for _, p := range XrayPorts(cfg) {
		got[p.String()] = true
	}
	if len(got) != 4 || !got["1443/tcp"] || !got["1443/udp"] || !got["2443/udp"] || !got["3443/udp"] {
		t.Fatalf("Xray ports = %v", got)
	}
}

func TestRender(t *testing.T) {
	s := Render(Spec{SSH: []int{2222}, Ports: []Port{{Port: 443, Proto: "tcp", Why: "a"}, {Port: 443, Proto: "tcp", Why: "b"}, {Port: 443, Proto: "udp"}, {Port: 2222, Proto: "tcp"}}})
	for _, want := range []string{
		"policy drop",
		"timeout 30m",
		"size 65535; flags dynamic,timeout",
		"hook prerouting priority raw - 5",
		"tcp flags & (syn | psh | ack) == psh drop",
		"tcp option maxseg size 1-535 drop",
		"ct state new tcp flags & (fin | syn | rst | ack) != syn drop",
		"ip saddr @trusted4 goto trusted_in",
		"ip saddr @scanners4 drop",
		"udp sport { 17, 19, 53, 111, 123, 137, 161, 389 } ct state new drop",
		"update @ssh_rate4",
		"update @syn_rate4",
		"add @conn_lim4 { ip saddr ct count over 512 } drop",
		"update @udp_rate4",
		"tcp dport { 2222 } accept",
		"tcp dport { 443 } accept",
		"udp dport { 443 } accept",
		"add @scanners4",
		"echo-request",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	// Trusted addresses must bypass scanner bans before @scanners4 drop.
	if strings.Index(s, "ip saddr @trusted4 goto trusted_in") > strings.Index(s, "ip saddr @scanners4 drop") {
		t.Fatalf("@trusted4 must precede @scanners4 drop:\n%s", s)
	}
	if SSHPortsString(s) != "{ 2222 }" {
		t.Errorf("ssh %q", SSHPortsString(s))
	}
	quiet := Render(Spec{SSH: []int{22}, Ports: []Port{{Port: 443, Proto: "tcp"}, {Port: 443, Proto: "udp"}}, Conf: Conf{NoTrap: true, NoPing: true, NoDDoS: true}})
	for _, unwanted := range []string{"add @scanners4", "trap_rate4", "echo-request", "syn_rate4", "conn_lim4", "udp_rate4"} {
		if strings.Contains(quiet, unwanted) {
			t.Errorf("unexpected %q left in\n%s", unwanted, quiet)
		}
	}
}

func TestParseTrustedAndCollapse(t *testing.T) {
	good := map[string]string{
		"203.0.113.5":        "203.0.113.5",
		"198.51.100.7/24":    "198.51.100.0/24",
		"203.0.113.9/32":     "203.0.113.9",
		"2001:db8::1":        "2001:db8::1",
		"2001:db8:0:1::5/64": "2001:db8:0:1::/64",
		"::ffff:203.0.113.8": "203.0.113.8",
	}
	for in, want := range good {
		got, err := ParseTrusted(in)
		if err != nil || got != want {
			t.Errorf("ParseTrusted(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "not-an-ip", "127.0.0.1", "::1", "0.0.0.0", "0.0.0.0/0", "::/0", "224.0.0.1", "224.0.0.0/4", "198.51.100.1/33"} {
		if got, err := ParseTrusted(bad); err == nil {
			t.Errorf("ParseTrusted(%q) accepted as %q", bad, got)
		}
	}
	v4, v6 := collapsePrefixes([]string{
		"198.51.100.5", "198.51.100.0/24", "198.51.100.128/25", "203.0.113.9", "203.0.113.9",
		"2001:db8::1", "2001:db8::/48", "junk",
	})
	if strings.Join(v4, ",") != "198.51.100.0/24,203.0.113.9" {
		t.Fatalf("collapse v4 = %v", v4)
	}
	if strings.Join(v6, ",") != "2001:db8::/48" {
		t.Fatalf("collapse v6 = %v", v6)
	}
	s := Render(Spec{SSH: []int{22}, Ports: []Port{{Port: 443, Proto: "tcp"}}, Conf: Conf{Trusted: []string{"198.51.100.5", "198.51.100.0/24", "2001:db8::/48"}}})
	for _, want := range []string{
		"set allow4 { type ipv4_addr; flags interval; elements = { 198.51.100.0/24 }; }",
		"set allow6 { type ipv6_addr; flags interval; elements = { 2001:db8::/48 }; }",
		"ip saddr @allow4 goto trusted_in",
		"ip6 saddr @allow6 goto trusted_in",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

// The node gateway: only the nodes' addresses, everyone with GatewayOpen, nobody with none.
func TestRenderLimitedPort(t *testing.T) {
	gw := Port{Port: 9443, Proto: "tcp", Why: "node gateway", From: []string{"203.0.113.5", "2001:db8::7", "junk"}, Restricted: true}
	s := Render(Spec{SSH: []int{22}, Ports: []Port{{Port: 443, Proto: "tcp"}, gw}})
	for _, want := range []string{"ip saddr { 203.0.113.5 } tcp dport 9443 accept", "ip6 saddr { 2001:db8::7 } tcp dport 9443 accept", "tcp dport { 443 } accept"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "{ 443, 9443 }") {
		t.Error("the gateway is open to everyone")
	}
	if open := Render(Spec{SSH: []int{22}, Ports: []Port{gw}, Conf: Conf{GatewayOpen: true}}); !strings.Contains(open, "tcp dport { 9443 } accept") {
		t.Errorf("gateway open:\n%s", open)
	}
	none := gw
	none.From = nil
	if s := Render(Spec{SSH: []int{22}, Ports: []Port{none}}); strings.Contains(s, "9443") {
		t.Errorf("a limited port without addresses must stay closed:\n%s", s)
	}
	// Allowed by hand wins over the limit.
	if s := Render(Spec{SSH: []int{22}, Ports: []Port{gw, {Port: 9443, Proto: "tcp", Why: "allowed by hand"}}}); !strings.Contains(s, "tcp dport { 9443 } accept") {
		t.Errorf("hand-allowed port:\n%s", s)
	}
	// nft accepts the ruleset (check mode, nothing is loaded).
	if _, err := exec.LookPath("nft"); err == nil && os.Getuid() == 0 {
		cmd := exec.Command("nft", "-c", "-f", "-")
		cmd.Stdin = strings.NewReader(s)
		if out, err := cmd.CombinedOutput(); err != nil && !strings.Contains(string(out), "Operation not permitted") {
			t.Fatalf("nft -c: %v\n%s", err, out)
		}
	}
}

func TestSync(t *testing.T) {
	t.Setenv("VYNEL_FIREWALL_CONF", filepath.Join(t.TempDir(), "firewall.json"))
	loaded := ""
	var calls []string
	Runner = func(_ context.Context, stdin string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch {
		case args[0] == "-f":
			if strings.Contains(stdin, "table inet "+Table) {
				loaded = stdin
			}
		case args[0] == "list" && loaded == "":
			return nil, errors.New("no table")
		case args[0] == "list" && loaded != "":
			return []byte("table exists"), nil
		case args[0] == "delete":
			loaded = ""
		}
		return nil, nil
	}
	defer func() { Runner = defaultRunner }()
	m := &Manager{sshAt: time.Now()}
	ctx := context.Background()
	ports := []Port{{Port: 443, Proto: "tcp", Why: "nginx"}}

	// Off (no file): nothing loaded.
	if err := m.Sync(ctx, ports); err != nil || loaded != "" {
		t.Fatalf("off: %v %q", err, loaded)
	}
	if err := SaveConf(Conf{Enabled: true, Allow: []string{"5000/udp"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(ctx, ports); err != nil || !strings.Contains(loaded, "udp dport { 5000 } accept") {
		t.Fatalf("on: %v\n%s", err, loaded)
	}
	if err := m.Sync(ctx, ports); err != nil || !strings.Contains(loaded, "udp dport { 5000 } accept") {
		t.Fatalf("unchanged rules were not preserved: %v", calls)
	}
	if err := SaveConf(Conf{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(ctx, ports); err != nil || loaded != "" {
		t.Fatalf("off again: %v %q", err, loaded)
	}
}

func TestSyncFallsBackWithoutConnLimit(t *testing.T) {
	t.Setenv("VYNEL_FIREWALL_CONF", filepath.Join(t.TempDir(), "firewall.json"))
	loaded := ""
	Runner = func(_ context.Context, stdin string, args ...string) ([]byte, error) {
		switch {
		case args[0] == "-f" && strings.Contains(stdin, "ct count over"):
			return []byte("Error: Could not process rule: Operation not supported"), errors.New("exit 1")
		case args[0] == "-f" && strings.Contains(stdin, "table inet "+Table):
			loaded = stdin
		case args[0] == "list" && loaded == "":
			return nil, errors.New("no table")
		case args[0] == "list" && loaded != "":
			return []byte("table exists"), nil
		}
		return nil, nil
	}
	defer func() { Runner = defaultRunner }()
	if err := SaveConf(Conf{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{sshAt: time.Now()}
	if err := m.Sync(context.Background(), []Port{{Port: 443, Proto: "tcp"}}); err != nil {
		t.Fatalf("expected fallback to succeed: %v", err)
	}
	if strings.Contains(loaded, "ct count") || !strings.Contains(loaded, "update @syn_rate4") {
		t.Fatalf("expected syn_rate without ct count:\n%s", loaded)
	}
}

func TestBannedSkipsNonIPAndEmptyEntries(t *testing.T) {
	orig := Runner
	defer func() { Runner = orig }()
	Runner = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[len(args)-1] {
		case "scanners4":
			return []byte("table inet vynel {\n\tset scanners4 {\n\t\telements = { , 198.51.100.7 timeout 30m expires 29m, comment_junk,   }\n\t}\n}\n"), nil
		case "scanners6":
			return []byte("table inet vynel {\n\tset scanners6 {\n\t\telements = { 2001:db8::9 timeout 30m, not-an-ip }\n\t}\n}\n"), nil
		default:
			return nil, errors.New("unexpected set")
		}
	}
	got := Banned(context.Background())
	if len(got) != 2 || !strings.HasPrefix(got[0], "198.51.100.7 ") || !strings.HasPrefix(got[1], "2001:db8::9 ") {
		t.Fatalf("unexpected Banned() entries: %q", got)
	}
}
