package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/node/nginx"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

var templateSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// TemplateInboundSummary summarizes one inbound inside an XrayTemplate for pickers, access rules,
// and "+ Inbound from template" copy actions.
type TemplateInboundSummary struct {
	Tag         string              `json:"tag"`
	Protocol    string              `json:"protocol"`
	Network     string              `json:"network"`
	Security    string              `json:"security"`
	Port        int                 `json:"port"`
	Listen      string              `json:"listen"`
	InboundJSON string              `json:"inboundJson"`
	Ports       []xrayconf.PortRule `json:"ports"`
}

// TemplateNodeStatus describes one node using an XrayTemplate, either directly as its single
// node config or as one of multiple templates combined in a node config.
type TemplateNodeStatus struct {
	NodeID         int64  `json:"nodeId"`
	NodeCode       string `json:"nodeCode"`
	NodeName       string `json:"nodeName"`
	Flag           string `json:"flag"`
	AppliedVersion int    `json:"appliedVersion"`
	LatestVersion  int    `json:"latestVersion"`
	Outdated       bool   `json:"outdated"`
	Modified       bool   `json:"modified"`
	Combined       bool   `json:"combined,omitempty"`
}

// XrayTemplateInfo is a full Xray template (plain config.json + sidecar PortRule list + fleet usage).
type XrayTemplateInfo struct {
	ID            string                   `json:"id"`
	Title         string                   `json:"title"`
	Summary       string                   `json:"summary"`
	ConfigJSON    string                   `json:"configJson"`
	Ports         []xrayconf.PortRule      `json:"ports"`
	Client        ProfileClient            `json:"client"`
	Needs         xrayconf.NodeNeeds       `json:"needs"`
	Tokens        []string                 `json:"tokens"`
	Inbounds      []TemplateInboundSummary `json:"inbounds"`
	Version       int                      `json:"version"`
	Builtin       bool                     `json:"builtin"`
	Overridden    bool                     `json:"overridden"`
	NodesTotal    int                      `json:"nodesTotal"`
	NodesOutdated int                      `json:"nodesOutdated"`
	NodesModified int                      `json:"nodesModified"`
	Nodes         []TemplateNodeStatus     `json:"nodes"`
	Warnings      []string                 `json:"warnings,omitempty"`
	UpdatedAt     int64                    `json:"updatedAt"`
}

// XrayTemplateInput creates or updates an XrayTemplate.
type XrayTemplateInput struct {
	ID         string              `json:"id"`
	Title      string              `json:"title"`
	Summary    string              `json:"summary"`
	ConfigJSON string              `json:"configJson"`
	Ports      []xrayconf.PortRule `json:"ports"`
	Client     *ProfileClient      `json:"client,omitempty"`
}

// XrayTemplateCheckResult is returned when checking/validating a draft XrayTemplate in the editor.
type XrayTemplateCheckResult struct {
	Needs        xrayconf.NodeNeeds       `json:"needs"`
	Tokens       []string                 `json:"tokens"`
	Inbounds     []TemplateInboundSummary `json:"inbounds"`
	SampleXray   string                   `json:"sampleXray"`
	SampleNginx  string                   `json:"sampleNginx"`
	Warnings     []string                 `json:"warnings,omitempty"`
	RuleProblems []xrayconf.RuleProblem   `json:"ruleProblems,omitempty"`
	RawXrayTest  []byte                   `json:"-"`
}

type templateTagMatch struct {
	templateID string
	protocol   string
}

type xrayTemplateMeta struct {
	title   string
	version int
}

// allEffectiveXrayTemplates merges built-in presets with DB overrides and custom templates in canonical order.
func allEffectiveXrayTemplates(stored []*store.XrayTemplate) []*store.XrayTemplate {
	byID := make(map[string]*store.XrayTemplate, len(stored))
	for _, t := range stored {
		byID[t.ID] = t
	}
	presets := xrayconf.BuiltinPresets()
	out := make([]*store.XrayTemplate, 0, len(presets)+len(stored))
	seen := make(map[string]bool, len(presets))
	for _, preset := range presets {
		seen[preset.ID] = true
		if ov, ok := byID[preset.ID]; ok {
			out = append(out, ov)
		} else {
			out = append(out, &store.XrayTemplate{
				ID:         preset.ID,
				Title:      preset.Title,
				Summary:    preset.Summary,
				ConfigJSON: preset.ConfigJSON,
				Ports:      preset.Ports,
				Version:    1,
			})
		}
	}
	var custom []*store.XrayTemplate
	for _, t := range stored {
		if !seen[t.ID] {
			custom = append(custom, t)
		}
	}
	sort.Slice(custom, func(i, j int) bool { return custom[i].ID < custom[j].ID })
	return append(out, custom...)
}

