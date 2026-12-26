package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/node/firewall"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/warp"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// nginxNode marks a node's agent as able to run nginx, as its Hello would.
func (f *fixture) nginxNode(t *testing.T, n *store.Node) {
	t.Helper()
	if err := store.SetNodeFacts(f.ctx, f.s.st.DB, n.ID, store.NodeFacts{NginxVersion: "1.24.0", Capabilities: []string{CapNginx}}); err != nil {
		t.Fatal(err)
	}
}

func inboundByTag(t *testing.T, cfg []byte, tag string) map[string]any {
	t.Helper()
	var c struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if err := json.Unmarshal(cfg, &c); err != nil {
		t.Fatal(err)
	}
	for _, in := range c.Inbounds {
		if in["tag"] == tag {
			return in
		}
	}
	t.Fatalf("no inbound %s", tag)
	return nil
}

func contains(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Fatalf("missing %q in:\n%s", w, s)
		}
	}
}

// Reality alone keeps :443; nginx is its target on loopback, as Caddy was.
func TestNginxRealityOnly(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "")
	f.nginxNode(t, n)
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 || ds.Caddy != nil || ds.Nginx == "" {
		t.Fatalf("problems %v caddy %d nginx %d", ds.Problems, len(ds.Caddy), len(ds.Nginx))
	}
	if strings.Contains(ds.Nginx, "ssl_preread") {
		t.Fatal("no SNI router for Reality alone")
	}
	contains(t, ds.Nginx, "listen 127.0.0.1:8443 ssl proxy_protocol http2;", "server_name nl.example.com;")
	in := inboundByTag(t, ds.Config, "VLESS_NL")
	if in["port"] != float64(443) || in["listen"] != "0.0.0.0" {
		t.Fatalf("Reality moved: %v %v", in["listen"], in["port"])
	}
}

// One domain for Reality, the panel and subscriptions (the minimal all-in-one): every name the
// panel's site has is a Reality name, so Reality keeps :443 and the site sits on its target.
func TestNginxOneDomainNoRouter(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "nl.example.com")
	f.nginxNode(t, n)
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	if strings.Contains(ds.Nginx, "ssl_preread") || strings.Contains(ds.Nginx, "\nstream {") {
		t.Fatalf("SNI router for names Reality already has:\n%s", ds.Nginx)
	}
	contains(t, ds.Nginx, "listen 127.0.0.1:8443 ssl proxy_protocol http2;", "server_name nl.example.com;", "location ^~ /s/ {")
	in := inboundByTag(t, ds.Config, "VLESS_NL")
	if in["port"] != float64(443) || in["listen"] != "0.0.0.0" {
		t.Fatalf("Reality moved: %v %v", in["listen"], in["port"])
	}
	// The firewall opens 443 for Reality and 80 for nginx; the target on loopback stays closed.
	open := map[string]bool{}
	for _, p := range append(firewall.XrayPorts(ds.Config), firewall.NginxPorts(ds.Nginx)...) {
		open[fmt.Sprintf("%d/%s", p.Port, p.Proto)] = true
	}
	if !open["443/tcp"] || !open["80/tcp"] || open["8443/tcp"] {
		t.Fatalf("firewall ports %v", open)
	}
}

// Reality with extra server names (e.g. names an operator's whitelist lets through): a site on
// one of them needs no router; a site on another name gets one that sends every Reality name to
// Xray.
func TestNginxRealityExtraNames(t *testing.T) {
	for _, tc := range []struct {
		sub    string
		router bool
	}{{"nl.example.com", false}, {"sub.example.com", true}} {
		f := newFixture(t)
		n, prof := f.aio(t, tc.sub)
		f.nginxNode(t, n)
		if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
			t.Fatal(err)
		}
		must(f.s.UpdateProfile(f.ctx, ActorCLI, prof.ID, ProfileInput{Name: prof.Name, Override: map[string]any{
			"streamSettings": map[string]any{"realitySettings": map[string]any{"serverNames": []any{"nl.example.com", "wl.example.ru"}}}}}))
		ds := must(f.s.DesiredState(f.ctx, n.ID))
		if len(ds.Problems) > 0 {
			t.Fatal(ds.Problems)
		}
		in := inboundByTag(t, ds.Config, "VLESS_NL")
		names := in["streamSettings"].(map[string]any)["realitySettings"].(map[string]any)["serverNames"]
		if fmt.Sprint(names) != "[nl.example.com wl.example.ru]" {
			t.Fatalf("%s: server names %v", tc.sub, names)
		}
		if got := strings.Contains(ds.Nginx, "ssl_preread on;"); got != tc.router {
			t.Fatalf("%s: router %v, want %v", tc.sub, got, tc.router)
		}
		if tc.router {
			contains(t, ds.Nginx, "nl.example.com 127.0.0.1:10443;", "wl.example.ru 127.0.0.1:10443;", "default 127.0.0.1:8443;")
		} else if in["port"] != float64(443) {
			t.Fatalf("Reality moved to %v", in["port"])
		}
	}
}

// Reality and the panel's subscription site on one IP: nginx takes :443 and routes by SNI.
func TestNginxAllInOneSNIRouter(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "sub.example.com")
	f.nginxNode(t, n)
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	contains(t, ds.Nginx, "ssl_preread on;", "nl.example.com 127.0.0.1:10443;", "default 127.0.0.1:8443;",
		"server_name sub.example.com;", "listen 127.0.0.1:8443 ssl proxy_protocol http2;")
	in := inboundByTag(t, ds.Config, "VLESS_NL")
	ss := in["streamSettings"].(map[string]any)
	if in["listen"] != "127.0.0.1" || in["port"] != float64(10443) || ss["sockopt"].(map[string]any)["acceptProxyProtocol"] != true {
		t.Fatalf("Reality not behind the router: %v", in)
	}
	if rs := ss["realitySettings"].(map[string]any); rs["xver"] != float64(2) {
		t.Fatalf("xver %v", rs["xver"])
	}
	// The firewall opens nginx's :443 and :80; Xray has no public TCP port left.
	ports := map[int]bool{}
	for _, p := range append(firewall.NginxPorts(ds.Nginx), firewall.XrayPorts(ds.Config)...) {
		if p.Proto == "tcp" {
			ports[p.Port] = true
		}
	}
	if !ports[443] || !ports[80] || len(ports) != 2 {
		t.Fatalf("ports %v", ports)
	}
	// The subscription link still points at :443.
	nis := must(store.ListNodeInbounds(f.ctx, f.s.st.DB, n.ID, 0))
	if h := must(f.s.HostFor(f.ctx, nis[0])); h.Port != 443 {
		t.Fatalf("host port %d", h.Port)
	}
}

