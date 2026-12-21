package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

const balancerTag = "proxy-balancer"

// XrayOutboundWithTag renders one proxy outbound with the given Xray tag and optional finalmask.
func XrayOutboundWithTag(h service.Host, uuid, tag string) map[string]any {
	out := service.HostOutbound(h, cred(h, uuid), tag)
	if len(h.FinalMask) > 0 {
		if ss, ok := out["streamSettings"].(map[string]any); ok {
			ss["finalmask"] = h.FinalMask
		}
	}
	return out
}

// compatibleMembers filters balancer members to those supported by format f.
func compatibleMembers(f Format, b *service.BalancerSpec) []service.BalancerMemberHost {
	if b == nil {
		return nil
	}
	out := make([]service.BalancerMemberHost, 0, len(b.Members))
	for _, m := range b.Members {
		if m.Host.Balancer == nil && f.Supports(m.Host) {
			out = append(out, m)
		}
	}
	return out
}

// buildXrayBalancerParts produces the proxy outbounds, routing.balancer rule, and burstObservatory
// section for a balancer host. If fewer than 2 compatible members remain, balancer and observatory
// are nil and outbounds contains the single degraded "proxy" outbound (if any).
func buildXrayBalancerParts(h service.Host, uuid string) (outbounds []any, balancer map[string]any, observatory map[string]any) {
	return buildXrayBalancerPartsFor(FormatXray, h, uuid)
}

func buildXrayBalancerPartsFor(f Format, h service.Host, uuid string) (outbounds []any, balancer map[string]any, observatory map[string]any) {
	b := h.Balancer
	members := compatibleMembers(f, b)
	makeOutbound := XrayOutboundWithTag
	if f == FormatHapp {
		makeOutbound = happOutboundWithTag
	}
	if len(members) == 0 {
		return nil, nil, nil
	}
	if len(members) == 1 {
		return []any{makeOutbound(members[0].Host, uuid, "proxy")}, nil, nil
	}
	outbounds = make([]any, 0, len(members))
	for i, m := range members {
		tag := fmt.Sprintf("proxy-%d", i+1)
		outbounds = append(outbounds, makeOutbound(m.Host, uuid, tag))
	}
	strategy := map[string]any{"type": b.Strategy}
	if b.Strategy == "" {
		strategy["type"] = service.BalancerLeastPing
	}
	if b.Strategy == service.BalancerLeastLoad {
		settings := map[string]any{
			"expected":  b.EffectiveExpected(),
			"maxRTT":    "1s",
			"tolerance": 0.05,
			"baselines": []string{"1s"},
		}
		var costs []map[string]any
		hasCustomWeight := false
		for i, m := range members {
			w := m.Weight
			if w <= 0 {
				w = 1
			}
			if w != 1 {
				hasCustomWeight = true
			}
			costs = append(costs, map[string]any{
				"regexp": true,
				"match":  fmt.Sprintf("^proxy-%d$", i+1),
				"value":  w,
			})
		}
		if hasCustomWeight {
			settings["costs"] = costs
		}
		strategy["settings"] = settings
	}
	balancer = map[string]any{
		"tag":         balancerTag,
		"selector":    []string{"proxy-"},
		"strategy":    strategy,
		"fallbackTag": "proxy-1",
	}
	observatory = map[string]any{
		"subjectSelector": []string{"proxy-"},
		"pingConfig": map[string]any{
			"destination": b.EffectiveProbeURL(),
			"interval":    b.EffectiveProbeInterval(),
			"sampling":    b.EffectiveProbeSampling(),
			"timeout":     service.DefaultBalancerProbeTimeout,
			"httpMethod":  "HEAD",
		},
	}
	return outbounds, balancer, observatory
}