func xrayTemplateMetaMap(templates []*store.XrayTemplate) map[string]xrayTemplateMeta {
	out := make(map[string]xrayTemplateMeta, len(templates))
	for _, t := range templates {
		out[t.ID] = xrayTemplateMeta{title: t.Title, version: t.Version}
	}
	return out
}

// uniqueTemplateInboundTags maps client inbound tags that uniquely belong to one template to (templateID, protocol).
func uniqueTemplateInboundTags(templates []*store.XrayTemplate) map[string]templateTagMatch {
	type entry struct {
		match     templateTagMatch
		ambiguous bool
	}
	idx := map[string]entry{}
	for _, t := range templates {
		doc, err := xrayconf.ParseConfigJSON(t.ConfigJSON)
		if err != nil {
			continue
		}
		seenInTpl := map[string]bool{}
		for _, raw := range anyList(doc["inbounds"]) {
			inMap, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			tag := strings.TrimSpace(str(inMap["tag"]))
			proto := strings.ToLower(strings.TrimSpace(str(inMap["protocol"])))
			if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
				continue
			}
			if tag == "" || !xrayconf.AcceptsClients(proto) || seenInTpl[tag] {
				continue
			}
			seenInTpl[tag] = true
			if cur, exists := idx[tag]; !exists {
				idx[tag] = entry{match: templateTagMatch{templateID: t.ID, protocol: proto}}
			} else if cur.match.templateID != t.ID {
				cur.ambiguous = true
				idx[tag] = cur
			}
		}
	}
	out := make(map[string]templateTagMatch, len(idx))
	for tag, e := range idx {
		if !e.ambiguous {
			out[tag] = e.match
		}
	}
	return out
}

func configClientInboundProtocols(configJSON string) map[string]string {
	doc, err := xrayconf.ParseConfigJSON(configJSON)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, raw := range anyList(doc["inbounds"]) {
		inMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag := strings.TrimSpace(str(inMap["tag"]))
		proto := strings.ToLower(strings.TrimSpace(str(inMap["protocol"])))
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" || !xrayconf.AcceptsClients(proto) {
			continue
		}
		out[tag] = proto
	}
	return out
}

// resolveInboundTemplateIDs resolves each node_inbound's effective Xray template ID.
// Explicit ni.TemplateID always wins; when it is empty on a node with a NodeXrayConfig,
// single-template configs use nc.TemplateID, and combined configs match tags+protocols
// that uniquely belong to a single template.
func resolveInboundTemplateIDs(
	templates []*store.XrayTemplate,
	nodeConfigs []*store.NodeXrayConfig,
	nodeInbounds []*store.NodeInbound,
) map[int64]string {
	resolved := make(map[int64]string, len(nodeInbounds))
	var missing []*store.NodeInbound
	for _, ni := range nodeInbounds {
		if id := strings.TrimSpace(ni.TemplateID); id != "" {
			resolved[ni.ID] = id
		} else {
			missing = append(missing, ni)
		}
	}
	if len(missing) == 0 || len(nodeConfigs) == 0 {
		return resolved
	}
	cfgByNode := make(map[int64]*store.NodeXrayConfig, len(nodeConfigs))
	for _, nc := range nodeConfigs {
		if nc != nil {
			cfgByNode[nc.NodeID] = nc
		}
	}
	var uniqueTags map[string]templateTagMatch
	nodeProtos := map[int64]map[string]string{}
	for _, ni := range missing {
		nc := cfgByNode[ni.NodeID]
		if nc == nil {
			continue
		}
		if nc.TemplateID != "" {
			resolved[ni.ID] = nc.TemplateID
			continue
		}
		if uniqueTags == nil {
			uniqueTags = uniqueTemplateInboundTags(templates)
		}
		tag := strings.TrimSpace(ni.Tag)
		match, ok := uniqueTags[tag]
		if !ok {
			continue
		}
		protos, loaded := nodeProtos[ni.NodeID]
		if !loaded {
			protos = configClientInboundProtocols(nc.ConfigJSON)
			nodeProtos[ni.NodeID] = protos
		}
		if protos[tag] == match.protocol {
			resolved[ni.ID] = match.templateID
		}
	}
	return resolved
}