// Ordinary Reality (TCP) and the standard XHTTP template on one 443: nginx takes the port and
// the single SNI router sends each front's names to its own loopback Xray.
func TestNginxTwoRealitySharePort(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "")
	f.nginxNode(t, n)
	prof := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "XHTTP std", TemplateID: "vless-xhttp-reality-std"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: prof.ID,
		Values: map[string]any{"NODE_DOMAIN": "xhttp.example.com"}}))
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	if got := strings.Count(ds.Nginx, "ssl_preread on;"); got != 1 {
		t.Fatalf("SNI routers %d:\n%s", got, ds.Nginx)
	}
	contains(t, ds.Nginx, "nl.example.com 127.0.0.1:10443;", "xhttp.example.com 127.0.0.1:10444;",
		"default 127.0.0.1:8443;", "server_name nl.example.com;", "server_name xhttp.example.com;",
		"listen 127.0.0.1:8443 ssl proxy_protocol http2;")
	a := inboundByTag(t, ds.Config, "VLESS_NL")
	if a["listen"] != "127.0.0.1" || a["port"] != float64(10443) {
		t.Fatalf("VLESS_NL: %v %v", a["listen"], a["port"])
	}
	b := inboundByTag(t, ds.Config, "XH_NL")
	if b["listen"] != "127.0.0.1" || b["port"] != float64(10444) {
		t.Fatalf("XH_NL: %v %v", b["listen"], b["port"])
	}
	// The firewall opens nginx's :443 and :80; the loopback Xray ports stay closed.
	ports := map[int]bool{}
	for _, p := range append(firewall.NginxPorts(ds.Nginx), firewall.XrayPorts(ds.Config)...) {
		if p.Proto == "tcp" {
			ports[p.Port] = true
		}
	}
	if !ports[443] || !ports[80] || len(ports) != 2 {
		t.Fatalf("ports %v", ports)
	}
	// Both connection points keep the public port.
	nis := must(store.ListNodeInbounds(f.ctx, f.s.st.DB, n.ID, 0))
	if len(nis) != 2 {
		t.Fatalf("inbounds %d", len(nis))
	}
	for _, ni := range nis {
		if h := must(f.s.HostFor(f.ctx, ni)); h.Port != 443 {
			t.Fatalf("%s: host port %d", ni.Tag, h.Port)
		}
	}
}

// A shared 443 needs every Reality front to fall back to a local site, otherwise nginx cannot
// serve the port's unknown names.
func TestNginxTwoRealitySharePortForeignTarget(t *testing.T) {
	f := newFixture(t)
	n, reality := f.aio(t, "")
	f.nginxNode(t, n)
	must(f.s.UpdateProfile(f.ctx, ActorCLI, reality.ID, ProfileInput{Name: reality.Name, Override: map[string]any{
		"streamSettings": map[string]any{"realitySettings": map[string]any{"target": "yandex.ru:443"}}}}))
	prof := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "XHTTP std", TemplateID: "vless-xhttp-reality-std"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: prof.ID,
		Values: map[string]any{"NODE_DOMAIN": "xhttp.example.com"}}))
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	found := false
	for _, p := range ds.Problems {
		if strings.Contains(p, "target is not local") {
			found = true
		}
	}
	if !found {
		t.Fatalf("problems %v", ds.Problems)
	}
}

// An old agent (no nginx capability) keeps getting the Caddy layout.
func TestNginxOldAgentGetsCaddy(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "sub.example.com")
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if ds.Caddy == nil || ds.Nginx != "" {
		t.Fatalf("caddy %d nginx %d", len(ds.Caddy), len(ds.Nginx))
	}
	if in := inboundByTag(t, ds.Config, "VLESS_NL"); in["port"] != float64(443) {
		t.Fatal("Caddy layout must not move Reality")
	}
}

const cdnTemplate = `id: my-cdn
version: 1
title: CDN
tag_pattern: CDNB_${NODE_CODE}
protocol: vless
client:
  flow: ""
variables:
  - { name: ORIGIN_DOMAIN, scope: node, source: input, default_from: node.domain, validate: domain }
  - { name: CDN_DOMAIN, scope: node, source: input, validate: domain }
  - { name: XRAY_PORT, scope: profile, source: const, default: 8086, validate: port }
  - { name: UPLINK_PATH, scope: profile, source: const, default: /upload, validate: path }
xray_inbound: |
  {"tag": "${TAG}", "port": "${XRAY_PORT}", "listen": "127.0.0.1", "protocol": "vless",
   "settings": {"clients": [], "decryption": "none"},
   "streamSettings": {"network": "xhttp", "xhttpSettings": {"mode": "packet-up", "path": "${UPLINK_PATH}"}}}
host:
  address: ${CDN_DOMAIN}
  port: 443
nginx:
  role: reverse_proxy_xhttp
  domain: ${ORIGIN_DOMAIN}
  server_names: [ "${CDN_DOMAIN}" ]
  path: ${UPLINK_PATH}
  upstream: 127.0.0.1:${XRAY_PORT}
  location: |
    proxy_pass http://127.0.0.1:${XRAY_PORT};
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_buffering off;
    proxy_request_buffering off;
    client_max_body_size 0;
  server: |
    large_client_header_buffers 8 64k;
`

// A CDN origin behind Reality: the SNI router, the CDN name on the origin site and the
// template's own nginx directives, as in the VK CDN guide.
func TestNginxCDNOrigin(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "")
	f.nginxNode(t, n)
	must(f.s.SaveTemplate(f.ctx, ActorCLI, "", cdnTemplate))
	p := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "CDN", TemplateID: "my-cdn"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: p.ID,
		Values: map[string]any{"CDN_DOMAIN": "cdn.example.com", "ORIGIN_DOMAIN": "origin.example.com"}}))
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	contains(t, ds.Nginx, "ssl_preread on;", "server_name origin.example.com cdn.example.com;", "location ^~ /upload {",
		"proxy_pass http://127.0.0.1:8086;", "large_client_header_buffers 8 64k;", "server_name nl.example.com;")
	if strings.Contains(ds.Nginx, "cdn.example.com/fullchain.pem") {
		t.Fatal("the CDN name must not get a certificate of its own")
	}
}

// Template checks run nginx -t: a typo in the template's directives is caught in the editor.
func TestNginxTemplateCheck(t *testing.T) {
	if _, err := os.Stat(NginxCheckBin); err != nil {
		t.Skip("nginx not installed")
	}
	f := newFixture(t)
	if _, _, err := f.s.CheckTemplate(cdnTemplate); err != nil {
		t.Fatalf("good template: %v", err)
	}
	bad := strings.Replace(cdnTemplate, "proxy_buffering off;", "proxy_bufering off;", 1)
	if _, _, err := f.s.CheckTemplate(bad); err == nil || !strings.Contains(err.Error(), "proxy_bufering") {
		t.Fatalf("typo not caught: %v", err)
	}
	inc := strings.Replace(cdnTemplate, "client_max_body_size 0;", "include /etc/passwd;", 1)
	if _, _, err := f.s.CheckTemplate(inc); err == nil || !strings.Contains(err.Error(), "include") {
		t.Fatalf("include accepted: %v", err)
	}
	// The old section name still works.
	old := strings.Replace(cdnTemplate, "\nnginx:\n", "\ncaddy:\n", 1)
	if tpl, _, err := f.s.CheckTemplate(old); err != nil || tpl.Web() == nil {
		t.Fatalf("caddy: alias: %v", err)
	}
	if _, err := xrayconf.ParseTemplate([]byte(old + "nginx:\n  role: selfsteal\n")); err == nil {
		t.Fatal("both sections accepted")
	}
}