// xrayBalancerClient renders a full Xray JSON client config with routing.balancers and burstObservatory.
// When only one compatible member is live, it degrades cleanly to a single-outbound Xray client config.
func xrayBalancerClient(h service.Host, uuid string, r service.ClientRouting) map[string]any {
	proxies, bal, obs := buildXrayBalancerParts(h, uuid)
	if len(proxies) == 0 {
		return xrayClient(Stub(h.Remark), StubUUID, r)
	}
	if bal == nil {
		single := compatibleMembers(FormatXray, h.Balancer)[0].Host
		single.Remark = h.Remark
		return xrayClient(single, uuid, r)
	}
	outbounds := make([]any, 0, len(proxies)+3)
	outbounds = append(outbounds, proxies...)
	outbounds = append(outbounds,
		map[string]any{"tag": "direct", "protocol": "freedom"},
		map[string]any{"tag": "block", "protocol": "blackhole", "settings": map[string]any{"response": map[string]any{"type": "http"}}},
		map[string]any{"tag": "dns-out", "protocol": "dns"},
	)
	cfg := map[string]any{
		"remarks": h.Remark,
		"log":     map[string]any{"loglevel": "warning"},
		"inbounds": []any{
			map[string]any{"tag": "socks", "listen": "127.0.0.1", "port": 10808, "protocol": "socks",
				"settings": map[string]any{"udp": true, "auth": "noauth"},
				"sniffing": map[string]any{"enabled": true, "routeOnly": true, "destOverride": []string{"http", "tls", "quic"}}},
			map[string]any{"tag": "http", "listen": "127.0.0.1", "port": 10809, "protocol": "http",
				"sniffing": map[string]any{"enabled": true, "routeOnly": true, "destOverride": []string{"http", "tls"}}},
		},
		"outbounds": outbounds,
		"routing": map[string]any{
			"domainStrategy": "IPIfNonMatch",
			"balancers":      []any{bal},
			"rules":          xrayRulesTarget(r, "", balancerTag),
		},
		"burstObservatory": obs,
	}
	if dns := xrayDNS(r); dns != nil {
		cfg["dns"] = dns
	}
	return cfg
}

// withBalancer injects a balancer host into a custom Xray JSON client template:
// replaces the "proxy" outbound with proxy-1..N, rewrites rules targeting "proxy" to balancerTag,
// installs routing.balancers and burstObservatory, and removes any conflicting observatory block.
func withBalancer(cfg map[string]any, h service.Host, uuid string) map[string]any {
	proxies, bal, obs := buildXrayBalancerParts(h, uuid)
	if len(proxies) == 0 {
		return withProxy(cfg, XrayOutbound(Stub(h.Remark), StubUUID), h.Remark)
	}
	if bal == nil {
		return withProxy(cfg, proxies[0].(map[string]any), h.Remark)
	}
	return withBalancerParts(cfg, h.Remark, proxies, bal, obs)
}

func withBalancerParts(cfg map[string]any, remark string, proxies []any, bal, obs map[string]any) map[string]any {
	out := make(map[string]any, len(cfg)+2)
	for k, v := range cfg {
		out[k] = v
	}
	out["remarks"] = remark
	delete(out, "observatory")
	out["burstObservatory"] = obs

	obsList, _ := cfg["outbounds"].([]any)
	list := make([]any, 0, len(obsList)+len(proxies))
	replaced := false
	for _, o := range obsList {
		if m, ok := o.(map[string]any); ok && m["tag"] == "proxy" {
			list = append(list, proxies...)
			replaced = true
			continue
		}
		list = append(list, o)
	}
	if !replaced {
		list = append(append([]any(nil), proxies...), list...)
	}
	out["outbounds"] = list

	routing, _ := out["routing"].(map[string]any)
	if routing == nil {
		routing = map[string]any{"domainStrategy": "IPIfNonMatch"}
	} else {
		rc := make(map[string]any, len(routing)+2)
		for k, v := range routing {
			rc[k] = v
		}
		routing = rc
	}
	existingBals, _ := routing["balancers"].([]any)
	nextBals := make([]any, 0, len(existingBals)+1)
	for _, item := range existingBals {
		if m, ok := item.(map[string]any); ok && m["tag"] == balancerTag {
			continue
		}
		nextBals = append(nextBals, item)
	}
	nextBals = append(nextBals, bal)
	routing["balancers"] = nextBals

	if rules, ok := routing["rules"].([]any); ok {
		rewritten := make([]any, len(rules))
		for i, item := range rules {
			m, ok := item.(map[string]any)
			if !ok {
				rewritten[i] = item
				continue
			}
			mc := make(map[string]any, len(m))
			for k, v := range m {
				mc[k] = v
			}
			if mc["outboundTag"] == "proxy" {
				delete(mc, "outboundTag")
				mc["balancerTag"] = balancerTag
			}
			rewritten[i] = mc
		}
		routing["rules"] = rewritten
	}
	out["routing"] = routing
	return out
}

