package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/decoy"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// Caddy settings.
const (
	SettingCaddyEmail     = "caddy.email"           // ACME account email
	SettingCaddyIssuer    = "caddy.issuer"          // acme (default) | internal (self-signed, tests)
	SettingCaddyHTTPPort  = "caddy.http_port"       // ACME HTTP-01 + redirects, default 80
	SettingCaddyAdminPort = "node.caddy_admin_port" // Caddy admin API on 127.0.0.1, default 2019
	SettingSubAddress     = "sub.address"           // IP the subscription site binds to; empty = all
	SettingCaddyEnabled   = "node.caddy_enabled"    // "false" = the node runs its own web server
)

// realityFront is a Reality inbound that can hide Caddy sites behind it (docs/INBOUNDS.md §2.3).
type realityFront struct {
	tag       string
	listen    string // "0.0.0.0" or an IP
	port      int
	localPort int // Reality target on 127.0.0.1, 0 = target is not local
}

// caddySpec builds the node's Caddy sites from its inbounds and, for the panel's own server,
// the subscription site. Sites that want a public (IP, port) taken by a Reality inbound are
// moved behind it: Reality passes everything that is not a VPN client to its local target.
func (s *Service) caddySpec(ctx context.Context, n *store.Node, inbounds []*xrayconf.RenderedInbound) (caddyconf.Spec, []string, error) {
	rules, problems := legacyRulesFromInbounds(inbounds)
	spec, specProbs, err := s.caddySpecWithRules(ctx, n, inbounds, rules)
	return spec, append(problems, specProbs...), err
}