// Session paths: nginx sends the whole panel domain to the panel, which shows the decoy itself
// (nginx keeps the decoy for its error pages: the panel restarting).
func TestNginxSessionPathsRoute(t *testing.T) {
	for _, domain := range []string{"sub.example.com", "nl.example.com"} { // own domain; one domain for everything
		t.Run(domain, func(t *testing.T) {
			f := newFixture(t)
			n, _ := f.aio(t, domain)
			f.nginxNode(t, n)
			if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetLoginMode(f.ctx, ActorCLI, ModeLink); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetSessionPaths(f.ctx, ActorCLI, true); err != nil {
				t.Fatal(err)
			}
			ds := must(f.s.DesiredState(f.ctx, n.ID))
			if len(ds.Problems) > 0 {
				t.Fatal(ds.Problems)
			}
			i := strings.Index(ds.Nginx, "server_name "+domain+";")
			if i < 0 {
				t.Fatal(ds.Nginx)
			}
			site := ds.Nginx[i:]
			site = site[:strings.Index(site, "\n    }\n")]
			// On the self-steal domain the decoy's "location /" used to win and the panel had
			// no route at all.
			contains(t, site, "location ^~ /s/ {", "location / {\n            proxy_pass http://127.0.0.1:2097;",
				"location = /404.html { root @@DECOY@@/")
			if strings.Count(site, "location / {") != 1 || strings.Contains(site, "try_files") {
				t.Fatalf("the decoy must come from the panel now:\n%s", site)
			}
		})
	}
}

// The same with Caddy: the panel's catch-all comes before the self-steal decoy's.
func TestCaddySessionPathsOneDomain(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "nl.example.com")
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetLoginMode(f.ctx, ActorCLI, ModeLink); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetSessionPaths(f.ctx, ActorCLI, true); err != nil {
		t.Fatal(err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	cfg := string(ds.Caddy)
	cfg = cfg[strings.Index(cfg, `"handler":"subroute"`):] // the site's routes, not its error pages
	panel := strings.Index(cfg, `"dial":"127.0.0.1:2097"`)
	decoy := strings.Index(cfg, `"handler":"file_server","root":"{env.VYNEL_DECOY_DIR}`)
	if panel < 0 || decoy < 0 || panel > decoy {
		t.Fatalf("the panel's catch-all must come first (panel %d, decoy %d):\n%s", panel, decoy, cfg)
	}
}

// A manual node gets no web server spec at all: the panel manages only its Xray config.
func TestManualNodeNoWebSpec(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "")
	f.nginxNode(t, n) // even with a modern agent that can run nginx
	if err := store.SetNodeManual(f.ctx, f.s.st.DB, n.ID, true); err != nil {
		t.Fatal(err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	if ds.Nginx != "" || ds.Caddy != nil {
		t.Fatalf("manual node got a web config: nginx %d, caddy %d", len(ds.Nginx), len(ds.Caddy))
	}
	if len(ds.Config) == 0 {
		t.Fatal("the Xray config must still be built")
	}
	// The checklist skips the web server, DNS and site steps instead of waiting on them.
	// The applied/desired hashes make the checklist reach those steps (the reconciler does this
	// once the node applies the snapshot).
	if err := store.SetNodeDesired(f.ctx, f.s.st.DB, n.ID, 1, ds.Hash); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeRuntime(f.ctx, f.s.st.DB, n.ID, store.NodeRuntime{AgentVersion: "t", XrayVersion: "x", AppliedHash: ds.Hash}); err != nil {
		t.Fatal(err)
	}
	steps := must(f.s.NodeChecklist(f.ctx, n.ID, func(int64) bool { return true }))
	byKey := map[string]string{}
	for _, s := range steps {
		byKey[s.Key] = s.State
	}
	for _, k := range []string{"web", "dns", "site"} {
		if byKey[k] != "skip" {
			t.Fatalf("checklist step %s = %s, want skip", k, byKey[k])
		}
	}
}

// Links at the domain root: the subscription upstream takes "location /", the panel's secret
// path keeps its own location and wins on prefix length.
func TestNginxRootPrefix(t *testing.T) {
	for _, domain := range []string{"sub.example.com", "nl.example.com"} { // own domain; one domain for everything
		t.Run(domain, func(t *testing.T) {
			f := newFixture(t)
			n, _ := f.aio(t, domain)
			f.nginxNode(t, n)
			if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPrefix, "/"); err != nil {
				t.Fatal(err)
			}
			ds := must(f.s.DesiredState(f.ctx, n.ID))
			if len(ds.Problems) > 0 {
				t.Fatal(ds.Problems)
			}
			webPath, err := f.s.WebPath(f.ctx)
			if err != nil || webPath == "" {
				t.Fatalf("webPath %q err %v", webPath, err)
			}
			i := strings.Index(ds.Nginx, "server_name "+domain+";")
			if i < 0 {
				t.Fatal(ds.Nginx)
			}
			site := ds.Nginx[i:]
			site = site[:strings.Index(site, "\n    }\n")]
			contains(t, site,
				"location / {\n            proxy_pass http://"+DefaultSubListen+";",
				"location ^~ "+webPath+" {\n            proxy_pass http://"+DefaultWebListen+";")
		})
	}
}

// Root subscription links and session paths both need the whole domain: a problem in the
// layout, not a silent one where the panel eats every subscription request.
func TestRootPrefixConflictsWithSessionPaths(t *testing.T) {
	for _, domain := range []string{"sub.example.com", "nl.example.com"} {
		t.Run(domain, func(t *testing.T) {
			f := newFixture(t)
			n, _ := f.aio(t, domain)
			f.nginxNode(t, n)
			if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubPrefix, "/"); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetLoginMode(f.ctx, ActorCLI, ModeLink); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetSessionPaths(f.ctx, ActorCLI, true); err != nil {
				t.Fatal(err)
			}
			ds := must(f.s.DesiredState(f.ctx, n.ID))
			found := false
			for _, p := range ds.Problems {
				if strings.Contains(p, "session paths") {
					found = true
				}
			}
			if !found {
				t.Fatalf("no conflict problem: %v", ds.Problems)
			}
		})
	}
}

// Two Reality profiles attached to the same all-in-one node with the same domain report an SNI
// conflict instead of silently dropping the second inbound, while keeping the panel site intact.
func TestNginxTwoRealitySameSNIProblem(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "nl.example.com")
	f.nginxNode(t, n)
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	prof := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "XHTTP", TemplateID: "vless-xhttp-reality-std"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: prof.ID}))
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	found := false
	for _, p := range ds.Problems {
		if strings.Contains(p, "shares port 443 and SNI nl.example.com") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected duplicate SNI problem, got %v", ds.Problems)
	}
	contains(t, ds.Nginx, "ssl_preread on;", "nl.example.com 127.0.0.1:10443;", "default 127.0.0.1:8443;", "location ^~ /s/ {")
}

// A node's own decoy (DECOY_PATH) replaces the built-in site; a bad path is a problem and the built-in stays.
func TestNginxNodeCustomDecoy(t *testing.T) {
	for _, tc := range []struct {
		path string
		ok   bool
	}{{"/var/www/site", true}, {"/var/www/../x", false}, {"/etc/x", false}} {
		f := newFixture(t)
		n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
		prof := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
		must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: prof.ID, Values: map[string]any{"DECOY_PATH": tc.path}}))
		f.nginxNode(t, n)
		ds := must(f.s.DesiredState(f.ctx, n.ID))
		if tc.ok {
			if len(ds.Problems) > 0 {
				t.Fatalf("%s: problems %v", tc.path, ds.Problems)
			}
			contains(t, ds.Nginx, "root "+tc.path+";", "location = /404.html { root "+tc.path+";")
		} else {
			if len(ds.Problems) == 0 || !strings.Contains(strings.Join(ds.Problems, "\n"), "decoy_path") {
				t.Fatalf("%s: want decoy_path problem, got %v", tc.path, ds.Problems)
			}
			if strings.Contains(ds.Nginx, "root "+tc.path+";") {
				t.Fatalf("%s: bad path rendered:\n%s", tc.path, ds.Nginx)
			}
			contains(t, ds.Nginx, "root @@DECOY@@")
		}
	}
}

