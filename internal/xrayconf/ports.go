package xrayconf

import (
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// PortRule kinds describe external exposure, reverse-proxy forwarding, certificates, and firewall ports
// alongside (never embedded inside) the plain Xray config.json.
const (
	RuleDirect          = "direct"           // Xray listens directly on public port; open in nftables
	RuleNginxTLS        = "nginx_tls"        // nginx terminates TLS and proxies HTTP transport to loopback inbound
	RuleRealityFallback = "reality_fallback" // nginx serves local HTTPS decoy site on Reality target (127.0.0.1:N)
	RuleCert            = "cert"             // issue Let's Encrypt certificate for Xray (vynel:cert:<domain>)
	RuleOpenPort        = "open_port"        // open an extra TCP/UDP port in node nftables
)

// PortRule is a single sidecar port / forwarding / certificate rule paired with an Xray config.json.
type PortRule struct {
	Kind            string   `json:"kind"`
	InboundTag      string   `json:"inboundTag,omitempty"`
	Port            int      `json:"port,omitempty"`
	Proto           string   `json:"proto,omitempty"`
	Domain          string   `json:"domain,omitempty"`
	ExtraDomains    []string `json:"extraDomains,omitempty"`
	LocalPort       int      `json:"localPort,omitempty"`
	Decoy           string   `json:"decoy,omitempty"`
	DecoyPath       string   `json:"decoyPath,omitempty"`
	Path            string   `json:"path,omitempty"`
	ServerSnippet   string   `json:"serverSnippet,omitempty"`
	LocationSnippet string   `json:"locationSnippet,omitempty"`
	Label           string   `json:"label,omitempty"`
}

// ExpandRuleTokens returns a copy of r with node tokens expanded.
func ExpandRuleTokens(r PortRule, vals map[string]string) PortRule {
	out := r
	out.Domain = strings.TrimSpace(ExpandNodeTokensString(r.Domain, vals))
	if len(r.ExtraDomains) > 0 {
		out.ExtraDomains = make([]string, 0, len(r.ExtraDomains))
		for _, d := range r.ExtraDomains {
			if ed := strings.TrimSpace(ExpandNodeTokensString(d, vals)); ed != "" {
				out.ExtraDomains = append(out.ExtraDomains, ed)
			}
		}
	}
	out.Decoy = strings.TrimSpace(ExpandNodeTokensString(r.Decoy, vals))
	out.DecoyPath = strings.TrimSpace(ExpandNodeTokensString(r.DecoyPath, vals))
	out.Path = strings.TrimSpace(ExpandNodeTokensString(r.Path, vals))
	out.ServerSnippet = ExpandNodeTokensString(r.ServerSnippet, vals)
	out.LocationSnippet = ExpandNodeTokensString(r.LocationSnippet, vals)
	out.Label = ExpandNodeTokensString(r.Label, vals)
	return out
}

// RuleProblem pinpoints a mismatch between a PortRule and config.json.
type RuleProblem struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

// PortNeed describes one port the node needs free and open externally.
type PortNeed struct {
	Port   int    `json:"port"`
	Proto  string `json:"proto"`  // "tcp" | "udp"
	Reason string `json:"reason"` // e.g. "vless-reality", "nginx TLS", "ACME HTTP-01"
	Auto   bool   `json:"auto"`   // added automatically by the panel (e.g. 80/tcp for ACME)
}

// NodeNeeds summarizes what a node must have to run a config + port rules ("Ноде нужно").
type NodeNeeds struct {
	NeedsDomain bool       `json:"needsDomain"`
	Domains     []string   `json:"domains,omitempty"`
	Ports       []PortNeed `json:"ports,omitempty"`
	Sysctl      []string   `json:"sysctl,omitempty"`
}

// IsLoopbackHost reports whether host is a loopback bind address.
func IsLoopbackHost(host string) bool {
	h := NormalizeListenAddress(host)
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsPublicListen reports whether clients can reach the listener from outside: Unix sockets are local too.
func IsPublicListen(listen string) bool {
	return !IsLoopbackHost(listen) && !IsUnixListenAddress(NormalizeListenAddress(listen))
}

// RealityTarget extracts the target/dest string from realitySettings.
func RealityTarget(rs map[string]any) string {
	if rs == nil {
		return ""
	}
	if t, _ := rs["target"].(string); strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	if d, _ := rs["dest"].(string); strings.TrimSpace(d) != "" {
		return strings.TrimSpace(d)
	}
	return ""
}

// LocalTargetPort returns the port of a loopback target, or zero.
func LocalTargetPort(target string) int {
	_, port := localTarget(target)
	return port
}

func localTarget(target string) (string, int) {
	host, p, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return "", 0
	}
	host = NormalizeBind(host)
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", 0
	}
	n, _ := strconv.Atoi(p)
	if n < 1 || n > 65535 {
		return "", 0
	}
	return host, n
}

