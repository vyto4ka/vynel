package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
)

// TestWebServerSwitch moves a node from Caddy (an old panel's snapshot) to nginx and back,
// and checks that a failed start of nginx brings Caddy back: Reality needs its target.
func TestWebServerSwitch(t *testing.T) {
	caddyBin := os.Getenv("CADDY_BIN")
	nginxBin := os.Getenv("NGINX_BIN")
	if nginxBin == "" {
		nginxBin = "/usr/sbin/nginx"
	}
	if _, err := os.Stat(nginxBin); err != nil || caddyBin == "" {
		t.Skip("needs CADDY_BIN and nginx")
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o755)
	user := ""
	if os.Getuid() == 0 {
		user = "root"
	}
	a, err := New(Config{DataDir: dir, CaddyBin: caddyBin, NginxBin: nginxBin, NginxUser: user,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	httpsPort, httpPort, adminPort := xraytest.FreePort(t), xraytest.FreePort(t), xraytest.FreePort(t)
	caddyCfg, err := caddyconf.Build(caddyconf.Spec{AdminAddr: "127.0.0.1:" + strconv.Itoa(adminPort), Issuer: "internal",
		HTTPPort: httpPort, HTTPBinds: []string{"127.0.0.1"},
		Sites: []caddyconf.Site{{Domain: "node.example.com", Bind: "127.0.0.1", Port: httpsPort,
			Routes: []caddyconf.Route{{Kind: caddyconf.KindDecoy, Decoy: "cloud"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	nginxCfg := func(httpPort int) string {
		c, err := nginxconf.Build(nginxconf.Spec{Issuer: "internal", HTTPPort: httpPort, HTTPBinds: []string{"127.0.0.1"},
			Sites: []nginxconf.Site{{Domain: "node.example.com", Bind: "127.0.0.1", Port: httpsPort,
				Routes: []nginxconf.Route{{Kind: nginxconf.KindDecoy, Decoy: "cloud"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	server := func() string {
		tr := &http.Transport{TLSClientConfig: &tls.Config{ServerName: "node.example.com", InsecureSkipVerify: true}, //nolint:gosec // test
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(httpsPort))
			}}
		var last error
		for i := 0; i < 30; i++ {
			// The site's own name in SNI and Host: anything else is cut (strict SNI).
			resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get("https://node.example.com/")
			if err == nil {
				resp.Body.Close()
				if s := strings.ToLower(resp.Header.Get("Server")); s != "" {
					return s
				}
				return "caddy" // Caddy's config hides its Server header
			}
			last = err
			time.Sleep(100 * time.Millisecond)
		}
		return "down: " + last.Error()
	}
	ctx := context.Background()
	apply := func(c []byte, n string) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.applyWebLocked(ctx, c, n)
	}

	if err := apply(caddyCfg, ""); err != nil {
		t.Fatal(err)
	}
	if s := server(); s != "caddy" {
		t.Fatalf("caddy expected, got %s", s)
	}
	// nginx cannot start (its :80 is taken): Caddy comes back.
	busy, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(xraytest.FreePort(t)))
	if err != nil {
		t.Fatal(err)
	}
	busyPort := busy.Addr().(*net.TCPAddr).Port
	if err := apply(nil, nginxCfg(busyPort)); err == nil || !strings.HasPrefix(err.Error(), "nginx:") {
		t.Fatalf("nginx on a busy port: %v", err)
	}
	busy.Close()
	if s := server(); s != "caddy" || a.caddyCfg == nil || a.nginxCfg != "" {
		t.Fatalf("caddy not restored: %s", s)
	}
	// The real switch.
	if err := apply(nil, nginxCfg(httpPort)); err != nil {
		t.Fatal(err)
	}
	if s := server(); s != "nginx" || a.caddyCfg != nil {
		conf, _ := os.ReadFile(filepath.Join(dir, "web", "nginx", "nginx.conf"))
		errLog, _ := os.ReadFile(filepath.Join(dir, "web", "nginx", "error.log"))
		t.Fatalf("nginx expected, got %s\n%s\n%s", s, conf, errLog)
	}
	if ports := a.FirewallPorts(); len(ports) != 0 {
		t.Fatalf("loopback listeners are not public: %v", ports)
	}
	if _, err := os.Stat(filepath.Join(dir, "web", "tls", "node.example.com", "fullchain.pem")); err != nil {
		t.Fatalf("certificate store: %v", err)
	}
	// An old panel again (rollback of the panel): back to Caddy.
	if err := apply(caddyCfg, ""); err != nil {
		t.Fatal(err)
	}
	if s := server(); s != "caddy" || a.nginxCfg != "" {
		t.Fatalf("caddy expected after the old panel's snapshot, got %s", s)
	}
}

// A new site gets its certificate right after its config is applied, not at the next periodic
// check (a minute in production: the installer sat silent waiting for it).
func TestCertificateRightAfterConfig(t *testing.T) {
	nginxBin := os.Getenv("NGINX_BIN")
	if nginxBin == "" {
		nginxBin = "/usr/sbin/nginx"
	}
	if _, err := os.Stat(nginxBin); err != nil {
		t.Skip("needs nginx")
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o755)
	user := ""
	if os.Getuid() == 0 {
		user = "root"
	}
	a, err := New(Config{DataDir: dir, NginxBin: nginxBin, NginxUser: user, CertInterval: time.Hour,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.certLoop(ctx)
	httpsPort, httpPort := xraytest.FreePort(t), xraytest.FreePort(t)
	cfg, err := nginxconf.Build(nginxconf.Spec{Issuer: "internal", HTTPPort: httpPort, HTTPBinds: []string{"127.0.0.1"},
		Sites: []nginxconf.Site{{Domain: "node.example.com", Bind: "127.0.0.1", Port: httpsPort,
			Routes: []nginxconf.Route{{Kind: nginxconf.KindDecoy, Decoy: "cloud"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	err = a.applyWebLocked(ctx, nil, cfg)
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	xraytest.Eventually(t, 10*time.Second, "certificate issued", func() error {
		st, err := a.nginx.Certs.Status("node.example.com")
		if err != nil {
			return err
		}
		if st.Placeholder {
			return errors.New("still the placeholder")
		}
		return nil
	})
}

func TestWebTakesXrayPort(t *testing.T) {
	xrayPublic443 := []byte(`{"inbounds":[{"listen":"0.0.0.0","port":443,"protocol":"vless"}]}`)
	xrayLoopback := []byte(`{"inbounds":[{"listen":"127.0.0.1","port":10443,"protocol":"vless"},{"listen":"127.0.0.1","port":10444,"protocol":"vless"}]}`)
	nginxNoStream, err := nginxconf.Build(nginxconf.Spec{
		Issuer: "internal", HTTPPort: 80,
		Sites: []nginxconf.Site{{Domain: "node.example.com", LocalPort: 8443, ProxyProtocol: true,
			Routes: []nginxconf.Route{{Kind: nginxconf.KindDecoy, Decoy: "cloud"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	nginxWithStream, err := nginxconf.Build(nginxconf.Spec{
		Issuer: "internal", HTTPPort: 80,
		Streams: []nginxconf.Stream{{Port: 443, Default: "127.0.0.1:8443",
			Backends: []nginxconf.Backend{{Names: []string{"node.example.com"}, Addr: "127.0.0.1:10443"}}}},
		Sites: []nginxconf.Site{{Domain: "node.example.com", LocalPort: 8443, ProxyProtocol: true,
			Routes: []nginxconf.Route{{Kind: nginxconf.KindDecoy, Decoy: "cloud"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !webTakesXrayPort(xrayPublic443, xrayLoopback, nil, nginxWithStream) {
		t.Fatal("expected handover when nginx stream takes :443 from Xray")
	}
	if webTakesXrayPort(xrayLoopback, xrayPublic443, nil, nginxNoStream) {
		t.Fatal("reverse direction (nginx gives :443 back to Xray) must not trigger Xray-first handover")
	}
	if webTakesXrayPort(xrayPublic443, xrayPublic443, nil, nginxWithStream) {
		t.Fatal("unchanged Xray config cannot release ports")
	}
}

func TestWebTakesXrayBind(t *testing.T) {
	a := `{"listen":"192.0.2.1","port":443,"protocol":"vless"}`
	b := `{"listen":"192.0.2.2","port":"443","protocol":"vless"}`
	wildcard := `{"listen":"::","port":443,"protocol":"vless"}`
	v6 := `{"listen":"2001:db8::1","port":443,"protocol":"vless"}`
	local := `{"listen":"127.0.0.1","port":443,"protocol":"vless"}`
	udp := `{"listen":"192.0.2.1","port":443,"protocol":"hysteria"}`
	kcp := `{"listen":"192.0.2.1","port":443,"protocol":"vless","streamSettings":{"network":"mkcp"}}`
	udpOnly := `{"listen":"192.0.2.1","port":443,"protocol":"dokodemo-door","settings":{"network":"udp"}}`
	dual := `{"listen":"192.0.2.1","port":443,"protocol":"shadowsocks","settings":{"network":"tcp,udp"}}`
	unix := `{"listen":" /dev/shm/vless.sock ","port":443,"protocol":"vless"}`
	config := func(inbounds ...string) []byte {
		return []byte(`{"inbounds":[` + strings.Join(inbounds, ",") + `]}`)
	}
	for _, tt := range []struct {
		name      string
		cur, next []byte
		nginx     string
		caddy     []byte
		want      bool
	}{
		{name: "ip moves to nginx", cur: config(a, b), next: config(b), nginx: "listen 192.0.2.1:443 ssl;", want: true},
		{name: "ip moves to caddy", cur: config(a, b), next: config(b), caddy: []byte(`{"apps":{"http":{"servers":{"https":{"listen":["192.0.2.1:443"]}}}}}`), want: true},
		{name: "unrelated ip", cur: config(a), next: config(), nginx: "listen 192.0.2.2:443 ssl;"},
		{name: "wildcard shrinks", cur: config(wildcard), next: config(b), nginx: "listen 192.0.2.1:443 ssl;", want: true},
		{name: "nginx wildcard", cur: config(a), next: config(), nginx: "listen 443 ssl;", want: true},
		{name: "ipv6 wildcard only", cur: config(v6, a), next: config(a), nginx: "listen [::]:443 ssl;", want: true},
		{name: "ipv4 wildcard only", cur: config(v6, a), next: config(v6), nginx: "listen 443 ssl;", want: true},
		{name: "loopback moves to nginx", cur: config(local), next: config(), nginx: "listen 127.0.0.1:443 ssl;", want: true},
		{name: "api moves to nginx", cur: []byte(`{"api":{"listen":"127.0.0.1:8443"}}`), next: []byte(`{"api":{"listen":"127.0.0.1:10085"}}`), nginx: "listen 127.0.0.1:8443 ssl;", want: true},
		{name: "localhost API moves to nginx IPv6", cur: []byte(`{"api":{"listen":" Localhost : 8443 "}}`), next: config(), nginx: "listen [::1]:8443 ssl;", want: true},
		{name: "IPv6 loopback moves to Caddy localhost", cur: config(`{"listen":" ::1 ","port":443,"protocol":"vless"}`), next: config(), caddy: []byte(`{"apps":{"http":{"servers":{"https":{"listen":[" localhost : 443 "]}}}}}`), want: true},
		{name: "xray retains bind", cur: config(a, b), next: config(a), nginx: "listen 192.0.2.1:443 ssl;"},
		{name: "only udp remains", cur: config(a), next: config(udp), nginx: "listen 192.0.2.1:443 ssl;", want: true},
		{name: "udp released", cur: config(udp), next: config(), nginx: "listen 192.0.2.1:443 ssl;"},
		{name: "mkcp released", cur: config(kcp), next: config(), nginx: "listen 192.0.2.1:443 ssl;"},
		{name: "UDP dokodemo released", cur: config(udpOnly), next: config(), nginx: "listen 192.0.2.1:443 ssl;"},
		{name: "dual transport releases TCP", cur: config(dual), next: config(udpOnly), nginx: "listen 192.0.2.1:443 ssl;", want: true},
		{name: "Unix socket and nginx wildcard", cur: config(unix), next: config(), nginx: "listen 443 ssl;"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := webTakesXrayPort(tt.cur, tt.next, tt.caddy, tt.nginx); got != tt.want {
				t.Fatalf("webTakesXrayPort = %v, want %v", got, tt.want)
			}
		})
	}
}