// Hysteria2 (built-in decoy) attached before Reality with DECOY_PATH on the same domain: the merged
// site must serve and answer 404 with the custom decoy.
func TestNginxMergedSiteCustomDecoyWins(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "NL", Country: "nl", Domain: "nl.example.com"}))
	hy := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Hy", TemplateID: "hysteria2"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: hy.ID}))
	re := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
	must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: re.ID, Values: map[string]any{"DECOY_PATH": "/var/www/site"}}))
	f.nginxNode(t, n)
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	contains(t, ds.Nginx, "root /var/www/site;", "location = /404.html { root /var/www/site;")
	if strings.Contains(ds.Nginx, "root @@DECOY@@") {
		t.Fatalf("built-in decoy rendered:\n%s", ds.Nginx)
	}
}

// Node-level DecoyPath applies to all sites on the node (including panel/subscription sites on
// the local node), and an inbound's DECOY_PATH overrides the node-level path.
func TestNginxNodeLevelDecoyPathAndOverride(t *testing.T) {
	f := newFixture(t)
	nodePath := "/var/www/node-decoy"
	n, _, err := f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "DE", Country: "de", Domain: "de.example.com", DecoyPath: &nodePath})
	if err != nil {
		t.Fatal(err)
	}
	re := must(f.s.CreateProfile(f.ctx, ActorCLI, ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"}))
	ni := must(f.s.AttachProfile(f.ctx, ActorCLI, AttachInput{NodeID: n.ID, ProfileID: re.ID}))
	f.nginxNode(t, n)

	// Without inbound DECOY_PATH, the node-level DecoyPath is used.
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	contains(t, ds.Nginx, "root /var/www/node-decoy;", "location = /404.html { root /var/www/node-decoy;")

	// Inbound DECOY_PATH overrides the node-level DecoyPath.
	must(f.s.UpdateNodeInbound(f.ctx, ActorCLI, ni.ID, NodeInboundInput{Values: map[string]any{"DECOY_PATH": "/var/www/inbound-decoy"}}))
	ds = must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatal(ds.Problems)
	}
	contains(t, ds.Nginx, "root /var/www/inbound-decoy;", "location = /404.html { root /var/www/inbound-decoy;")
	if strings.Contains(ds.Nginx, "root /var/www/node-decoy;") {
		t.Fatalf("node-level decoy should be overridden by inbound DECOY_PATH:\n%s", ds.Nginx)
	}
}

// vless-xhttp-tls on an all-in-one local node must offload TLS to nginx so the web panel and
// subscription site keep serving :443 alongside the XHTTP path, while client links stay on :443 TLS.
func TestNginxXHTTPTLSAllInOnePanelAlive(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "nl.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	webPath := must(f.s.WebPath(f.ctx))

	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{TemplateID: "vless-xhttp-tls"}); err != nil {
		t.Fatalf("ApplyNodeConfig(vless-xhttp-tls): %v", err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatalf("unexpected problems: %v", ds.Problems)
	}
	in := inboundByTag(t, ds.Config, "vless-xhttp-tls")
	if in["listen"] != "127.0.0.1" || in["port"] != float64(10443) {
		t.Fatalf("expected XHTTP inbound offloaded to 127.0.0.1:10443, got %v:%v", in["listen"], in["port"])
	}
	ss := in["streamSettings"].(map[string]any)
	if ss["security"] != "none" || ss["tlsSettings"] != nil {
		t.Fatalf("expected plain HTTP on loopback, got streamSettings=%v", ss)
	}
	contains(t, ds.Nginx,
		"listen 443 ssl http2;",
		"server_name nl.example.com;",
		"location ^~ /s/ {",
		"location ^~ "+webPath+" {",
		"location ^~ /api/stream {",
		"grpc_pass grpc://127.0.0.1:10443;",
		"client_body_buffer_size 1m;",
	)
	nis := must(store.ListNodeInbounds(f.ctx, f.s.st.DB, n.ID, 0))
	if len(nis) != 1 {
		t.Fatalf("expected 1 inbound, got %d", len(nis))
	}
	h := must(f.s.HostFor(f.ctx, nis[0]))
	if h.Port != 443 || h.Security != "tls" || h.SNI != "nl.example.com" || !strings.HasPrefix(h.Path, "/api/stream") {
		t.Fatalf("unexpected client host: %+v", h)
	}
}

func TestNginxXHTTPTLSOffloadsOnSeparateIPs(t *testing.T) {
	for _, withSNI := range []bool{false, true} {
		t.Run(fmt.Sprintf("SNI router=%t", withSNI), func(t *testing.T) {
			f := newFixture(t)
			n := &store.Node{Code: "NL", Local: !withSNI}
			if n.Local {
				for key, val := range map[string]string{
					SettingSubDomain: "node.example.com", SettingSubAddress: "192.0.2.1",
					SettingWebDomain: "node.example.com", SettingWebAddress: "192.0.2.2",
				} {
					if err := f.s.SetSetting(f.ctx, ActorCLI, key, val); err != nil {
						t.Fatal(err)
					}
				}
				if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			var inbounds []*xrayconf.RenderedInbound
			for i, ip := range []string{"192.0.2.1", "192.0.2.2"} {
				inbounds = append(inbounds, testTLSInbound(fmt.Sprintf("xhttp-%d", i), ip, "xhttp", "node.example.com"))
				if withSNI {
					inbounds = append(inbounds, testTLSInbound(fmt.Sprintf("raw-%d", i), ip, "raw", "raw.example.com"))
				}
			}
			spec, problems, err := f.s.nginxSpecWithRules(f.ctx, n, inbounds, nil)
			if err != nil || len(problems) > 0 {
				t.Errorf("nginx layout error = %v, problems = %v", err, problems)
			}
			if withSNI && (len(spec.Streams) != 2 || spec.Streams[0].Default == spec.Streams[1].Default) {
				t.Errorf("expected independent SNI router backends, got %+v", spec.Streams)
			}
			conf, err := nginxconf.Build(spec)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(conf, "location ^~ /api/stream {"); got != 2 {
				t.Fatalf("got %d XHTTP routes, want 2", got)
			}
		})
	}
}

func TestNginxDuplicateHTTPRoutesKeepOtherSites(t *testing.T) {
	f := newFixture(t)
	for key, value := range map[string]string{
		SettingWebDomain: "node.example.com", SettingWebPath: "/panel/", SettingSubDomain: "sub.example.com",
	} {
		if err := f.s.SetSetting(f.ctx, ActorCLI, key, value); err != nil {
			t.Fatal(err)
		}
	}
	inbounds := []*xrayconf.RenderedInbound{
		{Tag: "first", Inbound: map[string]any{"listen": "127.0.0.1", "port": 8081}},
		{Tag: "second", Inbound: map[string]any{"listen": "127.0.0.1", "port": 8082}},
		testTLSInbound("third", "0.0.0.0", "xhttp", "node.example.com"),
	}
	rules := []xrayconf.PortRule{
		{Kind: xrayconf.RuleNginxTLS, InboundTag: "first", Domain: "Node.Example.com", Path: "/api/stream"},
		{Kind: xrayconf.RuleNginxTLS, InboundTag: "second", Domain: "node.example.com", Path: "/api/stream"},
	}
	spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, inbounds, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 2 {
		t.Fatalf("expected two duplicate route problems, got %v", problems)
	}
	for _, problem := range problems {
		contains(t, problem, "shares port 443", "/api/stream")
	}
	var upstreams []string
	for _, site := range spec.Sites {
		for _, route := range site.Routes {
			if route.PathPrefix == "/api/stream" {
				upstreams = append(upstreams, route.Upstream)
			}
		}
	}
	if len(upstreams) != 1 || upstreams[0] != "127.0.0.1:8081" {
		t.Fatalf("expected only the first route in the plan, got %v", upstreams)
	}
	conf := must(nginxconf.Build(spec))
	contains(t, conf, "server_name sub.example.com;", "proxy_pass http://"+DefaultSubListen+";",
		"server_name node.example.com;", "proxy_pass http://"+DefaultWebListen+";",
		"grpc_pass grpc://127.0.0.1:8081;", "root @@DECOY@@/")
}

func TestNginxDuplicateXHTTPRouteWithSubscription(t *testing.T) {
	f := newFixture(t)
	for key, value := range map[string]string{SettingSubDomain: "node.example.com", SettingSubPrefix: "/api/stream/"} {
		if err := f.s.SetSetting(f.ctx, ActorCLI, key, value); err != nil {
			t.Fatal(err)
		}
	}
	in := testTLSInbound("xhttp", "0.0.0.0", "xhttp", "node.example.com")
	spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, []*xrayconf.RenderedInbound{in}, nil)
	if err != nil || len(problems) != 1 {
		t.Fatalf("nginx layout error = %v, problems = %v", err, problems)
	}
	contains(t, problems[0], "shares port 443", "/api/stream")
	conf := must(nginxconf.Build(spec))
	contains(t, conf, "proxy_pass http://"+DefaultSubListen+";", "root @@DECOY@@/")
	if strings.Contains(conf, "127.0.0.1:10443") {
		t.Fatalf("XHTTP replaced the subscription route:\n%s", conf)
	}
}