func proxyDedupKey(h service.Host, uuid string) string {
	return strings.Join([]string{
		h.Protocol, strings.ToLower(h.Address), strconv.Itoa(h.Port),
		cred(h, uuid), h.Network, h.Security, h.Path, h.SNI, h.HostHeader, h.Mode,
	}, "|")
}

func allocUniqueName(base string, taken map[string]bool) string {
	if base == "" {
		base = "server"
	}
	name := base
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s %d", base, n)
	}
	taken[name] = true
	return name
}

func mihomoProbeInterval(raw string) int {
	if strings.TrimSpace(raw) == "" {
		return 300
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 300
	}
	secs := int(d.Seconds())
	if secs < 10 {
		secs = 10
	}
	return secs
}

func singBoxProbeInterval(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "3m"
	}
	return strings.TrimSpace(raw)
}

// buildMihomoEntries renders plain hosts and client-side balancers into Mihomo proxies,
// balancer proxy-groups, ordered top-level selectable names, and plain proxy names.
// Hidden member hosts referenced only by balancers are added to proxies without appearing
// directly in topEntries.
func buildMihomoEntries(hosts []service.Host, uuid string, reserved ...string) (proxies []map[string]any, balancerGroups []map[string]any, topEntries []string, plainNames []string) {
	taken := map[string]bool{}
	for _, name := range reserved {
		taken[name] = true
	}
	// Reserve top-level plain hosts first so proxy names stay stable, then balancers, then extra members.
	byKey := map[string]string{}
	addProxy := func(h service.Host) string {
		k := proxyDedupKey(h, uuid)
		if existing, ok := byKey[k]; ok {
			return existing
		}
		base := h.Remark
		if base == "" {
			base = h.Tag
		}
		name := allocUniqueName(base, taken)
		byKey[k] = name
		rendered, _ := mihomoProxies([]service.Host{{
			Tag: h.Tag, NodeCode: h.NodeCode, Remark: name, Protocol: h.Protocol, Network: h.Network,
			Security: h.Security, Address: h.Address, Port: h.Port, SNI: h.SNI, HostHeader: h.HostHeader,
			Path: h.Path, Mode: h.Mode, ALPN: h.ALPN, Fingerprint: h.Fingerprint, Flow: h.Flow,
			PublicKey: h.PublicKey, ShortID: h.ShortID, PQV: h.PQV, SpiderX: h.SpiderX,
			Extra: h.Extra, Mihomo: h.Mihomo, MLKEM: h.MLKEM, UUID: h.UUID,
		}}, uuid)
		if len(rendered) > 0 {
			rendered[0]["name"] = name
			proxies = append(proxies, rendered[0])
		}
		return name
	}

	// Pass 1: allocate plain hosts so shared members keep their visible proxy name.
	plainIndexName := map[int]string{}
	for i, h := range hosts {
		if h.Balancer != nil {
			continue
		}
		name := addProxy(h)
		plainIndexName[i] = name
		plainNames = append(plainNames, name)
	}

	// Pass 2: walk hosts in exact subscription order to build topEntries and balancer proxy-groups.
	for i, h := range hosts {
		if h.Balancer == nil {
			topEntries = append(topEntries, plainIndexName[i])
			continue
		}
		members := compatibleMembers(FormatMihomo, h.Balancer)
		if len(members) == 0 {
			continue
		}
		memberNames := make([]string, 0, len(members))
		for _, m := range members {
			memberNames = append(memberNames, addProxy(m.Host))
		}
		base := h.Remark
		if base == "" {
			base = h.Tag
		}
		groupName := allocUniqueName(base, taken)
		g := map[string]any{
			"name":     groupName,
			"url":      h.Balancer.EffectiveProbeURL(),
			"interval": mihomoProbeInterval(h.Balancer.ProbeInterval),
			"proxies":  memberNames,
		}
		switch h.Balancer.Strategy {
		case service.BalancerRoundRobin, service.BalancerRandom:
			g["type"] = "load-balance"
			g["strategy"] = "consistent-hashing"
		default:
			g["type"] = "url-test"
			g["tolerance"] = 50
		}
		balancerGroups = append(balancerGroups, g)
		topEntries = append(topEntries, groupName)
	}
	return proxies, balancerGroups, topEntries, plainNames
}

