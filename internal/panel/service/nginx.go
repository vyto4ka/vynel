package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// CapNginx is the agent capability to run the nginx config (Snapshot.nginx_config).
const CapNginx = "nginx"

// nginxFront is a Reality or TLS inbound that can sit behind nginx's SNI router.
type nginxFront struct {
	realityFront
	inbound map[string]any
	names   []string
	routed  bool // public sites or another front share its (IP, port): nginx routes by SNI in front of it
	isTLS   bool // security:"tls" TCP inbound (no fallback target of its own)
	tcp     *xrayTCPListener
}

type xrayTCPListener struct {
	listen  string // normalized: "" -> "0.0.0.0"
	port    int
	tag     string
	inbound map[string]any
}

func normListen(s string) string {
	s = xrayconf.NormalizeBind(s)
	if s == "" {
		return "0.0.0.0"
	}
	return s
}

// extractTLSDomains collects the SNI/certificate domain names of a security:"tls" inbound.
// allVynelCerts is true only when every configured certificate uses vynel:cert:<domain>
// (meaning nginx's certificate manager holds the exact same Let's Encrypt certificate).
func extractTLSDomains(in map[string]any) (domains []string, allVynelCerts bool) {
	ss, _ := in["streamSettings"].(map[string]any)
	if ss == nil || ss["security"] != "tls" {
		return nil, false
	}
	addDomain := func(d string) {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" || strings.HasPrefix(d, "$") {
			return
		}
		if !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	vynelCertCount := 0
	customCert := false
	if ts, _ := ss["tlsSettings"].(map[string]any); ts != nil {
		for _, raw := range anyList(ts["certificates"]) {
			cm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			cf, _ := cm["certificateFile"].(string)
			cf = strings.TrimSpace(cf)
			if strings.HasPrefix(cf, "vynel:cert:") {
				addDomain(strings.TrimPrefix(cf, "vynel:cert:"))
				vynelCertCount++
			} else if cf != "" {
				customCert = true
			}
		}
		if sn, _ := ts["serverName"].(string); sn != "" {
			addDomain(sn)
		}
	}
	for _, key := range []string{"xhttpSettings", "splithttpSettings", "wsSettings", "httpupgradeSettings"} {
		if m, _ := ss[key].(map[string]any); m != nil {
			if h, _ := m["host"].(string); h != "" {
				addDomain(h)
			}
		}
	}
	return domains, vynelCertCount > 0 && !customCert
}

// canOffloadXHTTPTLS reports whether a security:"tls" XHTTP inbound can terminate TLS in nginx/Caddy
// and run plain HTTP on loopback (needed when sharing port 443 with the panel or Reality on the same domain).
func canOffloadXHTTPTLS(in map[string]any) (httpPath string, domains []string, ok bool) {
	ss, _ := in["streamSettings"].(map[string]any)
	if ss == nil || ss["security"] != "tls" {
		return "", nil, false
	}
	netw, _ := ss["network"].(string)
	if netw != "xhttp" && netw != "splithttp" {
		return "", nil, false
	}
	httpPath = xrayconf.InboundHTTPPath(in)
	if httpPath == "" || httpPath == "/" {
		return "", nil, false
	}
	domains, allVynel := extractTLSDomains(in)
	if len(domains) == 0 || !allVynel {
		return "", nil, false
	}
	return httpPath, domains, true
}

func siteNamesOverlap(site nginxconf.Site, names []string) bool {
	for _, sn := range append([]string{site.Domain}, site.Names...) {
		if slices.ContainsFunc(names, func(r string) bool { return strings.EqualFold(r, sn) }) {
			return true
		}
	}
	return false
}

// covers reports whether every name a site answers on is one of the Reality inbound's names.
func (f *nginxFront) covers(site nginxconf.Site) bool {
	if f.isTLS || site.Default {
		return false // plain TLS has no fallback to nginx; a default site needs all unknown names too
	}
	for _, n := range append([]string{site.Domain}, site.Names...) {
		if !slices.ContainsFunc(f.names, func(r string) bool { return strings.EqualFold(r, n) }) {
			return false
		}
	}
	return true
}