func TestNginxXHTTPTLSDuplicateWildcardRoutes(t *testing.T) {
	for _, binds := range [][2]string{{"::", "0.0.0.0"}, {"::", "0:0:0:0:0:0:0:0"}, {"", "::"}} {
		t.Run(fmt.Sprint(binds), func(t *testing.T) {
			f := newFixture(t)
			inbounds := []*xrayconf.RenderedInbound{
				testTLSInbound("first", binds[0], "xhttp", "node.example.com"),
				testTLSInbound("second", binds[1], "xhttp", "node.example.com"),
			}
			spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL"}, inbounds, nil)
			if err != nil || len(problems) != 1 {
				t.Fatalf("nginx layout error = %v, problems = %v", err, problems)
			}
			contains(t, problems[0], "second shares port 443", "/api/stream", "with first")
			if len(spec.Sites) != 1 || spec.Sites[0].Routes[0].Upstream != "127.0.0.1:10443" {
				t.Fatalf("expected the first XHTTP site, got %+v", spec.Sites)
			}
			conf := must(nginxconf.Build(spec))
			contains(t, conf, "listen 443 ssl http2;", "#ipv6#listen [::]:443 ssl http2;")
			if spec.Sites[0].Bind != "" {
				t.Fatalf("XHTTP site bind = %q, want wildcard", spec.Sites[0].Bind)
			}
		})
	}
}

func TestNginxDefaultHTTPPortConflicts(t *testing.T) {
	for _, httpPort := range []string{"0", "junk", "-1", "65536"} {
		t.Run(httpPort, func(t *testing.T) {
			f := newFixture(t)
			for key, value := range map[string]string{SettingSubDomain: "node.example.com", SettingCaddyHTTPPort: httpPort} {
				if err := f.s.SetSetting(f.ctx, ActorCLI, key, value); err != nil {
					t.Fatal(err)
				}
			}
			in := &xrayconf.RenderedInbound{Tag: "tcp-80", Inbound: map[string]any{"listen": "0.0.0.0", "port": 80}}
			spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, []*xrayconf.RenderedInbound{in}, nil)
			if err != nil || spec.HTTPPort != 80 || len(problems) != 1 {
				t.Fatalf("HTTP port = %d, nginx layout error = %v, problems = %v", spec.HTTPPort, err, problems)
			}
			contains(t, problems[0], "inbound tcp-80 listens on port 80 which nginx needs for certificates")
		})
	}
}

func TestNginxIPv6WildcardXHTTPWithSubscription(t *testing.T) {
	for _, bind := range []string{"::", "0:0:0:0:0:0:0:0"} {
		t.Run(bind, func(t *testing.T) {
			f := newFixture(t)
			must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
			in := testTLSInbound("xhttp", bind, "xhttp", "node.example.com")
			spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, []*xrayconf.RenderedInbound{in}, nil)
			if err != nil || len(problems) != 0 || len(spec.Sites) != 2 || spec.Sites[1].Bind != "" {
				t.Fatalf("nginx layout error = %v, problems = %v, sites = %+v", err, problems, spec.Sites)
			}
			conf := must(nginxconf.Build(spec))
			contains(t, conf, "listen 443 ssl http2;", "server_name sub.example.com;", "server_name node.example.com;", "location ^~ /api/stream {")
			if got := strings.Count(conf, "#ipv6#listen [::]:443 ssl http2 default_server;"); got != 1 {
				t.Fatalf("expected one IPv6 default server, got %d:\n%s", got, conf)
			}
		})
	}
}

func TestNginxDuplicateRoutesOnEquivalentIPs(t *testing.T) {
	for _, binds := range [][2]string{{"2001:db8::0:1", "2001:db8::1"}, {"::ffff:192.0.2.1", "192.0.2.1"}} {
		sites := []nginxconf.Site{
			{Domain: "node.example.com", Bind: binds[0], Routes: []nginxconf.Route{{Kind: nginxconf.KindStream, PathPrefix: "/x", Upstream: "127.0.0.1:10443"}}},
			{Domain: "node.example.com", Bind: binds[1], Routes: []nginxconf.Route{{Kind: nginxconf.KindStream, PathPrefix: "/x", Upstream: "127.0.0.1:10444"}}},
		}
		if problems := dropDuplicateNginxRoutes(sites); len(problems) != 1 || len(sites[1].Routes) != 0 {
			t.Fatalf("binds %v: duplicate routes not detected, problems = %v", binds, problems)
		}
		conf := must(nginxconf.Build(nginxconf.Spec{Sites: sites}))
		if got := strings.Count(conf, "server_name node.example.com;"); got != 1 {
			t.Fatalf("binds %v: expected one site, got %d", binds, got)
		}
	}
}

func testRealityInbound(tag, bind string, port int, domain string) *xrayconf.RenderedInbound {
	return &xrayconf.RenderedInbound{Tag: tag, Protocol: "vless", Inbound: map[string]any{
		"tag": tag, "listen": bind, "port": port, "protocol": "vless",
		"streamSettings": map[string]any{"security": "reality", "realitySettings": map[string]any{
			"target": "127.0.0.1:8443", "serverNames": []any{domain},
		}},
	}}
}

func TestNginxWildcardRealitySharesPort(t *testing.T) {
	f := newFixture(t)
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubAddress, "192.0.2.1"))
	for _, twoFronts := range []bool{false, true} {
		inbounds := []*xrayconf.RenderedInbound{testRealityInbound("first", "::", 443, "first.example.com")}
		if twoFronts {
			inbounds = append(inbounds, testRealityInbound("second", "0.0.0.0", 443, "second.example.com"))
		}
		spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, inbounds, nil)
		if err != nil || len(problems) != 0 || len(spec.Streams) != 1 || len(spec.Streams[0].Backends) != len(inbounds) {
			t.Fatalf("nginx layout error = %v, problems = %v, streams = %+v", err, problems, spec.Streams)
		}
		conf := must(nginxconf.Build(spec))
		contains(t, conf, "listen 443 reuseport;", "#ipv6#listen [::]:443 reuseport;", "server_name sub.example.com;")
	}
}