func (s *Service) caddySpecWithRules(ctx context.Context, n *store.Node, inbounds []*xrayconf.RenderedInbound, rules []xrayconf.PortRule) (caddyconf.Spec, []string, error) {
	var problems []string
	enabled, err := s.nodeSetting(ctx, SettingCaddyEnabled, n.Code, "true")
	if err != nil {
		return caddyconf.Spec{}, nil, err
	}
	if enabled == "false" {
		return caddyconf.Spec{}, nil, nil
	}
	adminPort, err := s.nodeSetting(ctx, SettingCaddyAdminPort, n.Code, "2019")
	if err != nil {
		return caddyconf.Spec{}, nil, err
	}
	spec := caddyconf.Spec{AdminAddr: "127.0.0.1:" + adminPort}
	spec.Email, _ = s.Setting(ctx, SettingCaddyEmail, "")
	spec.Issuer, _ = s.Setting(ctx, SettingCaddyIssuer, "acme")
	if hp, _ := s.Setting(ctx, SettingCaddyHTTPPort, "80"); hp != "" {
		spec.HTTPPort, _ = strconv.Atoi(hp)
	}

	type listener struct{ ip, port string }
	var fronts []realityFront
	xrayListens := map[listener]string{}
	byTag := map[string]*xrayconf.RenderedInbound{}
	for _, r := range inbounds {
		byTag[r.Tag] = r
		listen, _ := r.Inbound["listen"].(string)
		if listen == "" {
			listen = "0.0.0.0"
		}
		port, _ := r.Inbound["port"].(int)
		if xrayconf.Transport(r.Inbound) == "udp" {
			continue // Hysteria on UDP 443 does not compete with Caddy or Reality on TCP 443
		}
		xrayListens[listener{listen, strconv.Itoa(port)}] = r.Tag
		ss, _ := r.Inbound["streamSettings"].(map[string]any)
		if ss["security"] == "reality" {
			rs, _ := ss["realitySettings"].(map[string]any)
			f := realityFront{tag: r.Tag, listen: listen, port: port}
			if lp := xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)); lp > 0 {
				f.localPort = lp
				// Reality hands the client's address to our Caddy (PROXY v2), so subscriptions, the
				// panel and the firewall see who connects instead of 127.0.0.1.
				rs["xver"] = 2
			}
			fronts = append(fronts, f)
		}
	}

	var sites []caddyconf.Site
	for _, rule := range rules {
		tagLabel := rule.InboundTag
		if tagLabel == "" {
			tagLabel = rule.Domain
		}
		dn, dp := nodeDecoyRule(tagLabel, rule.Decoy, rule.DecoyPath, n.DecoyPath, &problems)
		decoyRoute := caddyconf.Route{Kind: caddyconf.KindDecoy, Decoy: dn, DecoyPath: dp}
		switch rule.Kind {
		case xrayconf.RuleRealityFallback:
			var front *realityFront
			for i := range fronts {
				if fronts[i].tag == rule.InboundTag {
					front = &fronts[i]
				}
			}
			if front == nil || front.localPort == 0 {
				continue
			}
			dom := strings.TrimSpace(rule.Domain)
			if dom == "" {
				if r := byTag[rule.InboundTag]; r != nil {
					if ss, _ := r.Inbound["streamSettings"].(map[string]any); ss != nil {
						if rs, _ := ss["realitySettings"].(map[string]any); rs != nil {
							dom = firstString(rs["serverNames"])
						}
					}
				}
			}
			sites = append(sites, caddyconf.Site{Domain: dom, LocalPort: front.localPort, ProxyProtocol: true,
				Routes: []caddyconf.Route{decoyRoute}})
		case xrayconf.RuleCert:
			port := rule.LocalPort
			if port == 0 {
				port = 8443
			}
			sites = append(sites, caddyconf.Site{Domain: rule.Domain, LocalPort: port,
				Routes: []caddyconf.Route{decoyRoute}})
		case xrayconf.RuleNginxTLS:
			r := byTag[rule.InboundTag]
			if r == nil {
				continue
			}
			bind := str(r.Values["LISTEN_IP"])
			if bind == "0.0.0.0" {
				bind = ""
			}
			inPort, _ := r.Inbound["port"].(int)
			upstream := fmt.Sprintf("127.0.0.1:%d", inPort)
			pathPrefix := strings.TrimSpace(rule.Path)
			if pathPrefix == "" {
				pathPrefix = xrayconf.InboundHTTPPath(r.Inbound)
			}
			extPort := rule.Port
			if extPort == 0 {
				extPort = 443
			}
			sites = append(sites, caddyconf.Site{Domain: rule.Domain, Bind: bind, Port: extPort, Routes: []caddyconf.Route{
				{Kind: caddyconf.KindStream, Upstream: upstream, PathPrefix: pathPrefix},
				decoyRoute,
			}})
		}
	}

	if n.Local {
		panelSites, siteProblems, err := s.panelSites(ctx)
		if err != nil {
			return caddyconf.Spec{}, nil, err
		}
		problems = append(problems, siteProblems...)
		sites = withPanelSites(sites, panelSites, slices.Clone)
	}

	// Place public sites: behind a Reality front on the same (IP, port), or directly.
	for _, site := range sites {
		if site.LocalPort > 0 {
			if tag, ok := xrayListens[listener{"127.0.0.1", strconv.Itoa(site.LocalPort)}]; ok {
				problems = append(problems, fmt.Sprintf("%s: Caddy needs 127.0.0.1:%d but inbound %s listens there", site.Domain, site.LocalPort, tag))
				continue
			}
			if tag, ok := xrayListens[listener{"0.0.0.0", strconv.Itoa(site.LocalPort)}]; ok {
				problems = append(problems, fmt.Sprintf("%s: Caddy needs 127.0.0.1:%d but inbound %s listens on all addresses there", site.Domain, site.LocalPort, tag))
				continue
			}
			spec.Sites = append(spec.Sites, site)
			continue
		}
		var front *realityFront
		for i := range fronts {
			f := &fronts[i]
			if f.port == site.Port && (f.listen == "0.0.0.0" || site.Bind == "" || f.listen == site.Bind) {
				front = f
				break
			}
		}
		if front != nil {
			if front.localPort == 0 {
				problems = append(problems, fmt.Sprintf("%s: port %d is taken by Reality inbound %s whose target is not local, the site cannot hide behind it", site.Domain, site.Port, front.tag))
				continue
			}
			site.LocalPort = front.localPort
			site.ProxyProtocol = true
			spec.Sites = append(spec.Sites, site)
			continue
		}
		bind := site.Bind
		if bind == "" {
			bind = "0.0.0.0"
		}
		if tag, ok := xrayListens[listener{bind, strconv.Itoa(site.Port)}]; ok {
			problems = append(problems, fmt.Sprintf("%s: %s:%d is taken by inbound %s", site.Domain, bind, site.Port, tag))
			continue
		}
		spec.Sites = append(spec.Sites, site)
	}
	for l, tag := range xrayListens {
		if spec.HTTPPort != 0 && l.port == strconv.Itoa(spec.HTTPPort) && len(spec.Sites) > 0 {
			problems = append(problems, fmt.Sprintf("inbound %s listens on port %s which Caddy needs for certificates", tag, l.port))
		}
	}
	return spec, problems, nil
}

// nodeSetting reads key.CODE, falling back to key, then def.
func (s *Service) nodeSetting(ctx context.Context, key, code, def string) (string, error) {
	v, err := s.Setting(ctx, key+"."+code, "")
	if err != nil || v != "" {
		return v, err
	}
	return s.Setting(ctx, key, def)
}