func resolveNodeTemplateList(
	nc *store.NodeXrayConfig,
	nis []*store.NodeInbound,
	resolvedTpls map[int64]string,
	tplMeta map[string]xrayTemplateMeta,
) ([]string, []string) {
	if nc == nil {
		return nil, nil
	}
	if nc.TemplateID != "" {
		return []string{nc.TemplateID}, []string{firstNonEmpty(tplMeta[nc.TemplateID].title, nc.TemplateID)}
	}
	var ids, titles []string
	seen := map[string]bool{}
	for _, ni := range nis {
		id := resolvedTpls[ni.ID]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		titles = append(titles, firstNonEmpty(tplMeta[id].title, id))
	}
	return ids, titles
}

// XrayTemplates lists all built-in and custom Xray templates with live node fleet status.
func (s *Service) XrayTemplates(ctx context.Context) ([]*XrayTemplateInfo, error) {
	q := s.st.DB
	stored, err := store.ListXrayTemplates(ctx, q)
	if err != nil {
		return nil, err
	}
	byID := map[string]*store.XrayTemplate{}
	for _, t := range stored {
		byID[t.ID] = t
	}
	nodeConfigs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return nil, err
	}
	nodeInbounds, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return nil, err
	}
	effective := allEffectiveXrayTemplates(stored)
	resolvedTpls := resolveInboundTemplateIDs(effective, nodeConfigs, nodeInbounds)
	inboundNodesByTemplate := map[string][]int64{}
	seenTplNode := map[string]map[int64]bool{}
	for _, ni := range nodeInbounds {
		tplID := resolvedTpls[ni.ID]
		if tplID == "" {
			continue
		}
		seen := seenTplNode[tplID]
		if seen == nil {
			seen = map[int64]bool{}
			seenTplNode[tplID] = seen
		}
		if seen[ni.NodeID] {
			continue
		}
		seen[ni.NodeID] = true
		inboundNodesByTemplate[tplID] = append(inboundNodesByTemplate[tplID], ni.NodeID)
	}
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	nodeByID := map[int64]*store.Node{}
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	out := make([]*XrayTemplateInfo, 0, len(effective))
	for _, t := range effective {
		builtin := xrayconf.IsBuiltinPreset(t.ID)
		_, overridden := byID[t.ID]
		out = append(out, buildXrayTemplateInfo(t, builtin, builtin && overridden, nodeConfigs, inboundNodesByTemplate[t.ID], nodeByID))
	}
	return out, nil
}