func TestNginxDefaultHTTPSPortSkipsRealityTarget(t *testing.T) {
	f := newFixture(t)
	must0(t, f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"))
	inbounds := []*xrayconf.RenderedInbound{
		testRealityInbound("reality", "::", 8444, "reality.example.com"),
		testTLSInbound("tls", "", "tcp", "tls.example.com"),
	}
	spec, problems, err := f.s.nginxSpecWithRules(f.ctx, &store.Node{Code: "NL", Local: true}, inbounds,
		[]xrayconf.PortRule{{Kind: xrayconf.RuleRealityFallback, InboundTag: "reality"}})
	if err != nil || len(problems) != 0 || len(spec.Streams) != 1 || spec.Streams[0].Default != "127.0.0.1:18443" {
		t.Fatalf("nginx layout error = %v, problems = %v, streams = %+v", err, problems, spec.Streams)
	}
	conf := must(nginxconf.Build(spec))
	contains(t, conf, "listen 127.0.0.1:8443 ssl proxy_protocol http2;", "listen 127.0.0.1:18443 ssl proxy_protocol http2;")
}

func testTLSInbound(tag, ip, network, domain string) *xrayconf.RenderedInbound {
	return &xrayconf.RenderedInbound{Tag: tag, Protocol: "vless", Inbound: map[string]any{
		"tag": tag, "listen": ip, "port": 443, "protocol": "vless",
		"streamSettings": map[string]any{
			"network": network, "security": "tls",
			"xhttpSettings": map[string]any{"path": "/api/stream"},
			"tlsSettings": map[string]any{"certificates": []any{
				map[string]any{"certificateFile": "vynel:cert:" + domain, "keyFile": "vynel:key:" + domain},
			}},
		},
	}}
}

// vless-xhttp-tls + hysteria2 on an all-in-one local node: panel + XHTTP share TCP 443 via nginx
// while Hysteria2 keeps UDP 443.
func TestNginxXHTTPTLSAndHysteria2AllInOne(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "nl.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	webPath := must(f.s.WebPath(f.ctx))

	cfg := `{
  "inbounds": [
    {
      "tag": "vless-xhttp-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "xhttp",
        "security": "tls",
        "tlsSettings": {"alpn": ["h2", "http/1.1"], "certificates": [{"certificateFile": "vynel:cert:$NODE_DOMAIN", "keyFile": "vynel:key:$NODE_DOMAIN"}]},
        "xhttpSettings": {"path": "/api/stream", "mode": "auto"}
      }
    },
    {
      "tag": "hysteria2",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "hysteria",
      "settings": {"version": 2, "clients": []},
      "streamSettings": {
        "network": "hysteria",
        "security": "tls",
        "tlsSettings": {"alpn": ["h3"], "certificates": [{"certificateFile": "vynel:cert:$NODE_DOMAIN", "keyFile": "vynel:key:$NODE_DOMAIN"}]},
        "hysteriaSettings": {"version": 2, "masquerade": {"type": "file", "dir": "vynel:decoy:cloud"}}
      }
    }
  ]
}`
	ports := []xrayconf.PortRule{
		{Kind: xrayconf.RuleDirect, InboundTag: "vless-xhttp-tls"},
		{Kind: xrayconf.RuleDirect, InboundTag: "hysteria2"},
		{Kind: xrayconf.RuleCert, Domain: "$NODE_DOMAIN"},
	}
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: cfg, Ports: ports}); err != nil {
		t.Fatalf("ApplyNodeConfig: %v", err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatalf("unexpected problems: %v", ds.Problems)
	}
	xhttp := inboundByTag(t, ds.Config, "vless-xhttp-tls")
	if xhttp["listen"] != "127.0.0.1" || xhttp["port"] != float64(10443) {
		t.Fatalf("xhttp not offloaded: %v:%v", xhttp["listen"], xhttp["port"])
	}
	hy := inboundByTag(t, ds.Config, "hysteria2")
	if hy["listen"] != "0.0.0.0" || hy["port"] != float64(443) {
		t.Fatalf("hysteria2 moved: %v:%v", hy["listen"], hy["port"])
	}
	contains(t, ds.Nginx,
		"listen 443 ssl http2;",
		"location ^~ /s/ {",
		"location ^~ "+webPath+" {",
		"location ^~ /api/stream {",
		"grpc_pass grpc://127.0.0.1:10443;",
	)
}

// Reality + vless-xhttp-tls on an all-in-one local node work together both on the same domain
// (behind Reality's local fallback target) and across distinct domains (via nginx's SNI router).
func TestNginxRealityAndXHTTPTLSAllInOne(t *testing.T) {
	t.Run("same-domain", func(t *testing.T) {
		f := newFixture(t)
		n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "nl.example.com"}))
		f.nginxNode(t, n)
		if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "nl.example.com"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
			t.Fatal(err)
		}
		webPath := must(f.s.WebPath(f.ctx))

		cfg := `{
  "inbounds": [
    {
      "tag": "vless-reality",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "raw",
        "security": "reality",
        "realitySettings": {"xver": 0, "target": "127.0.0.1:8443", "shortIds": ["$REALITY_SHORT_ID"], "privateKey": "$REALITY_PRIVATE_KEY", "serverNames": ["$NODE_DOMAIN"]}
      }
    },
    {
      "tag": "vless-xhttp-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "xhttp",
        "security": "tls",
        "tlsSettings": {"alpn": ["h2", "http/1.1"], "certificates": [{"certificateFile": "vynel:cert:$NODE_DOMAIN", "keyFile": "vynel:key:$NODE_DOMAIN"}]},
        "xhttpSettings": {"path": "/api/stream", "mode": "auto"}
      }
    }
  ]
}`
		ports := []xrayconf.PortRule{
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleRealityFallback, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-xhttp-tls"},
			{Kind: xrayconf.RuleCert, Domain: "$NODE_DOMAIN"},
		}
		if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: cfg, Ports: ports}); err != nil {
			t.Fatalf("ApplyNodeConfig: %v", err)
		}
		ds := must(f.s.DesiredState(f.ctx, n.ID))
		if len(ds.Problems) > 0 {
			t.Fatalf("unexpected problems: %v", ds.Problems)
		}
		if strings.Contains(ds.Nginx, "ssl_preread") {
			t.Fatalf("same-domain Reality + XHTTP TLS needs no SNI router:\n%s", ds.Nginx)
		}
		re := inboundByTag(t, ds.Config, "vless-reality")
		if re["listen"] != "0.0.0.0" || re["port"] != float64(443) {
			t.Fatalf("Reality moved: %v:%v", re["listen"], re["port"])
		}
		xhttp := inboundByTag(t, ds.Config, "vless-xhttp-tls")
		if xhttp["listen"] != "127.0.0.1" || xhttp["port"] != float64(10443) {
			t.Fatalf("XHTTP not offloaded: %v:%v", xhttp["listen"], xhttp["port"])
		}
		contains(t, ds.Nginx,
			"listen 127.0.0.1:8443 ssl proxy_protocol http2;",
			"server_name nl.example.com;",
			"location ^~ /s/ {",
			"location ^~ "+webPath+" {",
			"location ^~ /api/stream {",
			"grpc_pass grpc://127.0.0.1:10443;",
		)
	})

	t.Run("different-domains", func(t *testing.T) {
		f := newFixture(t)
		n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "nl.example.com"}))
		f.nginxNode(t, n)
		if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
			t.Fatal(err)
		}
		webPath := must(f.s.WebPath(f.ctx))

		cfg := `{
  "inbounds": [
    {
      "tag": "vless-reality",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "raw",
        "security": "reality",
        "realitySettings": {"xver": 0, "target": "127.0.0.1:8443", "shortIds": ["$REALITY_SHORT_ID"], "privateKey": "$REALITY_PRIVATE_KEY", "serverNames": ["$NODE_DOMAIN"]}
      }
    },
    {
      "tag": "vless-xhttp-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "xhttp",
        "security": "tls",
        "tlsSettings": {"alpn": ["h2", "http/1.1"], "certificates": [{"certificateFile": "vynel:cert:xhttp.example.com", "keyFile": "vynel:key:xhttp.example.com"}]},
        "xhttpSettings": {"path": "/api/stream", "mode": "auto"}
      }
    }
  ]
}`
		ports := []xrayconf.PortRule{
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleRealityFallback, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-xhttp-tls"},
			{Kind: xrayconf.RuleCert, Domain: "xhttp.example.com"},
		}
		if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: cfg, Ports: ports}); err != nil {
			t.Fatalf("ApplyNodeConfig: %v", err)
		}
		ds := must(f.s.DesiredState(f.ctx, n.ID))
		if len(ds.Problems) > 0 {
			t.Fatalf("unexpected problems: %v", ds.Problems)
		}
		re := inboundByTag(t, ds.Config, "vless-reality")
		if re["listen"] != "127.0.0.1" || re["port"] != float64(10444) {
			t.Fatalf("Reality not routed to 127.0.0.1:10444: %v:%v", re["listen"], re["port"])
		}
		ss := re["streamSettings"].(map[string]any)
		if ss["sockopt"].(map[string]any)["acceptProxyProtocol"] != true {
			t.Fatalf("Reality missing acceptProxyProtocol: %v", ss)
		}
		contains(t, ds.Nginx,
			"ssl_preread on;",
			"nl.example.com 127.0.0.1:10444;",
			"default 127.0.0.1:8443;",
			"server_name sub.example.com;",
			"server_name xhttp.example.com;",
			"location ^~ "+webPath+" {",
			"location ^~ /api/stream {",
			"grpc_pass grpc://127.0.0.1:10443;",
		)
	})
}