// panelSites are the sites of the panel's own server: the subscription domain with the web
// panel under its secret path, or the web panel on its own domain (web.domain), port
// (web.port) or IP (web.address), each with its own decoy (docs/STEALTH.md §1).
// Alongside the sites it returns problems: a root subscription prefix can conflict with the
// panel's session paths, which need the whole domain for themselves.
func (s *Service) panelSites(ctx context.Context) ([]caddyconf.Site, []string, error) {
	domain, err := s.Setting(ctx, SettingSubDomain, "")
	if err != nil {
		return nil, nil, err
	}
	webDomain, _ := s.Setting(ctx, SettingWebDomain, "")
	webDomain = strings.ToLower(strings.TrimSpace(webDomain))
	if domain == "" && webDomain == "" {
		return nil, nil, nil
	}
	bind, _ := s.Setting(ctx, SettingSubAddress, "")
	portStr, _ := s.Setting(ctx, SettingSubPort, "443")
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, nil, invalid("sub.port %q is not a number", portStr)
	}
	webPort, err := strconv.Atoi(s.webPort(ctx))
	if err != nil || webPort <= 0 || webPort > 65535 {
		return nil, nil, invalid("web.port %q is not a port", s.webPort(ctx))
	}
	webBind, _ := s.Setting(ctx, SettingWebAddress, "")
	if webBind == "" {
		webBind = bind
	}
	d, _ := s.Setting(ctx, SettingSubDecoy, "docs")
	dp := s.EffectiveSubDecoyPath(ctx)
	decoyRoute := caddyconf.Route{Kind: caddyconf.KindDecoy, Decoy: decoyName(d), DecoyPath: dp}
	wd, _ := s.Setting(ctx, SettingWebDecoy, "")
	wdp := s.EffectiveWebDecoyPath(ctx)
	webDecoyRoute := decoyRoute
	if wdp != "" {
		webDecoyRoute.DecoyPath = wdp
	} else if wd != "" {
		webDecoyRoute.Decoy = decoyName(wd)
		webDecoyRoute.DecoyPath = ""
	}
	var webRoute *caddyconf.Route
	if path, _ := s.WebPath(ctx); path != "" {
		listen, _ := s.Setting(ctx, SettingWebListen, DefaultWebListen)
		webRoute = &caddyconf.Route{Kind: caddyconf.KindProxy, Upstream: listen, PathPrefix: path}
		if s.SessionPaths(ctx) {
			// Every login link opens its own random path: the panel gets the whole domain and
			// shows the decoy itself for paths it does not know. The decoy route stays for the
			// error pages (the panel restarting), behind the panel's catch-all.
			webRoute.PathPrefix = ""
		}
	}
	if webDomain == "" {
		webDomain = domain
	}
	// The panel shares the subscription site only when domain, IP and port are all the same.
	shared := webDomain == domain && webPort == port && webBind == bind
	var problems []string
	var sites []caddyconf.Site
	if domain != "" {
		prefix := s.SubPrefix(ctx)
		listen, _ := s.Setting(ctx, SettingSubListen, DefaultSubListen)
		subRoute := caddyconf.Route{Kind: caddyconf.KindProxy, Upstream: listen, PathPrefix: prefix, InterceptErrors: true}
		routes := []caddyconf.Route{subRoute}
		if webRoute != nil && shared {
			if prefix == "/" {
				if webRoute.PathPrefix == "" {
					// Session paths give the panel the whole domain, which root subscription
					// links need too: nothing is left to route them by.
					problems = append(problems, fmt.Sprintf("%s: subscription links at the domain root conflict with session paths (the panel needs the whole domain)", domain))
				} else {
					// The subscription route matches every path at the root: the panel's route
					// goes first, like a longer nginx location winning over "location /".
					routes = []caddyconf.Route{*webRoute, subRoute}
				}
			} else {
				routes = append(routes, *webRoute)
			}
		}
		site := caddyconf.Site{Domain: domain, Bind: bind, Port: port, Routes: append(routes, decoyRoute)}
		sites = append(sites, site)
	}
	if webRoute != nil && !shared {
		sites = append(sites, caddyconf.Site{Domain: webDomain, Bind: webBind, Port: webPort, Routes: []caddyconf.Route{*webRoute, webDecoyRoute}})
	}
	return sites, problems, nil
}