type portRange struct {
	first, last int
}

func listenPortRanges(value any) []portRange {
	if p, err := toInt(value); err == nil && p > 0 && p <= 65535 {
		return []portRange{{p, p}}
	}
	spec, ok := value.(string)
	if !ok {
		return nil
	}
	var ranges []portRange
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		start, end, hasRange := strings.Cut(part, "-")
		first, err := strconv.Atoi(start)
		if err != nil || first < 0 || first > 65535 {
			return nil
		}
		last := first
		if hasRange {
			last, err = strconv.Atoi(end)
			if err != nil || last < first || last > 65535 {
				return nil
			}
		}
		if last > 0 {
			ranges = append(ranges, portRange{max(1, first), last})
		}
	}
	return ranges
}

// InboundHTTPPath extracts the URL path prefix used by HTTP-like Xray transports.
func InboundHTTPPath(in map[string]any) string {
	ss, _ := in["streamSettings"].(map[string]any)
	if ss == nil {
		return "/"
	}
	netw, _ := ss["network"].(string)
	switch netw {
	case "xhttp", "splithttp":
		if xs, _ := ss["xhttpSettings"].(map[string]any); xs != nil {
			if p, _ := xs["path"].(string); strings.TrimSpace(p) != "" {
				return ensureLeadingSlash(p)
			}
		}
		if xs, _ := ss["splithttpSettings"].(map[string]any); xs != nil {
			if p, _ := xs["path"].(string); strings.TrimSpace(p) != "" {
				return ensureLeadingSlash(p)
			}
		}
	case "ws":
		if ws, _ := ss["wsSettings"].(map[string]any); ws != nil {
			if p, _ := ws["path"].(string); strings.TrimSpace(p) != "" {
				return ensureLeadingSlash(p)
			}
		}
	case "httpupgrade":
		if hs, _ := ss["httpupgradeSettings"].(map[string]any); hs != nil {
			if p, _ := hs["path"].(string); strings.TrimSpace(p) != "" {
				return ensureLeadingSlash(p)
			}
		}
	case "grpc":
		if gs, _ := ss["grpcSettings"].(map[string]any); gs != nil {
			if sn, _ := gs["serviceName"].(string); strings.TrimSpace(sn) != "" {
				return "/" + strings.Trim(sn, "/")
			}
		}
	}
	return "/"
}