// A non-offloadable TLS inbound (e.g. Trojan on its own domain) shares :443 with the panel via
// nginx's SNI router; when it collides with a public site's SNI (regardless of inbound order), the
// conflict is detected and rejected.
func TestNginxNonOffloadableTLSSeparateDomainAndSameDomainConflict(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "vpn.example.com"}))
	f.nginxNode(t, n)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}

	trojanSeparate := `{
  "inbounds": [
    {
      "tag": "trojan-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "trojan",
      "settings": {"clients": []},
      "streamSettings": {
        "network": "raw",
        "security": "tls",
        "tlsSettings": {"certificates": [{"certificateFile": "vynel:cert:vpn.example.com", "keyFile": "vynel:key:vpn.example.com"}]}
      }
    }
  ]
}`
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: trojanSeparate,
		Ports:      []xrayconf.PortRule{{Kind: xrayconf.RuleDirect, InboundTag: "trojan-tls"}},
	}); err != nil {
		t.Fatalf("ApplyNodeConfig(trojan separate domain): %v", err)
	}
	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) > 0 {
		t.Fatalf("unexpected problems: %v", ds.Problems)
	}
	tr := inboundByTag(t, ds.Config, "trojan-tls")
	if tr["listen"] != "127.0.0.1" || tr["port"] != float64(10443) {
		t.Fatalf("trojan not routed behind SNI router: %v:%v", tr["listen"], tr["port"])
	}
	if tr["streamSettings"].(map[string]any)["sockopt"].(map[string]any)["acceptProxyProtocol"] != true {
		t.Fatalf("trojan missing acceptProxyProtocol")
	}
	contains(t, ds.Nginx,
		"ssl_preread on;",
		"vpn.example.com 127.0.0.1:10443;",
		"default 127.0.0.1:8443;",
		"listen 127.0.0.1:8443 ssl proxy_protocol http2;",
		"server_name sub.example.com;",
	)

	// Trojan + XHTTP TLS sharing the exact same domain on :443 (with Trojan listed FIRST) must be rejected.
	sameDomainConflict := `{
  "inbounds": [
    {
      "tag": "trojan-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "trojan",
      "settings": {"clients": []},
      "streamSettings": {
        "network": "raw",
        "security": "tls",
        "tlsSettings": {"certificates": [{"certificateFile": "vynel:cert:vpn.example.com", "keyFile": "vynel:key:vpn.example.com"}]}
      }
    },
    {
      "tag": "vless-xhttp-tls",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "xhttp",
        "security": "tls",
        "tlsSettings": {"certificates": [{"certificateFile": "vynel:cert:vpn.example.com", "keyFile": "vynel:key:vpn.example.com"}]},
        "xhttpSettings": {"path": "/api/stream", "mode": "auto"}
      }
    }
  ]
}`
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{
		ConfigJSON: sameDomainConflict,
		Ports: []xrayconf.PortRule{
			{Kind: xrayconf.RuleDirect, InboundTag: "trojan-tls"},
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-xhttp-tls"},
		},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for Trojan + XHTTP TLS on same domain, got %v", err)
	}
}