// GetXrayTemplate loads a single built-in or custom XrayTemplate by ID.
func (s *Service) GetXrayTemplate(ctx context.Context, id string) (*XrayTemplateInfo, error) {
	all, err := s.XrayTemplates(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range all {
		if t.ID == id {
			return t, nil
		}
	}
	return nil, ErrNotFound
}

func (s *Service) resolveXrayTemplateTx(ctx context.Context, q store.DBTX, id string) (*store.XrayTemplate, bool, error) {
	if stored, err := store.GetXrayTemplate(ctx, q, id); err == nil {
		return stored, xrayconf.IsBuiltinPreset(id), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	if preset, ok := xrayconf.GetBuiltinPreset(id); ok {
		return &store.XrayTemplate{
			ID:         preset.ID,
			Title:      preset.Title,
			Summary:    preset.Summary,
			ConfigJSON: preset.ConfigJSON,
			Ports:      preset.Ports,
			Version:    1,
		}, true, nil
	}
	return nil, false, ErrNotFound
}

func buildXrayTemplateInfo(
	t *store.XrayTemplate,
	builtin, overridden bool,
	nodeConfigs []*store.NodeXrayConfig,
	inboundNodeIDs []int64,
	nodeByID map[int64]*store.Node,
) *XrayTemplateInfo {
	portsBytes, _ := json.Marshal(t.Ports)
	tokens := xrayconf.UsedNodeTokens(t.ConfigJSON + "\n" + string(portsBytes))

	var needs xrayconf.NodeNeeds
	var warnings []string
	var inbounds []TemplateInboundSummary
	if doc, err := xrayconf.ParseConfigJSON(t.ConfigJSON); err == nil {
		needs = xrayconf.ComputeNodeNeeds(doc, t.Ports)
		warnings = xrayconf.CheckTemplateSecrets(doc)
		inbounds = extractTemplateInbounds(doc, t.Ports)
	}

	var client ProfileClient
	if t.ClientJSON != "" {
		_ = json.Unmarshal([]byte(t.ClientJSON), &client)
	}

	info := &XrayTemplateInfo{
		ID:         t.ID,
		Title:      t.Title,
		Summary:    t.Summary,
		ConfigJSON: t.ConfigJSON,
		Ports:      nonNilPortSlice(t.Ports),
		Client:     client,
		Needs:      needs,
		Tokens:     tokens,
		Inbounds:   inbounds,
		Version:    t.Version,
		Builtin:    builtin,
		Overridden: overridden,
		Nodes:      []TemplateNodeStatus{},
		Warnings:   warnings,
		UpdatedAt:  t.UpdatedAt,
	}

	addedNodes := map[int64]bool{}
	for _, nc := range nodeConfigs {
		if nc.TemplateID != t.ID {
			continue
		}
		n := nodeByID[nc.NodeID]
		if n == nil {
			continue
		}
		addedNodes[n.ID] = true
		curHash := xrayconf.ConfigContentHash(nc.ConfigJSON, nc.Ports)
		modified := nc.AppliedHash != "" && curHash != nc.AppliedHash
		outdated := nc.TemplateVersion > 0 && nc.TemplateVersion < t.Version
		info.NodesTotal++
		if outdated {
			info.NodesOutdated++
		}
		if modified {
			info.NodesModified++
		}
		info.Nodes = append(info.Nodes, TemplateNodeStatus{
			NodeID:         n.ID,
			NodeCode:       n.Code,
			NodeName:       n.Name,
			Flag:           xrayconf.CountryFlag(n.Country),
			AppliedVersion: nc.TemplateVersion,
			LatestVersion:  t.Version,
			Outdated:       outdated,
			Modified:       modified,
		})
	}
	for _, nodeID := range inboundNodeIDs {
		if addedNodes[nodeID] {
			continue
		}
		n := nodeByID[nodeID]
		if n == nil {
			continue
		}
		addedNodes[n.ID] = true
		info.NodesTotal++
		info.Nodes = append(info.Nodes, TemplateNodeStatus{
			NodeID:        n.ID,
			NodeCode:      n.Code,
			NodeName:      n.Name,
			Flag:          xrayconf.CountryFlag(n.Country),
			LatestVersion: t.Version,
			Combined:      true,
		})
	}
	sort.Slice(info.Nodes, func(i, j int) bool { return info.Nodes[i].NodeID < info.Nodes[j].NodeID })
	return info
}

func extractTemplateInbounds(doc map[string]any, ports []xrayconf.PortRule) []TemplateInboundSummary {
	var out []TemplateInboundSummary
	for _, raw := range anyList(doc["inbounds"]) {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		proto := str(in["protocol"])
		tag := strings.TrimSpace(str(in["tag"]))
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" {
			continue
		}
		listen := str(in["listen"])
		if listen == "" {
			listen = "0.0.0.0"
		}
		inboundPort := toInt(in["port"])
		port := inboundPort
		ss, _ := in["streamSettings"].(map[string]any)
		netw := str(ss["network"])
		if netw == "" || netw == "raw" {
			netw = "tcp"
		}
		sec := str(ss["security"])
		transports := xrayconf.Transports(in)
		var matchedPorts []xrayconf.PortRule
		for _, r := range ports {
			if r.Kind == xrayconf.RuleOpenPort && r.InboundTag == "" && inboundPort > 0 &&
				r.Port == inboundPort && xrayconf.IsPublicListen(listen) {
				proto := strings.ToLower(strings.TrimSpace(r.Proto))
				if slices.Contains(transports, firstNonEmpty(proto, "tcp")) {
					matchedPorts = append(matchedPorts, r)
				}
			}
			if r.InboundTag == tag {
				matchedPorts = append(matchedPorts, r)
				if r.Kind == xrayconf.RuleNginxTLS {
					sec = "nginx_tls"
					if r.Port > 0 {
						port = r.Port
					} else {
						port = 443
					}
				}
			}
		}
		// Include cert rules referenced via vynel:cert: in tlsSettings when copying an inbound.
		if ts, _ := ss["tlsSettings"].(map[string]any); ts != nil {
			if dom := certDomainFromTLS(ts); dom != "" {
				for _, r := range ports {
					if r.Kind == xrayconf.RuleCert && r.Domain == dom {
						matchedPorts = append(matchedPorts, r)
					}
				}
			}
		}
		prettyIn, _ := xrayconf.MarshalIndent(in)
		out = append(out, TemplateInboundSummary{
			Tag:         tag,
			Protocol:    proto,
			Network:     netw,
			Security:    sec,
			Port:        port,
			Listen:      listen,
			InboundJSON: string(prettyIn),
			Ports:       matchedPorts,
		})
	}
	return out
}

// CheckXrayTemplate validates a draft Xray template (config.json + PortRule list), builds a sample
// node render, and checks the generated nginx.conf with `nginx -t` when nginx is installed.
func (s *Service) CheckXrayTemplate(ctx context.Context, in XrayTemplateInput) (*XrayTemplateCheckResult, error) {
	doc, err := xrayconf.ParseConfigJSON(in.ConfigJSON)
	if err != nil {
		return nil, invalid("%v", err)
	}
	for _, sysKey := range xrayconf.SystemKeys {
		if _, exists := doc[sysKey]; exists {
			return nil, invalid("config.json: section %q is managed automatically by the panel; remove it", sysKey)
		}
	}
	rawInbounds := anyList(doc["inbounds"])
	if len(rawInbounds) == 0 {
		return nil, invalid("config.json must contain at least one inbound in \"inbounds\"")
	}
	seenTag := map[string]bool{}
	proxyCount := 0
	for i, item := range rawInbounds {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, invalid("inbounds[%d] must be an object", i)
		}
		tag := strings.TrimSpace(str(m["tag"]))
		if tag == "" {
			return nil, invalid("inbounds[%d]: \"tag\" is required so port rules and stats can reference it", i)
		}
		if seenTag[tag] {
			return nil, invalid("duplicate inbound tag %q in config.json", tag)
		}
		seenTag[tag] = true
		proto := str(m["protocol"])
		if proto == "" {
			return nil, invalid("inbound %q: \"protocol\" is required", tag)
		}
		if xrayconf.AcceptsClients(proto) {
			proxyCount++
		}
	}
	if proxyCount == 0 {
		return nil, invalid("config.json must contain at least one client inbound (vless, hysteria, trojan, vmess)")
	}

	ports := nonNilPortSlice(in.Ports)
	ruleProbs := xrayconf.ValidatePortRules(doc, ports)
	needs := xrayconf.ComputeNodeNeeds(doc, ports)
	portsBytes, _ := json.Marshal(ports)
	tokens := xrayconf.UsedNodeTokens(in.ConfigJSON + "\n" + string(portsBytes))
	warnings := xrayconf.CheckTemplateSecrets(doc)

	res := &XrayTemplateCheckResult{
		Needs:        needs,
		Tokens:       tokens,
		Inbounds:     extractTemplateInbounds(doc, ports),
		Warnings:     warnings,
		RuleProblems: ruleProbs,
	}
	if len(ruleProbs) > 0 {
		return res, nil
	}

	// Trial sample build on SampleContext to verify BuildConfig and nginx -t.
	fallback, err := s.defaultBaseMap(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	bindings := map[string]xrayconf.InboundNodeBinding{}
	for tag, inMap := range xrayconf.InboundByTagMap(doc) {
		vals, _, err := xrayconf.EnsureInboundSecrets(inMap, nil)
		if err != nil {
			return nil, err
		}
		bindings[tag] = xrayconf.InboundNodeBinding{Enabled: true, Values: vals}
	}
	sampleCtx := xrayconf.SampleContext
	if sampleCtx.Domain == "" {
		sampleCtx.Domain = "nl.example.com"
	}
	if sampleCtx.ListenIP == "" {
		sampleCtx.ListenIP = "203.0.113.10"
	}
	compiled, err := xrayconf.RenderNodeDocument(in.ConfigJSON, ports, fallback, sampleCtx, bindings)
	if err != nil {
		return nil, invalid("sample render: %v", err)
	}
	if !hasNonEmptyLog(compiled.Base) {
		compiled.Base["log"] = XrayLog(DefaultXrayLog)
	}

	sampleNode := &store.Node{Code: sampleCtx.Code, Name: sampleCtx.Name, Country: sampleCtx.Country, Domain: sampleCtx.Domain}
	nSpec, nProbs, err := s.nginxSpecWithRules(ctx, sampleNode, compiled.Inbounds, compiled.Ports)
	if err != nil {
		return nil, invalid("nginx: %v", err)
	}
	if len(nProbs) > 0 {
		return nil, invalid("nginx: %s", strings.Join(nProbs, "; "))
	}
	nginxConf, err := nginxconf.Build(nSpec)
	if err != nil {
		return nil, invalid("nginx: %v", err)
	}
	if nginxConf != "" {
		if err := runNginxCheck(nginxConf); err != nil {
			return nil, invalid("nginx: %v", err)
		}
	}

	sampleUUID := "00000000-0000-4000-8000-000000000001"
	clients := map[string][]xrayconf.Client{}
	for idx, r := range compiled.Inbounds {
		if xrayconf.AcceptsClients(r.Protocol) {
			clients[r.Tag] = []xrayconf.Client{{Email: fmt.Sprintf("1.i%d", idx+1), ID: sampleUUID}}
		}
	}
	cfg, err := xrayconf.BuildConfig(xrayconf.NodeConfig{
		Base:     compiled.Base,
		Inbounds: compiled.Inbounds,
		Clients:  clients,
		APIAddr:  "127.0.0.1:" + strconv.Itoa(DefaultXrayAPIPort),
	})
	if err != nil {
		return nil, invalid("xray config: %v", err)
	}
	rawTest, _ := json.Marshal(cfg)
	prettyXray, _ := xrayconf.MarshalIndent(cfg)
	if nginxConf == "" {
		nginxConf = "# nginx is not used by this template"
	}
	res.SampleXray = string(prettyXray)
	res.SampleNginx = nginxConf
	res.RawXrayTest = rawTest
	return res, nil
}

// SaveXrayTemplate creates or updates an XrayTemplate after validating config.json, port rules, and nginx.
func (s *Service) SaveXrayTemplate(ctx context.Context, actor Actor, id string, in XrayTemplateInput, create bool) (*XrayTemplateInfo, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return nil, InField("title", invalid("template title is required"))
	}
	slug := strings.TrimSpace(id)
	if slug == "" {
		slug = strings.TrimSpace(in.ID)
	}
	if slug == "" && create {
		slug = slugifyTemplateTitle(in.Title)
	}
	if !templateSlugRe.MatchString(slug) {
		return nil, InField("id", invalid("template id must use lowercase latin letters, digits, '-' or '_'"))
	}

	chk, err := s.CheckXrayTemplate(ctx, in)
	if err != nil {
		return nil, err
	}
	if len(chk.RuleProblems) > 0 {
		return nil, invalid("port rule #%d: %s", chk.RuleProblems[0].Index+1, chk.RuleProblems[0].Message)
	}

	// Pretty-print canonical config.json before storing.
	doc, err := xrayconf.ParseConfigJSON(in.ConfigJSON)
	if err != nil {
		return nil, invalid("%v", err)
	}
	prettyCfg, err := xrayconf.MarshalIndent(doc)
	if err != nil {
		return nil, err
	}

	var clientRaw string
	if in.Client != nil {
		if raw, err := encodeClient(*in.Client); err != nil {
			return nil, err
		} else {
			clientRaw = raw
		}
	}

	err = s.mutate(ctx, change{
		actor:  actor,
		action: "xray_template.save",
		entity: "xray_template",
		event:  EvProfileChanged,
		diff:   map[string]any{"id": slug, "title": in.Title},
	}, func(q store.DBTX) error {
		if create {
			if err := requireNewTemplateID(ctx, q, slug); err != nil {
				return err
			}
		}
		if in.Client == nil && !create {
			if prev, gErr := store.GetXrayTemplate(ctx, q, slug); gErr == nil {
				clientRaw = prev.ClientJSON
			}
		}
		initialVer := 1
		if xrayconf.IsBuiltinPreset(slug) {
			initialVer = 2
		}
		row := &store.XrayTemplate{
			ID:         slug,
			Title:      in.Title,
			Summary:    strings.TrimSpace(in.Summary),
			ConfigJSON: string(prettyCfg),
			Ports:      nonNilPortSlice(in.Ports),
			ClientJSON: clientRaw,
			Version:    initialVer,
		}
		return store.SaveXrayTemplate(ctx, q, row)
	})
	if err != nil {
		return nil, err
	}
	return s.GetXrayTemplate(ctx, slug)
}

