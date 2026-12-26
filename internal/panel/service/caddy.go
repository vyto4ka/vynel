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
	spec.HTTPPort = s.webHTTPPort(ctx)

	var fronts []realityFront
	var xrayTCP []*xrayTCPListener
	var tlsCandidates []*xrayTCPListener
	byTag := map[string]*xrayconf.RenderedInbound{}
	for _, r := range inbounds {
		byTag[r.Tag] = r
		listen := normListen(str(r.Inbound["listen"]))
		port, _ := r.Inbound["port"].(int)
		if !slices.Contains(xrayconf.Transports(r.Inbound), "tcp") || xrayconf.IsUnixListenAddress(listen) {
			continue // Hysteria on UDP 443 does not compete with Caddy or Reality on TCP 443
		}
		tl := &xrayTCPListener{listen: listen, port: port, tag: r.Tag, inbound: r.Inbound}
		xrayTCP = append(xrayTCP, tl)
		ss, _ := r.Inbound["streamSettings"].(map[string]any)
		switch ss["security"] {
		case "reality":
			rs, _ := ss["realitySettings"].(map[string]any)
			f := realityFront{tag: r.Tag, listen: listen, port: port}
			if lp := xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)); lp > 0 {
				f.localPort = lp
				// Reality hands the client's address to our Caddy (PROXY v2), so subscriptions, the
				// panel and the firewall see who connects instead of 127.0.0.1.
				rs["xver"] = 2
			}
			fronts = append(fronts, f)
		case "tls":
			if !xrayconf.IsLoopbackHost(listen) && port > 0 {
				tlsCandidates = append(tlsCandidates, tl)
			}
		}
	}

	var sites []caddyconf.Site
	certDecoys := map[string]caddyconf.Route{}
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
			if dom := strings.ToLower(strings.TrimSpace(rule.Domain)); dom != "" {
				if _, ok := certDecoys[dom]; !ok {
					certDecoys[dom] = decoyRoute
				}
			}
			sites = append(sites, caddyconf.Site{Domain: rule.Domain, LocalPort: port,
				Routes: []caddyconf.Route{decoyRoute}})
		case xrayconf.RuleNginxTLS:
			r := byTag[rule.InboundTag]
			if r == nil {
				continue
			}
			bind := xrayconf.NormalizeBind(str(r.Values["LISTEN_IP"]))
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

	publicLoopbackConflicts := map[int]bool{}
	for _, site := range sites {
		if site.LocalPort == 0 && xrayconf.ListenAddressesOverlap(site.Bind, "127.0.0.1") {
			sp := site.Port
			if sp == 0 {
				sp = 443
			}
			publicLoopbackConflicts[sp] = true
		}
	}
	localPorts := map[int]bool{}
	for _, site := range sites {
		if site.LocalPort > 0 {
			localPorts[site.LocalPort] = true
		}
	}
	for _, f := range fronts {
		if f.localPort > 0 {
			localPorts[f.localPort] = true
		}
	}
	xrayPortOwner := func(listen string, port int, excludeTag string) (string, bool) {
		for _, x := range xrayTCP {
			if x.tag != excludeTag && x.port == port && xrayconf.ListenAddressesOverlap(x.listen, listen) {
				return x.tag, true
			}
		}
		return "", false
	}
	allocFreeLoopback := func(base int) int {
		p := 10000 + base
		if base == 8443 || p > 60000 {
			p = 18443
		}
		for {
			if _, busy := xrayPortOwner("127.0.0.1", p, ""); !busy && !localPorts[p] && !publicLoopbackConflicts[p] && p != spec.HTTPPort {
				localPorts[p] = true
				return p
			}
			p++
		}
	}
	// If a public site binds 0.0.0.0:<P> (for example sub.port = 8443) and a Reality fallback or
	// cert-only site was placed on 127.0.0.1:<P>, move the loopback target to a free port.
	relocatedFallback := map[int]int{}
	for i := range fronts {
		f := &fronts[i]
		if f.localPort > 0 && publicLoopbackConflicts[f.localPort] {
			oldLP := f.localPort
			newLP, ok := relocatedFallback[oldLP]
			if !ok {
				newLP = allocFreeLoopback(oldLP)
				relocatedFallback[oldLP] = newLP
			}
			f.localPort = newLP
			if r := byTag[f.tag]; r != nil {
				setRealityLocalTargetPort(r.Inbound, newLP)
			}
		}
	}
	for i := range sites {
		if sites[i].LocalPort > 0 {
			if newLP, ok := relocatedFallback[sites[i].LocalPort]; ok {
				sites[i].LocalPort = newLP
			} else if publicLoopbackConflicts[sites[i].LocalPort] {
				newLP := allocFreeLoopback(sites[i].LocalPort)
				relocatedFallback[sites[i].LocalPort] = newLP
				sites[i].LocalPort = newLP
			}
		}
	}
	for _, tc := range tlsCandidates {
		shared := false
		for _, site := range sites {
			if site.LocalPort > 0 {
				continue
			}
			sp := site.Port
			if sp == 0 {
				sp = 443
			}
			if sp == tc.port && xrayconf.ListenAddressesOverlap(tc.listen, site.Bind) {
				shared = true
				break
			}
		}
		if !shared {
			if _, busy := xrayPortOwner(tc.listen, tc.port, tc.tag); busy {
				shared = true
			}
		}
		if !shared {
			continue
		}
		httpPath, domains, ok := canOffloadXHTTPTLS(tc.inbound)
		if !ok {
			continue
		}
		origBind := xrayconf.NormalizeBind(tc.listen)
		origPort := tc.port
		internal := 10000 + origPort
		for {
			if _, busy := xrayPortOwner("127.0.0.1", internal, ""); !busy && !localPorts[internal] && !publicLoopbackConflicts[internal] && internal != spec.HTTPPort {
				break
			}
			internal++
		}
		localPorts[internal] = true
		tc.inbound["listen"] = "127.0.0.1"
		tc.inbound["port"] = internal
		ss, _ := tc.inbound["streamSettings"].(map[string]any)
		ss["security"] = "none"
		delete(ss, "tlsSettings")
		if sock, _ := ss["sockopt"].(map[string]any); sock != nil {
			delete(sock, "acceptProxyProtocol")
		}
		tc.listen = "127.0.0.1"
		tc.port = internal

		decoyRoute, hasDecoy := certDecoys[domains[0]]
		if !hasDecoy {
			dn, dp := nodeDecoyRule(tc.tag, "", "", n.DecoyPath, &problems)
			decoyRoute = caddyconf.Route{Kind: caddyconf.KindDecoy, Decoy: dn, DecoyPath: dp}
		}
		sites = append(sites, caddyconf.Site{
			Domain: domains[0], Bind: origBind, Port: origPort,
			Routes: []caddyconf.Route{
				{Kind: caddyconf.KindStream, Upstream: fmt.Sprintf("127.0.0.1:%d", internal), PathPrefix: httpPath},
				decoyRoute,
			},
		})
	}

	// Place public sites: behind a Reality front on the same (IP, port), or directly.
	for _, site := range sites {
		if site.LocalPort > 0 {
			if tag, ok := xrayPortOwner("127.0.0.1", site.LocalPort, ""); ok {
				ownerListen := "127.0.0.1"
				for _, x := range xrayTCP {
					if x.tag == tag && x.port == site.LocalPort {
						ownerListen = x.listen
						break
					}
				}
				if ownerListen == "0.0.0.0" {
					problems = append(problems, fmt.Sprintf("%s: Caddy needs 127.0.0.1:%d but inbound %s listens on all addresses there", site.Domain, site.LocalPort, tag))
				} else {
					problems = append(problems, fmt.Sprintf("%s: Caddy needs 127.0.0.1:%d but inbound %s listens there", site.Domain, site.LocalPort, tag))
				}
				continue
			}
			spec.Sites = append(spec.Sites, site)
			continue
		}
		port := site.Port
		if port == 0 {
			port = 443
		}
		var front *realityFront
		for i := range fronts {
			f := &fronts[i]
			if f.port == port && xrayconf.ListenAddressesOverlap(f.listen, site.Bind) {
				front = f
				break
			}
		}
		if front != nil {
			if front.localPort == 0 {
				problems = append(problems, fmt.Sprintf("%s: port %d is taken by Reality inbound %s whose target is not local, the site cannot hide behind it", site.Domain, port, front.tag))
				continue
			}
			site.LocalPort = front.localPort
			site.ProxyProtocol = true
			spec.Sites = append(spec.Sites, site)
			continue
		}
		bind := normListen(site.Bind)
		if tag, ok := xrayPortOwner(bind, port, ""); ok {
			problems = append(problems, fmt.Sprintf("%s: %s:%d is taken by inbound %s", site.Domain, bind, port, tag))
			continue
		}
		spec.Sites = append(spec.Sites, site)
	}
	// Caddy merges sites on the same listener and runs only the first matching route.
	type routeKey struct {
		domain, bind, path string
		port               int
	}
	proxyRoutes := map[routeKey]caddyconf.Route{}
	for i := range spec.Sites {
		site := &spec.Sites[i]
		bind, port := site.Bind, site.Port
		if site.LocalPort > 0 {
			bind, port = "127.0.0.1", site.LocalPort
		} else if port == 0 {
			port = 443
		}
		site.Routes = slices.DeleteFunc(site.Routes, func(route caddyconf.Route) bool {
			if route.Kind != caddyconf.KindStream && route.Kind != caddyconf.KindProxy {
				return false
			}
			key := routeKey{strings.ToLower(strings.TrimSpace(site.Domain)), xrayconf.NormalizeBind(bind), routePath(route.PathPrefix), port}
			if prev, dup := proxyRoutes[key]; dup {
				if prev.Kind != route.Kind || prev.Upstream != route.Upstream {
					problems = append(problems, fmt.Sprintf("%s: Caddy upstream %s shares port %d and path %q with %s", key.domain, route.Upstream, port, key.path, prev.Upstream))
				}
				return true
			}
			proxyRoutes[key] = route
			return false
		})
	}
	for _, x := range xrayTCP {
		if x.port == spec.HTTPPort && len(spec.Sites) > 0 {
			problems = append(problems, fmt.Sprintf("inbound %s listens on port %d which Caddy needs for certificates", x.tag, x.port))
		}
	}
	return spec, problems, nil
}

