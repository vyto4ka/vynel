// Package caddyconf builds the Caddy JSON config of a node (docs/ARCHITECTURE.md §4.4,
// docs/INBOUNDS.md §2.3–2.4). It is pure: the panel computes it, the agent only loads it.
package caddyconf

import (
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/decoy"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// Route kinds.
const (
	KindDecoy  = "decoy"  // static decoy site (self-steal target, subscription domain root)
	KindProxy  = "proxy"  // plain reverse proxy (subscriptions)
	KindStream = "stream" // streaming reverse proxy for XHTTP: no buffering, long timeouts
)

// Route is one handler of a site, tried in order.
type Route struct {
	Kind       string
	PathPrefix string // "" matches everything
	Decoy      string // KindDecoy: site name (see package decoy)
	DecoyPath  string // KindDecoy: optional custom HTML file or directory path on the server
	Upstream   string // KindProxy/KindStream: host:port
	// InterceptErrors: nginx answers the upstream's errors with the site's own error page (the
	// subscriptions: an unknown token must look like any other missing page). Caddy ignores it.
	InterceptErrors bool
}

// Site is a domain served by Caddy.
type Site struct {
	Domain    string
	Bind      string // IP to listen on; "" = all addresses
	Port      int    // public HTTPS port when not behind Reality (default 443)
	LocalPort int    // >0: served on 127.0.0.1:LocalPort behind Reality instead
	Routes    []Route
	// ProxyProtocol: the listener reads a PROXY header from 127.0.0.1 (Reality's xver), so the
	// panel sees the client's address instead of 127.0.0.1. The header is optional.
	ProxyProtocol bool
}

// Spec is the whole node config.
type Spec struct {
	AdminAddr string // 127.0.0.1:2019
	Email     string // ACME account email (optional)
	Issuer    string // "acme" (default) or "internal" (tests)
	Sites     []Site
	HTTPBinds []string // addresses for the :80 ACME/redirect server; empty = all
	HTTPPort  int      // default 80 (tests use a high port)
}

// DecoyDirPlaceholder is expanded by Caddy from the environment the agent sets.
const DecoyDirPlaceholder = "{env.VYNEL_DECOY_DIR}"

// Build renders the Caddy JSON. Sites with the same domain and listener are merged (their
// routes concatenated in order), e.g. subscriptions and the self-steal decoy on one domain.
func Build(spec Spec) ([]byte, error) {
	if len(spec.Sites) == 0 {
		return nil, nil
	}
	type server struct {
		listen  string
		domains []string
		routes  map[string][]Route
		tls     bool
		proxy   bool
	}
	servers := map[string]*server{}
	var domains []string
	seenDomain := map[string]string{}
	for _, s := range spec.Sites {
		s.Domain = strings.ToLower(strings.TrimSpace(s.Domain))
		if s.Domain == "" {
			return nil, fmt.Errorf("site without domain")
		}
		// A domain may be served on several listeners (the panel on its own port next to the
		// subscriptions); it still gets one certificate.
		listen := listenAddr(s)
		if _, ok := seenDomain[s.Domain]; !ok {
			seenDomain[s.Domain] = listen
			domains = append(domains, s.Domain)
		}
		srv := servers[listen]
		if srv == nil {
			srv = &server{listen: listen, routes: map[string][]Route{}, tls: true}
			servers[listen] = srv
		}
		if _, ok := srv.routes[s.Domain]; !ok {
			srv.domains = append(srv.domains, s.Domain)
		}
		srv.routes[s.Domain] = append(srv.routes[s.Domain], s.Routes...)
		srv.proxy = srv.proxy || s.ProxyProtocol
	}

	httpServers := map[string]any{}
	names := make([]string, 0, len(servers))
	for l := range servers {
		names = append(names, l)
	}
	sort.Strings(names)
	for i, l := range names {
		srv := servers[l]
		var routes, errRoutes []any
		routes = append(routes, map[string]any{"handle": []any{hideServer()}})
		for _, d := range srv.domains {
			sub, dt, err := siteRoutes(srv.routes[d])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", d, err)
			}
			routes = append(routes, map[string]any{
				"match":    []any{map[string]any{"host": []string{d}}},
				"handle":   []any{map[string]any{"handler": "headers", "response": map[string]any{"set": siteHeaders()}}, map[string]any{"handler": "subroute", "routes": sub}},
				"terminal": true,
			})
			if dt.root != "" {
				errRoutes = append(errRoutes, map[string]any{
					"match": []any{map[string]any{"host": []string{d}}},
					"handle": []any{hideServer(),
						map[string]any{"handler": "headers", "response": map[string]any{"set": siteHeaders()}},
						map[string]any{"handler": "rewrite", "uri": dt.errURI},
						map[string]any{"handler": "file_server", "root": dt.root, "status_code": "{http.error.status_code}"}},
				})
			}
		}
		s := map[string]any{
			"listen":                  []string{l},
			"routes":                  routes,
			"tls_connection_policies": []any{map[string]any{}},
			"automatic_https":         map[string]any{"disable_redirects": true},
			"read_header_timeout":     "10s",
			"idle_timeout":            "60s",
			"max_header_bytes":        256 << 10, // XHTTP uplink data travels in cookies
			// No HTTP/3: UDP 443 belongs to Hysteria2 inbounds, and the sites need nothing beyond h2.
			"protocols": []string{"h1", "h2"},
		}
		if len(errRoutes) > 0 {
			s["errors"] = map[string]any{"routes": errRoutes}
		}
		if srv.proxy {
			// PROXY first, TLS after it. Only loopback may send the header (Xray on this host);
			// a connection without one is served as before.
			s["listener_wrappers"] = []any{
				map[string]any{"wrapper": "proxy_protocol", "timeout": "5s", "allow": []string{"127.0.0.1/32", "::1/128"}},
				map[string]any{"wrapper": "tls"},
			}
		}
		httpServers["https"+strconv.Itoa(i)] = s
	}

	// :80 answers ACME HTTP-01 challenges (every Caddy server does) and redirects to HTTPS.
	httpPort := spec.HTTPPort
	if httpPort < 1 || httpPort > 65535 {
		httpPort = 80
	}
	binds := []string{":" + strconv.Itoa(httpPort)}
	if len(spec.HTTPBinds) > 0 {
		binds = binds[:0]
		for _, b := range spec.HTTPBinds {
			addr := net.JoinHostPort(xrayconf.NormalizeBind(b), strconv.Itoa(httpPort))
			if !slices.Contains(binds, addr) {
				binds = append(binds, addr)
			}
		}
	}
	httpServers["http"] = map[string]any{
		"listen":              binds,
		"read_header_timeout": "10s",
		"idle_timeout":        "15s",
		"max_header_bytes":    16 << 10,
		"routes": []any{map[string]any{"handle": []any{hideServer(), map[string]any{
			"handler": "static_response", "status_code": 301,
			"headers": map[string]any{"Location": []string{"https://{http.request.host}{http.request.uri}"}},
		}}}},
		"automatic_https": map[string]any{"disable": true},
	}

	issuer := map[string]any{"module": "acme", "challenges": map[string]any{"tls-alpn": map[string]any{"disabled": true}}}
	if spec.Email != "" {
		issuer["email"] = spec.Email
	}
	if spec.Issuer == "internal" {
		issuer = map[string]any{"module": "internal"}
	}
	sort.Strings(domains)
	admin := spec.AdminAddr
	if admin == "" {
		admin = "127.0.0.1:2019"
	}
	cfg := map[string]any{
		"admin": map[string]any{"listen": admin},
		"apps": map[string]any{
			"http": map[string]any{"http_port": httpPort, "https_port": 443, "servers": httpServers},
			"tls": map[string]any{
				"certificates": map[string]any{"automate": domains},
				"automation":   map[string]any{"policies": []any{map[string]any{"subjects": domains, "issuers": []any{issuer}}}},
			},
		},
	}
	return json.Marshal(cfg)
}