func ensureLeadingSlash(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func isHTTPProxyableTransport(netw string) bool {
	switch netw {
	case "xhttp", "splithttp", "ws", "grpc", "httpupgrade":
		return true
	}
	return false
}

// InboundByTagMap indexes inbounds in doc by non-empty tag.
func InboundByTagMap(doc map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := doc["inbounds"].([]any)
	for _, raw := range list {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if tag, _ := in["tag"].(string); strings.TrimSpace(tag) != "" {
			out[strings.TrimSpace(tag)] = in
		}
	}
	return out
}

// DetectPortRules derives the default sidecar PortRule list and human-readable notes from an Xray config.json.
func DetectPortRules(doc map[string]any) ([]PortRule, []string) {
	var rules []PortRule
	var notes []string

	list, _ := doc["inbounds"].([]any)
	type endpoint struct{ host, tag string }
	portOwners := map[int][]endpoint{}
	fallbackTargets := map[int][]endpoint{}

	for _, raw := range list {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := in["tag"].(string)
		proto, _ := in["protocol"].(string)
		if proto == "dokodemo-door" && tag == "api" {
			continue
		}
		if !slices.Contains(Transports(in), "tcp") {
			continue
		}
		listen, _ := in["listen"].(string)
		listen = NormalizeBind(listen)
		if listen == "" || IsLoopbackHost(listen) {
			if p, err := toInt(in["port"]); err == nil && p > 0 {
				portOwners[p] = append(portOwners[p], endpoint{listen, strings.TrimSpace(tag)})
			}
		}
		if settings, _ := in["settings"].(map[string]any); settings != nil {
			if fbs, _ := settings["fallbacks"].([]any); len(fbs) > 0 {
				for _, fbRaw := range fbs {
					fb, ok := fbRaw.(map[string]any)
					if !ok {
						continue
					}
					if host, port := fallbackDest(fb["dest"]); port > 0 {
						fallbackTargets[port] = append(fallbackTargets[port], endpoint{host, tag})
					}
				}
			}
		}
	}

	certDomains := map[string]bool{}
	addCert := func(dom string) {
		dom = strings.TrimSpace(dom)
		if dom == "" || certDomains[dom] {
			return
		}
		certDomains[dom] = true
		rules = append(rules, PortRule{Kind: RuleCert, Domain: dom})
	}

	for _, raw := range list {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)
		proto, _ := in["protocol"].(string)
		if proto == "dokodemo-door" && tag == "api" {
			continue
		}
		if tag == "" {
			continue
		}
		listen, _ := in["listen"].(string)
		port, _ := toInt(in["port"])
		ss, _ := in["streamSettings"].(map[string]any)
		netw := ""
		sec := ""
		if ss != nil {
			netw, _ = ss["network"].(string)
			sec, _ = ss["security"].(string)
		}

		// Inspect TLS certificates for vynel:cert:<domain>.
		if ss != nil {
			if ts, _ := ss["tlsSettings"].(map[string]any); ts != nil {
				if certs, _ := ts["certificates"].([]any); len(certs) > 0 {
					for _, cRaw := range certs {
						cm, ok := cRaw.(map[string]any)
						if !ok {
							continue
						}
						if cf, _ := cm["certificateFile"].(string); strings.HasPrefix(cf, "vynel:cert:") {
							addCert(strings.TrimPrefix(cf, "vynel:cert:"))
						}
					}
				}
			}
		}

		if IsPublicListen(listen) {
			rules = append(rules, PortRule{Kind: RuleDirect, InboundTag: tag})
			if sec == "reality" && ss != nil {
				rs, _ := ss["realitySettings"].(map[string]any)
				target := RealityTarget(rs)
				if host, port := localTarget(target); port > 0 {
					owners := portOwners[port]
					idx := slices.IndexFunc(owners, func(owner endpoint) bool {
						return owner.tag != tag && ListenAddressesOverlap(owner.host, host)
					})
					if idx >= 0 {
						notes = append(notes, fmt.Sprintf("%s: Reality target points to inbound %s on %s", tag, owners[idx].tag, net.JoinHostPort(host, strconv.Itoa(port))))
					} else {
						rules = append(rules, PortRule{Kind: RuleRealityFallback, InboundTag: tag})
					}
				} else if target != "" {
					notes = append(notes, fmt.Sprintf("%s: external Reality target %s (node domain is not required)", tag, target))
				}
			}
			continue
		}

		if IsUnixListenAddress(NormalizeListenAddress(listen)) {
			notes = append(notes, fmt.Sprintf("%s: internal Unix socket inbound (not exposed in subscription)", tag))
			continue
		}
		// Loopback listener (127.0.0.1 / ::1).
		if slices.Contains(Transports(in), "tcp") {
			targets := fallbackTargets[port]
			idx := slices.IndexFunc(targets, func(target endpoint) bool {
				return ListenAddressesOverlap(target.host, listen)
			})
			if idx >= 0 {
				notes = append(notes, fmt.Sprintf("%s: internal fallback target from %s on %s", tag, targets[idx].tag, net.JoinHostPort(NormalizeBind(listen), strconv.Itoa(port))))
				continue
			}
		}
		if (sec == "" || sec == "none") && isHTTPProxyableTransport(netw) {
			rules = append(rules, PortRule{
				Kind:       RuleNginxTLS,
				InboundTag: tag,
				Port:       443,
				Domain:     "$" + TokNodeDomain,
			})
			continue
		}
		notes = append(notes, fmt.Sprintf("%s: internal loopback inbound (not exposed in subscription)", tag))
	}

	return rules, notes
}