func TestDesiredFallbackKeepsWorkingInbounds(t *testing.T) {
	f := newFixture(t)
	n, _ := f.aio(t, "nl.example.com")
	f.nginxNode(t, n)
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}
	webPath := must(f.s.WebPath(f.ctx))

	// Save a broken node_config directly into the store (two plain TCP inbounds on :9000 alongside
	// Reality on :443) so xrayconf.BuildConfig fails during DesiredState.
	brokenCfg := `{
  "inbounds": [
    {
      "tag": "vless-reality",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "raw",
        "security": "reality",
        "realitySettings": {"xver": 0, "target": "127.0.0.1:8443", "shortIds": ["$REALITY_SHORT_ID"], "privateKey": "$REALITY_PRIVATE_KEY", "serverNames": ["$NODE_DOMAIN"]}
      }
    },
    {
      "tag": "dup-a",
      "port": 9000,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {"network": "raw", "security": "none"}
    },
    {
      "tag": "dup-b",
      "port": 9000,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {"network": "raw", "security": "none"}
    },
    {
      "tag": "hysteria",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "hysteria",
      "streamSettings": {"network": "hysteria"}
    }
  ]
}`
	doc := must(xrayconf.ParseConfigJSON(brokenCfg))
	if err := syncNodeInboundsTx(f.ctx, f.s.st.DB, n.ID, doc, "", nil); err != nil {
		t.Fatal(err)
	}
	nc := &store.NodeXrayConfig{
		NodeID:     n.ID,
		ConfigJSON: brokenCfg,
		Ports: []xrayconf.PortRule{
			{Kind: xrayconf.RuleDirect, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleRealityFallback, InboundTag: "vless-reality"},
			{Kind: xrayconf.RuleOpenPort, InboundTag: "dup-a", Port: 9000},
			{Kind: xrayconf.RuleOpenPort, InboundTag: "dup-b", Port: 9001},
			{Kind: xrayconf.RuleCert, InboundTag: "dup-b", Domain: "skipped.example.com"},
		},
	}
	must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))
	group := must(f.s.GroupByName(f.ctx, "Основная"))
	must0(t, f.s.GrantAccess(f.ctx, ActorCLI, group.ID, store.AccessNode, n.ID))
	user := must(f.s.CreateUser(f.ctx, ActorCLI, CreateUserInput{Username: "fallback-user"}))

	ds := must(f.s.DesiredState(f.ctx, n.ID))
	if len(ds.Problems) != 1 || !strings.Contains(ds.Problems[0], "dup-b: inbounds dup-a and dup-b both listen on") {
		t.Fatalf("expected one problem for the skipped inbound, got %v", ds.Problems)
	}
	if !equalJSON(ds.OpenPorts, []string{"9000/tcp"}) || strings.Contains(ds.Nginx, "skipped.example.com") {
		t.Fatalf("skipped inbound left port or cert rules: %v, %s", ds.OpenPorts, ds.Nginx)
	}
	want := []string{"vless-reality", "dup-a", "hysteria"}
	if len(ds.Inbounds) != len(want) || len(ds.Users) != len(want) {
		t.Fatalf("unexpected desired inbounds or users: %+v, %+v", ds.Inbounds, ds.Users)
	}
	for i, tag := range want {
		if clients := ds.Users[tag]; ds.Inbounds[i].Tag != tag || len(clients) != 1 || clients[0].ID != user.UUID {
			t.Fatalf("missing desired inbound or user for %s: %+v, %+v", tag, ds.Inbounds, clients)
		}
		inboundByTag(t, ds.Config, tag)
	}
	if strings.Contains(string(ds.Config), "dup-b") {
		t.Fatalf("conflicting inbound stayed in the config: %s", ds.Config)
	}
	contains(t, ds.Nginx,
		"listen 127.0.0.1:8443 ssl proxy_protocol http2;",
		"server_name nl.example.com;",
		"location ^~ /s/ {",
		"location ^~ "+webPath+" {",
	)

	t.Run("with WARP", func(t *testing.T) {
		must(f.s.SaveNodeWarp(f.ctx, ActorCLI, n.ID, NodeWarpInput{
			Enabled:       true,
			Transport:     warp.TransportWireGuard,
			RuleMode:      warp.RuleModeAll,
			CredMode:      "manual",
			SecretKey:     "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			PeerPublicKey: warp.DefaultPeerPublicKey,
			AddrV4:        "172.16.0.2/32",
			Endpoint:      warp.DefaultEndpoint,
		}))
		withWarp := must(f.s.DesiredState(f.ctx, n.ID))
		if !equalJSON(withWarp.Inbounds, ds.Inbounds) || !equalJSON(withWarp.Users, ds.Users) {
			t.Fatalf("unexpected desired inbounds or users: %+v, %+v", withWarp.Inbounds, withWarp.Users)
		}
		if !equalJSON(withWarp.Problems, ds.Problems) {
			t.Fatalf("expected only the skipped inbound problem, got %v", withWarp.Problems)
		}
		for _, tag := range want {
			inboundByTag(t, withWarp.Config, tag)
		}
		contains(t, string(withWarp.Config), `"tag":"`+xrayconf.WarpTag+`"`)
	})

	t.Run("all inbounds fail", func(t *testing.T) {
		nc.ConfigJSON = `{"inbounds":[{"tag":"dup-a","port":10085,"listen":"127.0.0.1","protocol":"vless"}]}`
		must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, nc))
		empty := must(f.s.DesiredState(f.ctx, n.ID))
		if len(empty.Inbounds) != 0 || len(empty.Users) != 0 || len(empty.OpenPorts) != 0 {
			t.Fatalf("skipped inbounds left users or ports: %+v", empty)
		}
		contains(t, empty.Nginx, "listen 443 ssl http2;", "location ^~ "+webPath+" {")
		if strings.Contains(empty.Nginx, "skipped.example.com") {
			t.Fatal("skipped inbound left its cert rule")
		}
	})
}

// ApplyNodeConfig and SetNodeInboundBinding reject conflicting layouts (two Reality fronts with the
// same SNI on :443) before saving, while disabling an inbound is always allowed.
func TestApplyNodeConfigAndBindingConflictValidation(t *testing.T) {
	f := newFixture(t)
	n := must(f.s.EnsureLocalNode(f.ctx, NodeInput{Name: "RU", Country: "ru", Domain: "nl.example.com"}))
	f.nginxNode(t, n)
	if err := f.s.SetSetting(f.ctx, ActorCLI, SettingSubDomain, "nl.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EnsureWebDefaults(f.ctx); err != nil {
		t.Fatal(err)
	}

	twoSameSNI := `{
  "inbounds": [
    {
      "tag": "reality-a",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "raw",
        "security": "reality",
        "realitySettings": {"xver": 0, "target": "127.0.0.1:8443", "shortIds": ["$REALITY_SHORT_ID"], "privateKey": "$REALITY_PRIVATE_KEY", "serverNames": ["$NODE_DOMAIN"]}
      }
    },
    {
      "tag": "reality-b",
      "port": 443,
      "listen": "0.0.0.0",
      "protocol": "vless",
      "settings": {"clients": [], "decryption": "none"},
      "streamSettings": {
        "network": "xhttp",
        "security": "reality",
        "realitySettings": {"xver": 0, "target": "127.0.0.1:8443", "shortIds": ["$REALITY_SHORT_ID"], "privateKey": "$REALITY_PRIVATE_KEY", "serverNames": ["$NODE_DOMAIN"]},
        "xhttpSettings": {"path": "/", "mode": "auto"}
      }
    }
  ]
}`
	rules := []xrayconf.PortRule{
		{Kind: xrayconf.RuleDirect, InboundTag: "reality-a"},
		{Kind: xrayconf.RuleRealityFallback, InboundTag: "reality-a"},
		{Kind: xrayconf.RuleDirect, InboundTag: "reality-b"},
		{Kind: xrayconf.RuleRealityFallback, InboundTag: "reality-b"},
	}

	// ApplyNodeConfig must reject two Reality fronts sharing :443 and the same SNI.
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: twoSameSNI, Ports: rules}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ApplyNodeConfig accepted duplicate Reality SNI: %v", err)
	}

	// Start from a valid config where reality-b uses a distinct port (8444).
	validCfg := strings.Replace(twoSameSNI, `"tag": "reality-b",
      "port": 443,`, `"tag": "reality-b",
      "port": 8444,`, 1)
	if _, err := f.s.ApplyNodeConfig(f.ctx, ActorCLI, n.ID, NodeConfigApplyInput{ConfigJSON: validCfg, Ports: rules}); err != nil {
		t.Fatalf("ApplyNodeConfig(valid): %v", err)
	}
	nis := must(store.ListNodeInbounds(f.ctx, f.s.st.DB, n.ID, 0))
	var idB int64
	for _, ni := range nis {
		if ni.Tag == "reality-b" {
			idB = ni.ID
		}
	}
	if idB == 0 {
		t.Fatal("reality-b inbound not found")
	}

	// Overriding reality-b onto port 443 (colliding SNI with reality-a) must be rejected.
	port443 := 443
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, idB, nil, nil, nil, false, &port443); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SetNodeInboundBinding accepted colliding port override: %v", err)
	}

	// Disabling an inbound is always allowed.
	disabled := false
	if err := f.s.SetNodeInboundBinding(f.ctx, ActorCLI, idB, &disabled, nil, nil, false, nil); err != nil {
		t.Fatalf("disabling inbound failed: %v", err)
	}
}