func listenAddr(s Site) string {
	if s.LocalPort > 0 {
		return "127.0.0.1:" + strconv.Itoa(s.LocalPort)
	}
	port := s.Port
	if port == 0 {
		port = 443
	}
	return net.JoinHostPort(xrayconf.NormalizeBind(s.Bind), strconv.Itoa(port))
}

func hideServer() map[string]any {
	return map[string]any{"handler": "headers", "response": map[string]any{"deferred": true, "delete": []string{"Server", "Via"}}}
}

// siteHeaders are the headers a real site sends; security scanners check for them.
func siteHeaders() map[string]any {
	return map[string]any{
		"X-Content-Type-Options":       []string{"nosniff"},
		"X-Frame-Options":              []string{"SAMEORIGIN"},
		"Referrer-Policy":              []string{"strict-origin-when-cross-origin"},
		"Content-Security-Policy":      []string{"default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'self'"},
		"Permissions-Policy":           []string{"camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()"},
		"Cross-Origin-Opener-Policy":   []string{"same-origin"},
		"Cross-Origin-Resource-Policy": []string{"same-origin"},
	}
}

func validCaddyDecoy(s string) bool {
	if len(s) == 0 || len(s) > 63 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func checkCaddyUpstream(a string) error {
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" || strings.ContainsAny(a, " ;{}\"'\n\r") {
		return fmt.Errorf("upstream %q is not host:port", a)
	}
	if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("upstream %q: bad port", a)
	}
	return nil
}