// nginxSpec builds the node's nginx config from its inbounds and, for the panel's own server,
// the panel's sites (docs/INBOUNDS.md §2.3). Sites on loopback are Reality targets. A public
// site whose (IP, port) a Reality inbound holds does not hide behind Reality as it did with
// Caddy: nginx takes the port and routes by SNI — Reality's names go to Xray, now on loopback,
// anything else (other names, no SNI) to nginx's HTTPS listener, which is Reality's target too.
// The rendered Reality/TLS inbounds are changed in place (listen, port, PROXY/TLS offload), so
// call this before building the Xray config.
func (s *Service) nginxSpec(ctx context.Context, n *store.Node, inbounds []*xrayconf.RenderedInbound) (nginxconf.Spec, []string, error) {
	rules, problems := legacyRulesFromInbounds(inbounds)
	spec, specProbs, err := s.nginxSpecWithRules(ctx, n, inbounds, rules)
	return spec, append(problems, specProbs...), err
}

func (s *Service) nginxSpecWithRules(ctx context.Context, n *store.Node, inbounds []*xrayconf.RenderedInbound, rules []xrayconf.PortRule) (nginxconf.Spec, []string, error) {
	var problems []string
	enabled, err := s.nodeSetting(ctx, SettingCaddyEnabled, n.Code, "true")
	if err != nil || enabled == "false" {
		return nginxconf.Spec{}, nil, err
	}
	spec := nginxconf.Spec{}
	spec.Email, _ = s.Setting(ctx, SettingCaddyEmail, "")
	spec.Issuer, _ = s.Setting(ctx, SettingCaddyIssuer, "acme")
	spec.HTTPPort = s.webHTTPPort(ctx)

	var fronts []*nginxFront
	var xrayTCP []*xrayTCPListener
	var tlsCandidates []*xrayTCPListener
	byTag := map[string]*xrayconf.RenderedInbound{}
	for _, r := range inbounds {
		byTag[r.Tag] = r
		listen := normListen(str(r.Inbound["listen"]))
		port, _ := r.Inbound["port"].(int)
		if !slices.Contains(xrayconf.Transports(r.Inbound), "tcp") || xrayconf.IsUnixListenAddress(listen) {
			continue // Hysteria on UDP 443 does not compete with nginx or Reality on TCP 443
		}
		tl := &xrayTCPListener{listen: listen, port: port, tag: r.Tag, inbound: r.Inbound}
		xrayTCP = append(xrayTCP, tl)
		ss, _ := r.Inbound["streamSettings"].(map[string]any)
		switch ss["security"] {
		case "reality":
			rs, _ := ss["realitySettings"].(map[string]any)
			f := &nginxFront{realityFront: realityFront{tag: r.Tag, listen: listen, port: port}, inbound: r.Inbound, tcp: tl}
			for _, sn := range anyList(rs["serverNames"]) {
				if v, ok := sn.(string); ok && v != "" {
					f.names = append(f.names, v)
				}
			}
			if lp := xrayconf.LocalTargetPort(xrayconf.RealityTarget(rs)); lp > 0 {
				f.localPort = lp
				// Reality hands the client's address to nginx (PROXY v2).
				rs["xver"] = 2
			}
			fronts = append(fronts, f)
		case "tls":
			if !xrayconf.IsLoopbackHost(listen) && port > 0 {
				tlsCandidates = append(tlsCandidates, tl)
			}
		}
	}
	frontOf := func(tag string) *nginxFront {
		for _, f := range fronts {
			if f.tag == tag {
				return f
			}
		}
		return nil
	}

	var sites []nginxconf.Site
	certDecoys := map[string]nginxconf.Route{}
	for _, rule := range rules {
		tagLabel := rule.InboundTag
		if tagLabel == "" {
			tagLabel = rule.Domain
		}
		dn, dp := nodeDecoyRule(tagLabel, rule.Decoy, rule.DecoyPath, n.DecoyPath, &problems)
		decoyRoute := nginxconf.Route{Kind: nginxconf.KindDecoy, Decoy: dn, DecoyPath: dp}
		switch rule.Kind {
		case xrayconf.RuleRealityFallback:
			front := frontOf(rule.InboundTag)
			if front == nil || front.localPort == 0 {
				continue // e.g. Reality points at an external site
			}
			dom := strings.TrimSpace(rule.Domain)
			if dom == "" && len(front.names) > 0 {
				dom = front.names[0]
			}
			sites = append(sites, nginxconf.Site{
				Domain: dom, Names: rule.ExtraDomains, LocalPort: front.localPort, ProxyProtocol: true,
				Server: rule.ServerSnippet, Routes: []nginxconf.Route{decoyRoute},
			})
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
			sites = append(sites, nginxconf.Site{
				Domain: rule.Domain, Names: rule.ExtraDomains, LocalPort: port,
				Server: rule.ServerSnippet, Routes: []nginxconf.Route{decoyRoute},
			})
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
			route := nginxconf.Route{Kind: nginxconf.KindStream, Upstream: upstream, PathPrefix: pathPrefix}
			if loc := strings.TrimSpace(rule.LocationSnippet); loc != "" {
				route = nginxconf.Route{Kind: nginxconf.KindRaw, Raw: loc, PathPrefix: pathPrefix}
			}
			// A CDN origin answers any name and connections without SNI: CDNs may come with
			// their own domain in SNI and Host, or with none.
			sites = append(sites, nginxconf.Site{
				Domain: rule.Domain, Names: rule.ExtraDomains, Bind: bind, Port: extPort, Default: true,
				Server: rule.ServerSnippet, Routes: []nginxconf.Route{route, decoyRoute},
			})
		}
	}
	if n.Local {
		ps, siteProblems, err := s.panelSites(ctx)
		if err != nil {
			return nginxconf.Spec{}, nil, err
		}
		problems = append(problems, siteProblems...)
		sites = withPanelSites(sites, ps, nginxSites)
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
	allocLoopback := func(basePort int) int {
		internal := 10000 + basePort
		if internal > 60000 {
			internal = 18443
		}
		for {
			if _, busy := xrayPortOwner("127.0.0.1", internal, ""); !busy && !localPorts[internal] && !publicLoopbackConflicts[internal] && internal != spec.HTTPPort {
				return internal
			}
			internal++
		}
	}
	allocFallbackPort := func(base int) int {
		p := 18443
		if base != 8443 && 10000+base <= 60000 {
			p = 10000 + base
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
	// cert-only site was placed on 127.0.0.1:<P>, move the local fallback port so nginx can bind both.
	relocatedFallback := map[int]int{}
	for _, f := range fronts {
		if f.localPort > 0 && publicLoopbackConflicts[f.localPort] {
			oldLP := f.localPort
			newLP, ok := relocatedFallback[oldLP]
			if !ok {
				newLP = allocFallbackPort(oldLP)
				relocatedFallback[oldLP] = newLP
			}
			f.localPort = newLP
			setRealityLocalTargetPort(f.inbound, newLP)
		}
	}
	for i := range sites {
		if sites[i].LocalPort > 0 {
			if newLP, ok := relocatedFallback[sites[i].LocalPort]; ok {
				sites[i].LocalPort = newLP
			} else if publicLoopbackConflicts[sites[i].LocalPort] {
				newLP := allocFallbackPort(sites[i].LocalPort)
				relocatedFallback[sites[i].LocalPort] = newLP
				sites[i].LocalPort = newLP
			}
		}
	}
	httpsDefaults := map[string]int{}
	defaultHTTPSPort := func(bind string, port int) int {
		b := normListen(bind)
		for _, f := range fronts {
			if !f.isTLS && f.port == port && xrayconf.ListenAddressesOverlap(f.listen, b) && f.localPort > 0 {
				return f.localPort
			}
		}
		k := b + "\x00" + strconv.Itoa(port)
		if p, ok := httpsDefaults[k]; ok {
			return p
		}
		if _, busy := xrayPortOwner("127.0.0.1", 8443, ""); len(httpsDefaults) == 0 && !busy && !localPorts[8443] && !publicLoopbackConflicts[8443] && spec.HTTPPort != 8443 {
			localPorts[8443] = true
			httpsDefaults[k] = 8443
			return 8443
		}
		p := 18443
		for {
			if _, busy := xrayPortOwner("127.0.0.1", p, ""); !busy && !localPorts[p] && !publicLoopbackConflicts[p] && p != spec.HTTPPort {
				localPorts[p] = true
				httpsDefaults[k] = p
				return p
			}
			p++
		}
	}

	// Public TLS TCP inbounds (such as vless-xhttp-tls) sharing an (IP, port) with a public nginx
	// site (e.g. the local panel/subscriptions) or another TCP inbound cannot hold :443 alone:
	//   - Pass 1: XHTTP with a non-root path and vynel:cert:<domain> terminates TLS in nginx
	//     (KindStream) and runs plain HTTP on loopback, so it works on the exact same domain as
	//     the panel and/or Reality fallback;
	//   - Pass 2: any other TLS TCP inbound with its own distinct domain joins nginx's stream SNI
	//     router (checked after Pass 1 so offloaded sites are already in sites).
	isPortShared := func(tc *xrayTCPListener) bool {
		for _, site := range sites {
			if site.LocalPort > 0 {
				continue
			}
			sp := site.Port
			if sp == 0 {
				sp = 443
			}
			if sp == tc.port && xrayconf.ListenAddressesOverlap(tc.listen, site.Bind) {
				return true
			}
		}
		_, busy := xrayPortOwner(tc.listen, tc.port, tc.tag)
		return busy
	}
	offloadedPaths := map[nginxRouteKey]string{}
	var remainingTLS []*xrayTCPListener
	for _, tc := range tlsCandidates {
		if !isPortShared(tc) {
			continue
		}
		if httpPath, domains, ok := canOffloadXHTTPTLS(tc.inbound); ok {
			origBind := xrayconf.NormalizeBind(tc.listen)
			origPort := tc.port
			internal := allocLoopback(origPort)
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

			// XHTTP treats trailing slashes as equivalent and may answer on multiple names.
			key := nginxRouteKey{bind: origBind, port: origPort, path: routePath(httpPath)}
			duplicate := false
			for _, dom := range domains {
				key.domain = dom
				if prev, dup := offloadedPaths[key]; dup {
					problems = append(problems, fmt.Sprintf("%s shares port %d, domain %s and path %s with %s: use different paths, domains or ports", tc.tag, origPort, dom, httpPath, prev))
					duplicate = true
				}
			}
			if duplicate {
				continue
			}
			for _, dom := range domains {
				key.domain = dom
				offloadedPaths[key] = tc.tag
			}
			decoyRoute, hasDecoy := certDecoys[domains[0]]
			if !hasDecoy {
				dn, dp := nodeDecoyRule(tc.tag, "", "", n.DecoyPath, &problems)
				decoyRoute = nginxconf.Route{Kind: nginxconf.KindDecoy, Decoy: dn, DecoyPath: dp}
			}
			sites = append(sites, nginxconf.Site{
				Domain: domains[0],
				Names:  domains[1:],
				Bind:   origBind,
				Port:   origPort,
				Routes: []nginxconf.Route{
					{Kind: nginxconf.KindStream, Upstream: fmt.Sprintf("127.0.0.1:%d", internal), PathPrefix: httpPath},
					decoyRoute,
				},
			})
			continue
		}
		remainingTLS = append(remainingTLS, tc)
	}
	for _, tc := range remainingTLS {
		if !isPortShared(tc) {
			continue
		}
		domains, _ := extractTLSDomains(tc.inbound)
		if len(domains) == 0 {
			continue
		}
		overlapsPublicSite := false
		for _, site := range sites {
			if site.LocalPort > 0 {
				continue
			}
			sp := site.Port
			if sp == 0 {
				sp = 443
			}
			if sp == tc.port && xrayconf.ListenAddressesOverlap(tc.listen, site.Bind) && siteNamesOverlap(site, domains) {
				overlapsPublicSite = true
				break
			}
		}
		if overlapsPublicSite {
			continue // same SNI as a public site and not path-offloadable: site placement below reports the conflict
		}
		fronts = append(fronts, &nginxFront{
			realityFront: realityFront{tag: tc.tag, listen: tc.listen, port: tc.port},
			inbound:      tc.inbound,
			names:        domains,
			routed:       true,
			isTLS:        true,
			tcp:          tc,
		})
	}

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
					problems = append(problems, fmt.Sprintf("%s: nginx needs 127.0.0.1:%d but inbound %s listens on all addresses there", site.Domain, site.LocalPort, tag))
				} else {
					problems = append(problems, fmt.Sprintf("%s: nginx needs 127.0.0.1:%d but inbound %s listens there", site.Domain, site.LocalPort, tag))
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
		var front *nginxFront
		matchingFronts := 0
		for _, f := range fronts {
			if f.port == port && xrayconf.ListenAddressesOverlap(f.listen, site.Bind) {
				matchingFronts++
				if front == nil || (front.isTLS && !f.isTLS) {
					front = f
				}
			}
		}
		if front != nil && !front.isTLS && matchingFronts == 1 && front.localPort != 0 && front.covers(site) {
			// Every name of the site is a Reality name: Xray hands such connections to its
			// target anyway, so the site joins the target and Reality keeps the port to itself.
			site.Bind, site.Port, site.LocalPort, site.ProxyProtocol = "", 0, front.localPort, true
			spec.Sites = append(spec.Sites, site)
			continue
		}
		if front != nil {
			if !front.isTLS && front.localPort == 0 {
				problems = append(problems, fmt.Sprintf("%s: port %d is taken by Reality inbound %s whose target is not local, the site cannot share it", site.Domain, port, front.tag))
				continue
			}
			lp := front.localPort
			if lp == 0 {
				lp = defaultHTTPSPort(front.listen, port)
			}
			front.routed = true
			site.Bind, site.Port, site.LocalPort, site.ProxyProtocol = "", 0, lp, true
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

	// Multiple fronts sharing one (IP, port) cannot all bind it: nginx takes the port and the
	// SNI router splits them by their server names (e.g. Reality raw and Reality XHTTP, or
	// Reality and a TLS inbound on another domain). Every front of a shared port moves.
	byListener := map[string][]*nginxFront{}
	for _, f := range fronts {
		k := f.listen + "\x00" + strconv.Itoa(f.port)
		byListener[k] = append(byListener[k], f)
	}
	for _, group := range byListener {
		anyRouted := len(group) >= 2
		for _, f := range group {
			if f.routed {
				anyRouted = true
			}
		}
		if !anyRouted {
			continue
		}
		sniOwner := map[string]string{}
		for _, f := range group {
			if !f.isTLS && f.localPort == 0 {
				problems = append(problems, fmt.Sprintf("%s shares port %d with Reality inbound %s but its target is not local, the SNI router needs a local target", f.tag, f.port, group[0].tag))
				continue
			}
			f.routed = true
			for _, name := range f.names {
				n := strings.ToLower(strings.TrimSpace(name))
				if n == "" {
					continue
				}
				if prev, dup := sniOwner[n]; dup && prev != f.tag {
					problems = append(problems, fmt.Sprintf("%s shares port %d and SNI %s with %s: use different domains or ports so the SNI router can tell them apart", f.tag, f.port, n, prev))
				} else {
					sniOwner[n] = f.tag
				}
			}
		}
	}

	// SNI routers: routed inbounds move to loopback ports and read the PROXY header nginx sends;
	// their public (IP, port) becomes nginx's. Fronts of one (IP, port) share a single router,
	// each with its own loopback backend.
	routers := map[string]*nginxconf.Stream{}
	var routerKeys []string
	routedDefaultPorts := map[int]bool{}
	for _, f := range fronts {
		if !f.routed {
			continue
		}
		internal := allocLoopback(f.port)
		bind := xrayconf.NormalizeBind(f.listen)
		key := bind + "\x00" + strconv.Itoa(f.port)
		st := routers[key]
		if st == nil {
			dp := defaultHTTPSPort(f.listen, f.port)
			routedDefaultPorts[dp] = true
			st = &nginxconf.Stream{Bind: bind, Port: f.port, Default: "127.0.0.1:" + strconv.Itoa(dp)}
			routers[key] = st
			routerKeys = append(routerKeys, key)
		}
		st.Backends = append(st.Backends, nginxconf.Backend{Names: f.names, Addr: "127.0.0.1:" + strconv.Itoa(internal)})
		f.inbound["listen"] = "127.0.0.1"
		f.inbound["port"] = internal
		if f.tcp != nil {
			f.tcp.listen = "127.0.0.1"
			f.tcp.port = internal
		}
		ss, _ := f.inbound["streamSettings"].(map[string]any)
		sock, _ := ss["sockopt"].(map[string]any)
		if sock == nil {
			sock = map[string]any{}
			ss["sockopt"] = sock
		}
		sock["acceptProxyProtocol"] = true
	}
	if len(routedDefaultPorts) > 0 {
		for i := range spec.Sites {
			if routedDefaultPorts[spec.Sites[i].LocalPort] {
				spec.Sites[i].ProxyProtocol = true
			}
		}
	}
	for _, key := range routerKeys {
		spec.Streams = append(spec.Streams, *routers[key])
	}
	for _, st := range spec.Streams {
		bind := normListen(st.Bind)
		if tag, ok := xrayPortOwner(bind, st.Port, ""); ok {
			problems = append(problems, fmt.Sprintf("nginx SNI router: %s:%d is taken by inbound %s", bind, st.Port, tag))
		}
	}
	for _, x := range xrayTCP {
		if x.port == spec.HTTPPort && (len(spec.Sites) > 0 || len(spec.Streams) > 0) {
			problems = append(problems, fmt.Sprintf("inbound %s listens on port %d which nginx needs for certificates", x.tag, x.port))
		}
	}
	problems = append(problems, dropDuplicateNginxRoutes(spec.Sites)...)
	return spec, problems, nil
}

type nginxRouteKey struct {
	bind, domain string
	port         int
	path         string
}

func routePath(path string) string {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/"
	}
	return path
}

// Match nginxconf.Build's site and route order on the final HTTPS listeners.
func dropDuplicateNginxRoutes(sites []nginxconf.Site) []string {
	var problems []string
	seen := map[nginxRouteKey]bool{}
	for i := range sites {
		site := &sites[i]
		bind, port := site.Bind, site.Port
		if site.LocalPort > 0 {
			bind, port = "127.0.0.1", site.LocalPort
		} else if port == 0 {
			port = 443
		}
		key := nginxRouteKey{bind: xrayconf.NormalizeBind(bind), domain: strings.ToLower(strings.TrimSpace(site.Domain)), port: port}
		routes := site.Routes[:0]
		for _, route := range site.Routes {
			if route.Kind != nginxconf.KindDecoy {
				key.path = routePath(route.PathPrefix)
				if seen[key] {
					problems = append(problems, fmt.Sprintf("%s shares port %d and path %s with another nginx route", key.domain, port, key.path))
					continue
				}
				seen[key] = true
			}
			routes = append(routes, route)
		}
		site.Routes = routes
	}
	return problems
}

// nginxSites converts the panel's sites (shared with the Caddy layout) to nginx sites.
func nginxSites(in []caddyconf.Site) []nginxconf.Site {
	out := make([]nginxconf.Site, 0, len(in))
	for _, s := range in {
		ns := nginxconf.Site{Domain: s.Domain, Bind: s.Bind, Port: s.Port, LocalPort: s.LocalPort, ProxyProtocol: s.ProxyProtocol}
		for _, r := range s.Routes {
			ns.Routes = append(ns.Routes, nginxconf.Route{Kind: r.Kind, PathPrefix: r.PathPrefix, Decoy: r.Decoy, DecoyPath: r.DecoyPath, Upstream: r.Upstream, InterceptErrors: r.InterceptErrors})
		}
		out = append(out, ns)
	}
	return out
}

// PanelNginxConfig is the nginx config for a panel server without a local node.
func (s *Service) PanelNginxConfig(ctx context.Context) (string, error) {
	ctx, err := s.liveProxyContext(ctx)
	if err != nil {
		return "", err
	}
	spec, _, err := s.nginxSpec(ctx, &store.Node{Code: "PANEL", Local: true}, nil)
	if err != nil {
		return "", err
	}
	return nginxconf.Build(spec)
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}