// withPanelSites adds the panel's sites to a node's. A site where the panel takes the whole
// domain (session paths) goes first: on a domain it shares with a self-steal site (one domain
// for everything), the first catch-all wins, and it must be the panel's, not the decoy's.
func withPanelSites[S any](sites []S, panel []caddyconf.Site, conv func([]caddyconf.Site) []S) []S {
	var first, last []caddyconf.Site
	for _, p := range panel {
		if slices.ContainsFunc(p.Routes, func(r caddyconf.Route) bool { return r.Kind == caddyconf.KindProxy && r.PathPrefix == "" }) {
			first = append(first, p)
		} else {
			last = append(last, p)
		}
	}
	return append(append(conv(first), sites...), conv(last)...)
}

// PanelCaddyConfig is the Caddy config for a panel server without a local node.
func (s *Service) PanelCaddyConfig(ctx context.Context) ([]byte, error) {
	spec, _, err := s.caddySpec(ctx, &store.Node{Code: "PANEL", Local: true}, nil)
	if err != nil {
		return nil, err
	}
	return caddyconf.Build(spec)
}

// nodeDecoyRule resolves the decoy site name and optional custom filesystem path for a port rule.
func nodeDecoyRule(tag, ruleDecoy, ruleDecoyPath, nodePath string, problems *[]string) (name, path string) {
	name = decoyName(ruleDecoy)
	if raw := strings.TrimSpace(ruleDecoyPath); raw != "" {
		p, err := decoy.ValidateCustomPath(raw)
		if err == nil {
			return name, p
		}
		*problems = append(*problems, fmt.Sprintf("%s: decoy_path: %v", tag, err))
	}
	if raw := strings.TrimSpace(nodePath); raw != "" {
		p, err := decoy.ValidateCustomPath(raw)
		if err == nil {
			return name, p
		}
		*problems = append(*problems, fmt.Sprintf("%s: node decoy_path: %v", tag, err))
	}
	return name, ""
}

// legacyRulesFromInbounds converts legacy YAML Template.Web() definitions on rendered inbounds
// into exact PortRule items so both legacy fixtures and migrated node_configs run through one pipeline.
func legacyRulesFromInbounds(inbounds []*xrayconf.RenderedInbound) ([]xrayconf.PortRule, []string) {
	var rules []xrayconf.PortRule
	var problems []string
	for _, r := range inbounds {
		listen, _ := r.Inbound["listen"].(string)
		if !xrayconf.IsLoopbackHost(listen) {
			rules = append(rules, xrayconf.PortRule{Kind: xrayconf.RuleDirect, InboundTag: r.Tag})
		}
		if r.Template == nil || r.Template.Web() == nil {
			continue
		}
		vals := copyMap(r.Values)
		vals["INBOUND_PORT"], _ = r.Inbound["port"].(int)
		cm, err := xrayconf.ExpandTree(r.Template.Web(), vals)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: nginx: %v", r.Tag, err))
			continue
		}
		var names []string
		for _, x := range anyList(cm["server_names"]) {
			if v := str(x); v != "" {
				names = append(names, v)
			}
		}
		decoySite := str(cm["decoy"])
		decoyPath := str(cm["decoy_path"])
		serverSnip := str(cm["server"])
		switch str(cm["role"]) {
		case "selfsteal":
			rules = append(rules, xrayconf.PortRule{
				Kind:          xrayconf.RuleRealityFallback,
				InboundTag:    r.Tag,
				Domain:        str(cm["domain"]),
				ExtraDomains:  names,
				Decoy:         decoySite,
				DecoyPath:     decoyPath,
				ServerSnippet: serverSnip,
			})
		case "certificate":
			lp, _ := strconv.Atoi(str(cm["local_port"]))
			rules = append(rules, xrayconf.PortRule{
				Kind:          xrayconf.RuleCert,
				InboundTag:    r.Tag,
				Domain:        str(cm["domain"]),
				ExtraDomains:  names,
				LocalPort:     lp,
				Decoy:         decoySite,
				DecoyPath:     decoyPath,
				ServerSnippet: serverSnip,
			})
		case "reverse_proxy_xhttp":
			rules = append(rules, xrayconf.PortRule{
				Kind:            xrayconf.RuleNginxTLS,
				InboundTag:      r.Tag,
				Port:            443,
				Domain:          str(cm["domain"]),
				ExtraDomains:    names,
				Path:            str(cm["path"]),
				Decoy:           decoySite,
				DecoyPath:       decoyPath,
				ServerSnippet:   serverSnip,
				LocationSnippet: str(cm["location"]),
			})
		}
	}
	return rules, problems
}

func decoyName(n string) string {
	if decoy.Valid(n) {
		return n
	}
	return decoy.Names()[0]
}