// DeleteXrayTemplate deletes a custom XrayTemplate, or restores a built-in preset when overridden.
func (s *Service) DeleteXrayTemplate(ctx context.Context, actor Actor, id string) error {
	id = strings.TrimSpace(id)
	isBuiltin := xrayconf.IsBuiltinPreset(id)
	return s.mutate(ctx, change{
		actor:  actor,
		action: "xray_template.delete",
		entity: "xray_template",
		event:  EvProfileChanged,
		diff:   map[string]string{"id": id},
	}, func(q store.DBTX) error {
		if err := store.DeleteXrayTemplate(ctx, q, id); err != nil {
			if isBuiltin && errors.Is(err, store.ErrNotFound) {
				return invalid("built-in template %s cannot be deleted", id)
			}
			return err
		}
		if !isBuiltin {
			if err := store.DeleteAccessRulesByTemplate(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// AnalyzeXrayConfig parses and cleans a pasted Xray config.json (or single inbound JSON).
func (s *Service) AnalyzeXrayConfig(_ context.Context, raw string, forTemplate bool) (*xrayconf.AnalyzedConfig, error) {
	res, err := xrayconf.AnalyzeConfig(raw, forTemplate)
	if err != nil {
		return nil, invalid("%v", err)
	}
	return res, nil
}

func runNginxCheck(conf string) error {
	if conf == "" {
		return nil
	}
	if _, err := os.Stat(NginxCheckBin); err != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return nginx.Check(cctx, NginxCheckBin, conf)
}

func slugifyTemplateTitle(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case r >= 'а' && r <= 'я' || r == 'ё':
			tr := translitRu(r)
			if tr != "" {
				b.WriteString(tr)
				lastDash = false
			}
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = fmt.Sprintf("tpl-%d", time.Now().Unix()%100000)
	}
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func translitRu(r rune) string {
	switch r {
	case 'а':
		return "a"
	case 'б':
		return "b"
	case 'в':
		return "v"
	case 'г':
		return "g"
	case 'д':
		return "d"
	case 'е', 'ё', 'э':
		return "e"
	case 'ж':
		return "zh"
	case 'з':
		return "z"
	case 'и', 'й', 'ы':
		return "i"
	case 'к':
		return "k"
	case 'л':
		return "l"
	case 'м':
		return "m"
	case 'н':
		return "n"
	case 'о':
		return "o"
	case 'п':
		return "p"
	case 'р':
		return "r"
	case 'с':
		return "s"
	case 'т':
		return "t"
	case 'у':
		return "u"
	case 'ф':
		return "f"
	case 'х':
		return "kh"
	case 'ц':
		return "ts"
	case 'ч':
		return "ch"
	case 'ш':
		return "sh"
	case 'щ':
		return "shch"
	case 'ю':
		return "yu"
	case 'я':
		return "ya"
	}
	return ""
}

func nonNilPortSlice(ps []xrayconf.PortRule) []xrayconf.PortRule {
	if ps == nil {
		return []xrayconf.PortRule{}
	}
	return ps
}

func requireNewTemplateID(ctx context.Context, q store.DBTX, slug string) error {
	if xrayconf.IsBuiltinPreset(slug) {
		return fmt.Errorf("%w: built-in template %s already exists", ErrConflict, slug)
	}
	_, err := store.GetXrayTemplate(ctx, q, slug)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err == nil {
		return fmt.Errorf("%w: template %s already exists", ErrConflict, slug)
	}
	return err
}

func encodeClient(c ProfileClient) (string, error) {
	if !c.Custom {
		return "", nil
	}
	if err := CheckProfileClient(&c); err != nil {
		return "", err
	}
	b, err := json.Marshal(c)
	return string(b), err
}

var simpleDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?\.[a-z]{2,}$`)

func checkNodeDomain(d string) error {
	d = strings.ToLower(strings.TrimSpace(d))
	if !simpleDomainRe.MatchString(d) {
		return InField("domain", invalid("%q is not a valid domain", d))
	}
	return nil
}