// buildSingBoxEntries renders plain hosts and client-side balancers into sing-box server outbounds,
// balancer urltest outbounds, and ordered top-level selector tags.
func buildSingBoxEntries(hosts []service.Host, uuid string, reserved ...string) (serverOutbounds []map[string]any, balancerOutbounds []map[string]any, topTags []string) {
	taken := map[string]bool{}
	for _, name := range reserved {
		taken[name] = true
	}
	byKey := map[string]string{}
	addServer := func(h service.Host) string {
		k := proxyDedupKey(h, uuid)
		if existing, ok := byKey[k]; ok {
			return existing
		}
		base := h.Remark
		if base == "" {
			base = h.Tag
		}
		name := allocUniqueName(base, taken)
		byKey[k] = name
		rendered, _ := singBoxOutbounds([]service.Host{{
			Tag: h.Tag, NodeCode: h.NodeCode, Remark: name, Protocol: h.Protocol, Network: h.Network,
			Security: h.Security, Address: h.Address, Port: h.Port, SNI: h.SNI, HostHeader: h.HostHeader,
			Path: h.Path, Mode: h.Mode, ALPN: h.ALPN, Fingerprint: h.Fingerprint, Flow: h.Flow,
			PublicKey: h.PublicKey, ShortID: h.ShortID, PQV: h.PQV, SpiderX: h.SpiderX,
			Extra: h.Extra, Mihomo: h.Mihomo, MLKEM: h.MLKEM, UUID: h.UUID,
		}}, uuid)
		if len(rendered) > 0 {
			rendered[0]["tag"] = name
			serverOutbounds = append(serverOutbounds, rendered[0])
		}
		return name
	}

	plainIndexTag := map[int]string{}
	for i, h := range hosts {
		if h.Balancer != nil {
			continue
		}
		plainIndexTag[i] = addServer(h)
	}

	for i, h := range hosts {
		if h.Balancer == nil {
			topTags = append(topTags, plainIndexTag[i])
			continue
		}
		members := compatibleMembers(FormatSingBox, h.Balancer)
		if len(members) == 0 {
			continue
		}
		memberTags := make([]string, 0, len(members))
		for _, m := range members {
			memberTags = append(memberTags, addServer(m.Host))
		}
		base := h.Remark
		if base == "" {
			base = h.Tag
		}
		tag := allocUniqueName(base, taken)
		balancerOutbounds = append(balancerOutbounds, map[string]any{
			"type":      "urltest",
			"tag":       tag,
			"outbounds": memberTags,
			"url":       h.Balancer.EffectiveProbeURL(),
			"interval":  singBoxProbeInterval(h.Balancer.ProbeInterval),
			"tolerance": 50,
		})
		topTags = append(topTags, tag)
	}
	return serverOutbounds, balancerOutbounds, topTags
}

// DecodeRoutingHeader decodes a Routing HTTP header emitted for Happ, INCY, KeqDroid, or v2RayTun.
func DecodeRoutingHeader(value string) (profile any, format string, ok bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil, "", false
	}
	for _, p := range []struct {
		prefix string
		kind   string
	}{
		{"happ://routing/onadd/", "happ"},
		{"happ://routing/add/", "happ"},
		{"incy://routing/onadd/", "incy"},
		{"incy://routing/add/", "incy"},
	} {
		if raw, found := strings.CutPrefix(v, p.prefix); found {
			data, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				data, err = base64.RawStdEncoding.DecodeString(raw)
			}
			if err != nil {
				return nil, "", false
			}
			var doc any
			if json.Unmarshal(data, &doc) != nil {
				return nil, "", false
			}
			return doc, p.kind, true
		}
	}
	// KeqDroid and v2RayTun send raw base64-encoded JSON in the Routing header.
	data, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(v)
	}
	if err != nil {
		return nil, "", false
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return nil, "", false
	}
	if _, hasStrategy := doc["domainStrategy"]; hasStrategy {
		return doc, "v2raytun", true
	}
	if _, hasRules := doc["rules"]; hasRules {
		return doc, "keqdroid", true
	}
	return doc, "json", true
}