func fallbackDest(dest any) (string, int) {
	if s, ok := dest.(string); ok {
		dest = strings.TrimSpace(s)
	}
	if p, err := toInt(dest); err == nil && p > 0 && p <= 65535 {
		return "localhost", p
	}
	s, _ := dest.(string)
	return localTarget(s)
}

// ValidatePortRules checks every PortRule against doc["inbounds"] and returns per-rule problems.
func ValidatePortRules(doc map[string]any, rules []PortRule) []RuleProblem {
	var problems []RuleProblem
	byTag := InboundByTagMap(doc)

	for i, r := range rules {
		switch r.Kind {
		case RuleDirect:
			in, ok := byTag[strings.TrimSpace(r.InboundTag)]
			if !ok {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound tag %q not found in config.json", r.InboundTag)})
				continue
			}
			listen, _ := in["listen"].(string)
			if !IsPublicListen(listen) {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q listens on %s (loopback or Unix socket) and cannot be exposed directly; use nginx_tls or listen on 0.0.0.0", r.InboundTag, listen)})
			}
			if port, _ := toInt(in["port"]); port < 1 || port > 65535 {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q has invalid port %v", r.InboundTag, in["port"])})
			}

		case RuleNginxTLS:
			in, ok := byTag[strings.TrimSpace(r.InboundTag)]
			if !ok {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound tag %q not found in config.json", r.InboundTag)})
				continue
			}
			listen, _ := in["listen"].(string)
			if !IsLoopbackHost(listen) {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q listens on %q; nginx_tls requires the inbound to listen on 127.0.0.1", r.InboundTag, nonEmpty(listen, "0.0.0.0"))})
			}
			extPort := r.Port
			if extPort == 0 {
				extPort = 443
			}
			if extPort < 1 || extPort > 65535 {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("invalid external port %d", r.Port)})
			}
			if strings.TrimSpace(r.Domain) == "" {
				problems = append(problems, RuleProblem{Index: i, Message: "domain is required for nginx_tls (e.g. $NODE_DOMAIN)"})
			}

		case RuleRealityFallback:
			in, ok := byTag[strings.TrimSpace(r.InboundTag)]
			if !ok {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound tag %q not found in config.json", r.InboundTag)})
				continue
			}
			ss, _ := in["streamSettings"].(map[string]any)
			if ss == nil || ss["security"] != "reality" {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q does not use security=reality", r.InboundTag)})
				continue
			}
			rs, _ := ss["realitySettings"].(map[string]any)
			target := RealityTarget(rs)
			if LocalTargetPort(target) == 0 {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q realitySettings.target (%q) is not 127.0.0.1:<port>", r.InboundTag, target)})
			}
			if strings.TrimSpace(r.Domain) == "" && len(stringSlice(rs["serverNames"])) == 0 {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("inbound %q realitySettings.serverNames is empty", r.InboundTag)})
			}

		case RuleCert:
			if strings.TrimSpace(r.Domain) == "" {
				problems = append(problems, RuleProblem{Index: i, Message: "domain is required for certificate rule (e.g. $NODE_DOMAIN)"})
			}
			if r.LocalPort != 0 && (r.LocalPort < 1 || r.LocalPort > 65535) {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("invalid local port %d", r.LocalPort)})
			}

		case RuleOpenPort:
			if r.Port < 1 || r.Port > 65535 {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("invalid port %d", r.Port)})
			}
			proto := strings.ToLower(strings.TrimSpace(r.Proto))
			if proto == "" {
				proto = "tcp"
			}
			if proto != "tcp" && proto != "udp" {
				problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("invalid protocol %q (expected tcp or udp)", r.Proto)})
			}

		default:
			problems = append(problems, RuleProblem{Index: i, Message: fmt.Sprintf("unknown port rule kind %q", r.Kind)})
		}
	}
	return problems
}