func (s *Service) webHTTPPort(ctx context.Context) int {
	value, _ := s.Setting(ctx, SettingCaddyHTTPPort, "80")
	port, _ := strconv.Atoi(value)
	if port < 1 || port > 65535 {
		return 80
	}
	return port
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
	domain = strings.ToLower(strings.TrimSpace(domain))
	webDomain, _ := s.Setting(ctx, SettingWebDomain, "")
	webDomain = strings.ToLower(strings.TrimSpace(webDomain))
	if domain == "" && webDomain == "" {
		return nil, nil, nil
	}
	bind, _ := s.Setting(ctx, SettingSubAddress, "")
	port, err := s.SubPort(ctx)
	if err != nil {
		return nil, nil, err
	}
	webPort, err := s.WebPort(ctx)
	if err != nil {
		return nil, nil, err
	}
	webBind, _ := s.Setting(ctx, SettingWebAddress, "")
	if webBind == "" {
		webBind = bind
	}
	bind, webBind = xrayconf.NormalizeBind(bind), xrayconf.NormalizeBind(webBind)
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
		listen := s.EffectiveWebListen(ctx)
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
		listen := s.EffectiveSubListen(ctx)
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
	ctx, err := s.liveProxyContext(ctx)
	if err != nil {
		return nil, err
	}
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
		if xrayconf.IsPublicListen(listen) {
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