type caddyDecoy struct {
	root   string
	errURI string
}

// siteRoutes renders the routes of one domain and returns the decoy used for its 404 page.
// Routes with a path prefix go first, so a catch-all decoy never shadows them.
func siteRoutes(rs []Route) ([]any, caddyDecoy, error) {
	rs = append([]Route(nil), rs...)
	// Like nginx: real routes before decoys, and the admin's own decoy before built-in ones, so a
	// merged site serves (and answers 404 with) the custom page.
	rank := func(r Route) int {
		switch {
		case r.PathPrefix != "":
			return 0
		case r.Kind != KindDecoy:
			return 1
		case r.DecoyPath != "":
			return 2
		}
		return 3
	}
	sort.SliceStable(rs, func(i, j int) bool { return rank(rs[i]) < rank(rs[j]) })
	var out []any
	var dt caddyDecoy
	for _, r := range rs {
		var handlers []any
		switch r.Kind {
		case KindDecoy:
			var cur caddyDecoy
			if r.DecoyPath != "" {
				cleaned, err := decoy.ValidateCustomPath(r.DecoyPath)
				if err != nil {
					return nil, caddyDecoy{}, fmt.Errorf("invalid decoy path %q: %w", r.DecoyPath, err)
				}
				if decoy.IsHTMLFile(cleaned) {
					uri := "/" + filepath.Base(cleaned)
					cur = caddyDecoy{root: filepath.Dir(cleaned), errURI: uri}
					handlers = []any{
						map[string]any{"handler": "rewrite", "uri": uri},
						map[string]any{"handler": "file_server", "root": cur.root},
					}
				} else {
					cur = caddyDecoy{root: cleaned, errURI: "/404.html"}
					handlers = []any{map[string]any{"handler": "file_server", "root": cur.root}}
				}
			} else {
				if !validCaddyDecoy(r.Decoy) {
					return nil, caddyDecoy{}, fmt.Errorf("invalid decoy site %q", r.Decoy)
				}
				cur = caddyDecoy{root: DecoyDirPlaceholder + "/" + r.Decoy, errURI: "/404.html"}
				handlers = []any{map[string]any{"handler": "file_server", "root": cur.root}}
			}

			if dt.root == "" {
				dt = cur
			}
		case KindProxy:
			if err := checkCaddyUpstream(r.Upstream); err != nil {
				return nil, caddyDecoy{}, err
			}
			handlers = []any{map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": r.Upstream}}}}
		case KindStream:
			if err := checkCaddyUpstream(r.Upstream); err != nil {
				return nil, caddyDecoy{}, err
			}
			handlers = []any{map[string]any{
				"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": r.Upstream}},
				"flush_interval": -1,
				"transport":      map[string]any{"protocol": "http", "versions": []string{"h2c", "2"}, "read_timeout": "1h", "write_timeout": "1h"},
			}}
		default:
			return nil, caddyDecoy{}, fmt.Errorf("unknown route kind %q", r.Kind)
		}
		route := map[string]any{"handle": handlers, "terminal": true}
		if r.PathPrefix != "" {
			route["match"] = []any{map[string]any{"path": []string{r.PathPrefix + "*"}}}
		}
		out = append(out, route)
	}
	return out, dt, nil
}