// ComputeNodeNeeds calculates what a node requires (domain/A-records, free ports, sysctl hints)
// from a config.json document and its sidecar PortRule slice.
func ComputeNodeNeeds(doc map[string]any, rules []PortRule) NodeNeeds {
	var needs NodeNeeds
	byTag := InboundByTagMap(doc)

	seenDom := map[string]bool{}
	addDomain := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		if ContainsToken(d, TokNodeDomain) {
			needs.NeedsDomain = true
		}
		if !seenDom[d] {
			seenDom[d] = true
			needs.Domains = append(needs.Domains, d)
		}
	}

	if ContainsToken(doc, TokNodeDomain) {
		needs.NeedsDomain = true
	}

	portMap := map[string]PortNeed{}
	addPort := func(port int, proto, reason string, auto bool) {
		if port < 1 || port > 65535 {
			return
		}
		if proto == "" {
			proto = "tcp"
		}
		k := strconv.Itoa(port) + "/" + proto
		if old, exists := portMap[k]; exists {
			if old.Auto && !auto {
				portMap[k] = PortNeed{Port: port, Proto: proto, Reason: reason, Auto: false}
			}
			return
		}
		portMap[k] = PortNeed{Port: port, Proto: proto, Reason: reason, Auto: auto}
	}

	usesACME := false
	hasBBR := false
	hasTFO := false

	for _, raw := range anySlice(doc["inbounds"]) {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if ss, _ := in["streamSettings"].(map[string]any); ss != nil {
			if sock, _ := ss["sockopt"].(map[string]any); sock != nil {
				if c, _ := sock["tcpcongestion"].(string); c == "bbr" {
					hasBBR = true
				}
				if tfo, _ := sock["tcpFastOpen"].(bool); tfo {
					hasTFO = true
				}
			}
		}
	}

	for _, r := range rules {
		switch r.Kind {
		case RuleDirect:
			if in, ok := byTag[r.InboundTag]; ok {
				if p, _ := toInt(in["port"]); p > 0 {
					for _, transport := range Transports(in) {
						addPort(p, transport, "Xray "+r.InboundTag, false)
					}
				}
			}
		case RuleNginxTLS:
			usesACME = true
			p := r.Port
			if p == 0 {
				p = 443
			}
			addPort(p, "tcp", "nginx TLS → "+r.InboundTag, false)
			addDomain(r.Domain)
		case RuleRealityFallback:
			usesACME = true
			if r.Domain != "" {
				addDomain(r.Domain)
			} else if in, ok := byTag[r.InboundTag]; ok {
				if ss, _ := in["streamSettings"].(map[string]any); ss != nil {
					if rs, _ := ss["realitySettings"].(map[string]any); rs != nil {
						names := stringSlice(rs["serverNames"])
						if len(names) > 0 {
							addDomain(names[0])
						}
					}
				}
			}
		case RuleCert:
			usesACME = true
			addDomain(r.Domain)
		case RuleOpenPort:
			proto := strings.ToLower(strings.TrimSpace(r.Proto))
			if proto == "" {
				proto = "tcp"
			}
			why := strings.TrimSpace(r.Label)
			if why == "" {
				why = "open port"
			}
			addPort(r.Port, proto, why, false)
		}
	}

	if usesACME {
		addPort(80, "tcp", "ACME HTTP-01", true)
	}

	needs.Ports = make([]PortNeed, 0, len(portMap))
	for _, pn := range portMap {
		needs.Ports = append(needs.Ports, pn)
	}
	sort.Slice(needs.Ports, func(i, j int) bool {
		if needs.Ports[i].Port != needs.Ports[j].Port {
			return needs.Ports[i].Port < needs.Ports[j].Port
		}
		return needs.Ports[i].Proto < needs.Ports[j].Proto
	})

	if hasBBR {
		needs.Sysctl = append(needs.Sysctl, "bbr", "fq")
	}
	if hasTFO {
		needs.Sysctl = append(needs.Sysctl, "tcp_fastopen")
	}
	return needs
}

// IsInternalInbound reports whether an inbound listens on loopback and has no nginx_tls rule
// exposing it externally (meaning it should not appear in client subscriptions).
func IsInternalInbound(in map[string]any, rules []PortRule) bool {
	proto, _ := in["protocol"].(string)
	if !AcceptsClients(proto) {
		return true
	}
	listen, _ := in["listen"].(string)
	if IsPublicListen(listen) {
		return false
	}
	tag, _ := in["tag"].(string)
	for _, r := range rules {
		if r.Kind == RuleNginxTLS && r.InboundTag == tag {
			return false
		}
	}
	return true
}

func stringSlice(v any) []string {
	var out []string
	switch xs := v.(type) {
	case []any:
		for _, elem := range xs {
			if s, ok := elem.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case []string:
		for _, s := range xs {
			if strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return out
}

func anySlice(v any) []any {
	xs, _ := v.([]any)
	return xs
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
