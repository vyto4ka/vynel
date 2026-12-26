package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/usertransfer"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// ErrNodeConfigChanged signals a concurrent change to the configuration being appended to.
var ErrNodeConfigChanged = errors.New("node configuration changed during apply; retry")

// SaveAsTemplateSpec optionally turns a pasted/edited node config into a reusable XrayTemplate.
type SaveAsTemplateSpec struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Replace bool   `json:"replace,omitempty"`
}

// InboundTemplateRef identifies which XrayTemplate an inbound in a manually edited config came from.
type InboundTemplateRef struct {
	TemplateID  string `json:"templateId"`
	TemplateTag string `json:"templateTag,omitempty"`
}

// NodeConfigApplyInput applies a template or raw config.json + PortRule list onto one node.
type NodeConfigApplyInput struct {
	TemplateID        string                        `json:"templateId,omitempty"`
	TemplateIDs       []string                      `json:"templateIds,omitempty"`
	Append            bool                          `json:"append,omitempty"`
	ConfigJSON        string                        `json:"configJson,omitempty"`
	Ports             []xrayconf.PortRule           `json:"ports,omitempty"`
	Client            *ProfileClient                `json:"client,omitempty"`
	Domain            *string                       `json:"domain,omitempty"`
	SaveAsTemplate    *SaveAsTemplateSpec           `json:"saveAsTemplate,omitempty"`
	ImportClients     bool                          `json:"importClients,omitempty"`
	GrantDefaultGroup bool                          `json:"grantDefaultGroup,omitempty"`
	DetachTemplate    bool                          `json:"detachTemplate,omitempty"`
	InboundTemplates  map[string]InboundTemplateRef `json:"inboundTemplates,omitempty"`
}

// PreviewInboundEndpoint shows one subscription endpoint that will be produced by a node config.
type PreviewInboundEndpoint struct {
	NodeInboundID int64          `json:"nodeInboundId,omitempty"`
	Tag           string         `json:"tag"`
	Protocol      string         `json:"protocol"`
	Network       string         `json:"network"`
	Security      string         `json:"security"`
	Address       string         `json:"address"`
	Port          int            `json:"port"`
	SNI           string         `json:"sni,omitempty"`
	Path          string         `json:"path,omitempty"`
	Remark        string         `json:"remark"`
	Enabled       bool           `json:"enabled"`
	Hidden        bool           `json:"hidden"`
	SampleLink    string         `json:"sampleLink,omitempty"`
	HostOverrides map[string]any `json:"hostOverrides,omitempty"`
	ListenAddrID  *int64         `json:"listenAddressId,omitempty"`
	EgressAddrID  *int64         `json:"egressAddressId,omitempty"`
	PortOverride  int            `json:"portOverride,omitempty"`
	HasRealityKey bool           `json:"hasRealityKey,omitempty"`
}

// RemovedInboundWarning warns when applying a new config will drop an existing inbound on the node.
type RemovedInboundWarning struct {
	ID        int64    `json:"id"`
	Tag       string   `json:"tag"`
	Cascades  []string `json:"cascades,omitempty"`
	Balancers []string `json:"balancers,omitempty"`
}

// NodeConfigPreviewResult is the "what will happen on the node" preview before applying.
type NodeConfigPreviewResult struct {
	TemplateID       string                     `json:"templateId,omitempty"`
	TemplateTitle    string                     `json:"templateTitle,omitempty"`
	TemplateVersion  int                        `json:"templateVersion,omitempty"`
	NodeDomain       string                     `json:"nodeDomain"`
	ConfigJSON       string                     `json:"configJson"`
	PreviousConfig   string                     `json:"previousConfig,omitempty"`
	Ports            []xrayconf.PortRule        `json:"ports"`
	Needs            xrayconf.NodeNeeds         `json:"needs"`
	Checklist        []WizardStep               `json:"checklist"`
	CompiledXray     string                     `json:"compiledXray"`
	CompiledNginx    string                     `json:"compiledNginx"`
	Inbounds         []PreviewInboundEndpoint   `json:"inbounds"`
	InternalInbounds []string                   `json:"internalInbounds,omitempty"`
	AddedTags        []string                   `json:"addedTags,omitempty"`
	KeptTags         []string                   `json:"keptTags,omitempty"`
	RemovedInbounds  []RemovedInboundWarning    `json:"removedInbounds,omitempty"`
	ExtractedClients []xrayconf.ExtractedClient `json:"extractedClients,omitempty"`
	Notes            []string                   `json:"notes,omitempty"`
	RuleProblems     []xrayconf.RuleProblem     `json:"ruleProblems,omitempty"`
	PortRuleIndexes  []int                      `json:"portRuleIndexes,omitempty"`
	Problems         []string                   `json:"problems,omitempty"`
	Blocked          bool                       `json:"blocked,omitempty"`
	RawXrayForTest   []byte                     `json:"-"`
	source           *resolvedApplySource
	xrayBuildErr     error
	hasNginxConfig   bool
	previousInbounds []*store.NodeInbound
	fleetLayout      fleetNodeLayout
}

// NodeXrayConfigDetail is the full node config inspector payload for GET /api/nodes/{id}/xray-config.
type NodeXrayConfigDetail struct {
	NodeID                int64                    `json:"nodeId"`
	HasConfig             bool                     `json:"hasConfig"`
	NodeDomain            string                   `json:"nodeDomain"`
	ConfigJSON            string                   `json:"configJson"`
	Ports                 []xrayconf.PortRule      `json:"ports"`
	Client                ProfileClient            `json:"client"`
	TemplateID            string                   `json:"templateId,omitempty"`
	TemplateTitle         string                   `json:"templateTitle,omitempty"`
	TemplateIDs           []string                 `json:"templateIds,omitempty"`
	TemplateTitles        []string                 `json:"templateTitles,omitempty"`
	TemplateVersion       int                      `json:"templateVersion,omitempty"`
	LatestTemplateVersion int                      `json:"latestTemplateVersion,omitempty"`
	TemplateOutdated      bool                     `json:"templateOutdated"`
	Modified              bool                     `json:"modified"`
	Needs                 xrayconf.NodeNeeds       `json:"needs"`
	Tokens                []string                 `json:"tokens"`
	Checklist             []WizardStep             `json:"checklist"`
	Inbounds              []PreviewInboundEndpoint `json:"inbounds"`
	InternalInbounds      []string                 `json:"internalInbounds,omitempty"`
	CompiledXray          string                   `json:"compiledXray"`
	CompiledNginx         string                   `json:"compiledNginx"`
	Problems              []string                 `json:"problems,omitempty"`
	Revision              string                   `json:"revision"`
	AppliedRevision       string                   `json:"appliedRevision"`
	LastError             string                   `json:"lastError"`
}

// FleetUpdateNodeDiff describes one node affected by updating nodes from an edited XrayTemplate.
type FleetUpdateNodeDiff struct {
	NodeID         int64               `json:"nodeId"`
	NodeCode       string              `json:"nodeCode"`
	NodeName       string              `json:"nodeName"`
	Flag           string              `json:"flag"`
	AppliedVersion int                 `json:"appliedVersion"`
	LatestVersion  int                 `json:"latestVersion"`
	Outdated       bool                `json:"outdated"`
	Modified       bool                `json:"modified"`
	OldConfigJSON  string              `json:"oldConfigJson"`
	NewConfigJSON  string              `json:"newConfigJson"`
	OldPorts       []xrayconf.PortRule `json:"oldPorts"`
	NewPorts       []xrayconf.PortRule `json:"newPorts"`
}

// FleetUpdatePreview is returned before running a bulk template update across nodes.
type FleetUpdatePreview struct {
	TemplateID    string                `json:"templateId"`
	TemplateTitle string                `json:"templateTitle"`
	LatestVersion int                   `json:"latestVersion"`
	Nodes         []FleetUpdateNodeDiff `json:"nodes"`
}

// FleetUpdateResult summarizes which nodes were updated or skipped during a fleet update.
type FleetUpdateResult struct {
	Updated []string `json:"updated"`
	Skipped []string `json:"skipped"`
}

// NodeConfigSummary provides fast template/config status badges for node cards.
type NodeConfigSummary struct {
	HasConfig        bool
	TemplateID       string
	TemplateTitle    string
	TemplateIDs      []string
	TemplateTitles   []string
	TemplateVersion  int
	LatestVersion    int
	TemplateOutdated bool
	ConfigModified   bool
}

// NodeConfigSummaries returns per-node config and template status badges in one batch query.
func (s *Service) NodeConfigSummaries(ctx context.Context) (map[int64]NodeConfigSummary, error) {
	q := s.st.DB
	configs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return nil, err
	}
	storedTpls, err := store.ListXrayTemplates(ctx, q)
	if err != nil {
		return nil, err
	}
	allInbounds, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return nil, err
	}
	effective := allEffectiveXrayTemplates(storedTpls)
	tplMeta := xrayTemplateMetaMap(effective)
	resolvedTpls := resolveInboundTemplateIDs(effective, configs, allInbounds)
	nisByNode := make(map[int64][]*store.NodeInbound, len(configs))
	for _, ni := range allInbounds {
		nisByNode[ni.NodeID] = append(nisByNode[ni.NodeID], ni)
	}

	out := make(map[int64]NodeConfigSummary, len(configs))
	for _, nc := range configs {
		meta := tplMeta[nc.TemplateID]
		curHash := xrayconf.ConfigContentHash(nc.ConfigJSON, nc.Ports)
		modified := nc.AppliedHash != "" && curHash != nc.AppliedHash
		outdated := meta.version > 0 && nc.TemplateVersion > 0 && nc.TemplateVersion < meta.version
		tplIDs, tplTitles := resolveNodeTemplateList(nc, nisByNode[nc.NodeID], resolvedTpls, tplMeta)
		out[nc.NodeID] = NodeConfigSummary{
			HasConfig:        true,
			TemplateID:       nc.TemplateID,
			TemplateTitle:    meta.title,
			TemplateIDs:      tplIDs,
			TemplateTitles:   tplTitles,
			TemplateVersion:  nc.TemplateVersion,
			LatestVersion:    meta.version,
			TemplateOutdated: outdated,
			ConfigModified:   modified,
		}
	}
	return out, nil
}

func (s *Service) defaultBaseMap(ctx context.Context, q store.DBTX) (map[string]any, error) {
	b, err := store.GetBaseConfig(ctx, q, nil)
	raw := xrayconf.DefaultBaseJSON
	if err == nil && strings.TrimSpace(b.JSON) != "" {
		raw = b.JSON
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return xrayconf.ParseBase(raw)
}

func (s *Service) compileNodeConfigDoc(
	ctx context.Context,
	q store.DBTX,
	node *store.Node,
	nc *store.NodeXrayConfig,
	addrs []*store.Address,
	nis []*store.NodeInbound,
	includeDisabled bool,
) (*xrayconf.CompiledDocument, error) {
	fallback, err := s.defaultBaseMap(ctx, q)
	if err != nil {
		return nil, err
	}
	return renderNodeConfigDoc(node, nc, addrs, nis, includeDisabled, fallback)
}

func renderNodeConfigDoc(
	node *store.Node,
	nc *store.NodeXrayConfig,
	addrs []*store.Address,
	nis []*store.NodeInbound,
	includeDisabled bool,
	fallback map[string]any,
) (*xrayconf.CompiledDocument, error) {
	addrByID := map[int64]string{}
	var primaryIP string
	for _, a := range addrs {
		addrByID[a.ID] = a.IP
		if primaryIP == "" && a.IsPrimary && a.OnInterface {
			primaryIP = a.IP
		}
	}
	if primaryIP == "" {
		for _, a := range addrs {
			if a.OnInterface {
				primaryIP = a.IP
				break
			}
		}
	}
	if primaryIP == "" && len(addrs) > 0 {
		primaryIP = addrs[0].IP
	}

	bindings := map[string]xrayconf.InboundNodeBinding{}
	for _, ni := range nis {
		b := xrayconf.InboundNodeBinding{
			Enabled:      ni.Enabled || includeDisabled,
			PortOverride: ni.PortOverride,
			Values:       ni.Values,
		}
		if ni.ListenAddressID != nil {
			b.ListenIP = addrByID[*ni.ListenAddressID]
		}
		if ni.EgressAddressID != nil {
			b.EgressIP = addrByID[*ni.EgressAddressID]
		}
		if ni.Host != nil {
			if f, ok := ni.Host["flow"]; ok && f != nil {
				fs := str(f)
				b.FlowOverride = &fs
			}
		}
		bindings[ni.Tag] = b
	}

	nctx := xrayconf.NodeContext{
		Code:     node.Code,
		Name:     node.Name,
		Country:  node.Country,
		Domain:   node.Domain,
		ListenIP: primaryIP,
	}
	return xrayconf.RenderNodeDocument(nc.ConfigJSON, nc.Ports, fallback, nctx, bindings)
}

// GetNodeXrayConfig returns the full editable Xray config + sidecar ports + live checklist + endpoints
// for a single node (working seamlessly even if the node has no config yet).
func (s *Service) GetNodeXrayConfig(ctx context.Context, nodeID int64, includeSecrets bool) (*NodeXrayConfigDetail, error) {
	q := s.st.DB
	node, err := store.GetNode(ctx, q, nodeID)
	if err != nil {
		return nil, err
	}
	addrs, err := store.ListAddresses(ctx, q, nodeID)
	if err != nil {
		return nil, err
	}
	nis, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
	if err != nil {
		return nil, err
	}
	nc, err := store.GetNodeConfig(ctx, q, nodeID)
	if errors.Is(err, store.ErrNotFound) {
		// Node has no config yet (or has unmigrated legacy inbounds).
		if len(nis) > 0 {
			if mErr := s.MigrateLegacyToNodeConfigs(ctx); mErr == nil {
				nc, err = store.GetNodeConfig(ctx, q, nodeID)
				nis, _ = store.ListNodeInbounds(ctx, q, nodeID, 0)
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			return &NodeXrayConfigDetail{
				NodeID:          node.ID,
				HasConfig:       false,
				NodeDomain:      node.Domain,
				ConfigJSON:      "",
				Ports:           []xrayconf.PortRule{},
				Checklist:       []WizardStep{},
				Inbounds:        []PreviewInboundEndpoint{},
				Tokens:          []string{},
				CompiledXray:    "",
				CompiledNginx:   "# no config applied to this node yet",
				Revision:        node.DesiredHash,
				AppliedRevision: node.AppliedHash,
				LastError:       node.LastError,
			}, nil
		}
	}
	if err != nil {
		return nil, err
	}

	storedTpls, err := store.ListXrayTemplates(ctx, q)
	if err != nil {
		return nil, err
	}
	effective := allEffectiveXrayTemplates(storedTpls)
	tplMeta := xrayTemplateMetaMap(effective)
	resolvedTpls := resolveInboundTemplateIDs(effective, []*store.NodeXrayConfig{nc}, nis)
	tplIDs, tplTitles := resolveNodeTemplateList(nc, nis, resolvedTpls, tplMeta)

	var tplTitle string
	var latestVer int
	if nc.TemplateID != "" {
		meta := tplMeta[nc.TemplateID]
		tplTitle = meta.title
		latestVer = meta.version
	}
	curHash := xrayconf.ConfigContentHash(nc.ConfigJSON, nc.Ports)
	modified := nc.AppliedHash != "" && curHash != nc.AppliedHash
	outdated := latestVer > 0 && nc.TemplateVersion > 0 && nc.TemplateVersion < latestVer

	portsBytes, _ := json.Marshal(nc.Ports)
	tokens := xrayconf.UsedNodeTokens(nc.ConfigJSON + "\n" + string(portsBytes))

	var needs xrayconf.NodeNeeds
	if doc, pErr := xrayconf.ParseConfigJSON(nc.ConfigJSON); pErr == nil {
		needs = xrayconf.ComputeNodeNeeds(doc, nc.Ports)
	}
	checklist := s.evaluateNodeNeedsChecklist(ctx, node, addrs, needs)

	var client ProfileClient
	if nc.ClientJSON != "" {
		_ = json.Unmarshal([]byte(nc.ClientJSON), &client)
	}

	compiledView, err := s.CompiledNodeConfig(ctx, nodeID, includeSecrets)
	if err != nil {
		return nil, err
	}
	ds, _ := s.DesiredState(ctx, nodeID)
	var problems []string
	if ds != nil {
		problems = ds.Problems
	}

	endpoints, internalTags := s.buildNodeInboundEndpoints(ctx, q, node, nc, addrs, nis)

	return &NodeXrayConfigDetail{
		NodeID:                node.ID,
		HasConfig:             true,
		NodeDomain:            node.Domain,
		ConfigJSON:            nc.ConfigJSON,
		Ports:                 nonNilPortSlice(nc.Ports),
		Client:                client,
		TemplateID:            nc.TemplateID,
		TemplateTitle:         tplTitle,
		TemplateIDs:           tplIDs,
		TemplateTitles:        tplTitles,
		TemplateVersion:       nc.TemplateVersion,
		LatestTemplateVersion: latestVer,
		TemplateOutdated:      outdated,
		Modified:              modified,
		Needs:                 needs,
		Tokens:                tokens,
		Checklist:             checklist,
		Inbounds:              endpoints,
		InternalInbounds:      internalTags,
		CompiledXray:          compiledView.XrayConfig,
		CompiledNginx:         compiledView.NginxConfig,
		Problems:              problems,
		Revision:              compiledView.Revision,
		AppliedRevision:       compiledView.AppliedRevision,
		LastError:             compiledView.LastError,
	}, nil
}

func (s *Service) buildNodeInboundEndpoints(
	ctx context.Context,
	q store.DBTX,
	node *store.Node,
	nc *store.NodeXrayConfig,
	addrs []*store.Address,
	nis []*store.NodeInbound,
) ([]PreviewInboundEndpoint, []string) {
	compiled, err := s.compileNodeConfigDoc(ctx, q, node, nc, addrs, nis, true)
	if err != nil {
		return []PreviewInboundEndpoint{}, nil
	}
	niByTag := map[string]*store.NodeInbound{}
	for _, ni := range nis {
		niByTag[ni.Tag] = ni
	}
	subCount := 0
	for _, r := range compiled.Inbounds {
		ni := niByTag[r.Tag]
		if (ni == nil || ni.Enabled) && !xrayconf.IsInternalInbound(r.Inbound, compiled.Ports) {
			subCount++
		}
	}

	sampleUUID := s.samplePreviewUUID(ctx, q)
	var endpoints []PreviewInboundEndpoint
	var internalTags []string

	for _, r := range compiled.Inbounds {
		if xrayconf.IsInternalInbound(r.Inbound, compiled.Ports) {
			internalTags = append(internalTags, r.Tag)
			continue
		}
		ni := niByTag[r.Tag]
		enabled := true
		var hostOv map[string]any
		var niID int64
		var listenID, egressID *int64
		var portOv int
		hasRealityKey := false
		if ni != nil {
			niID = ni.ID
			enabled = ni.Enabled
			hostOv = ni.Host
			listenID = ni.ListenAddressID
			egressID = ni.EgressAddressID
			portOv = ni.PortOverride
			if pk, _ := ni.Values[xrayconf.TokRealityPrivateKey].(string); pk != "" {
				hasRealityKey = true
			}
		}
		fallbackIP := nodePrimaryOrListenIP(ni, addrs)
		h, hErr := DeriveHostFromInbound(node, fallbackIP, r, compiled.Ports, subCount, nc.ClientForInbound(r.Tag), hostOv)
		ep := PreviewInboundEndpoint{
			NodeInboundID: niID,
			Tag:           r.Tag,
			Protocol:      r.Protocol,
			Network:       h.Network,
			Security:      h.Security,
			Address:       h.Address,
			Port:          h.Port,
			SNI:           h.SNI,
			Path:          h.Path,
			Remark:        h.Remark,
			Enabled:       enabled,
			Hidden:        h.Hidden,
			HostOverrides: hostOv,
			ListenAddrID:  listenID,
			EgressAddrID:  egressID,
			PortOverride:  portOv,
			HasRealityKey: hasRealityKey,
		}
		if hErr == nil {
			ep.SampleLink = HostLink(h, sampleUUID)
		}
		endpoints = append(endpoints, ep)
	}
	return endpoints, internalTags
}

func (s *Service) samplePreviewUUID(ctx context.Context, q store.DBTX) string {
	users, err := store.ListUsers(ctx, q, store.UserFilter{Limit: 1})
	if err == nil && len(users) > 0 && users[0].UUID != "" {
		return users[0].UUID
	}
	return "00000000-0000-4000-8000-000000000001"
}

func (s *Service) evaluateNodeNeedsChecklist(
	ctx context.Context,
	node *store.Node,
	addrs []*store.Address,
	needs xrayconf.NodeNeeds,
) []WizardStep {
	if node.Manual {
		return []WizardStep{{
			Key:    "manual",
			Title:  "Manual node: check ports, DNS and sysctl on the server yourself",
			State:  StepSkip,
			Detail: "the panel manages only the Xray config",
		}}
	}
	var wantIPs []string
	for _, a := range addrs {
		wantIPs = append(wantIPs, a.IP)
	}
	vals := xrayconf.NodeTokenValues(xrayconf.NodeContext{
		Code:    node.Code,
		Name:    node.Name,
		Country: node.Country,
		Domain:  node.Domain,
	})

	steps := make([]WizardStep, 0, len(needs.Ports)+len(needs.Domains)+2)
	if needs.NeedsDomain && strings.TrimSpace(node.Domain) == "" {
		steps = append(steps, WizardStep{
			Key:    "domain",
			Title:  "Node domain ($NODE_DOMAIN)",
			State:  StepFail,
			Detail: "the node has no domain — enter a domain pointing to this server's IP",
		})
	}

	seenDom := map[string]bool{}
	for _, rawDom := range needs.Domains {
		dom := strings.TrimSpace(xrayconf.ExpandNodeTokensString(rawDom, vals))
		if dom == "" || seenDom[dom] {
			continue
		}
		seenDom[dom] = true
		detail, state := "", StepOK
		lctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		ips, lerr := Resolver.LookupHost(lctx, dom)
		cancel()
		switch {
		case lerr != nil:
			detail, state = dom+" is not found in DNS: add an A record to the server’s IP", StepFail
		case len(wantIPs) > 0 && !containsAny(ips, wantIPs):
			detail, state = dom+" → "+strings.Join(ips, ", ")+", but the server has "+strings.Join(wantIPs, ", ")+" (in Cloudflare the cloud must be grey)", StepFail
		default:
			detail = dom + " → " + strings.Join(ips, ", ")
		}
		steps = append(steps, WizardStep{
			Key:    "dns " + dom,
			Title:  "A-запись " + dom + " → IP сервера",
			State:  state,
			Detail: detail,
		})
	}

	for _, pn := range needs.Ports {
		pStr := strconv.Itoa(pn.Port) + "/" + pn.Proto
		title := "Port " + pStr + " is free on the server and open in the firewall"
		if pn.Reason != "" {
			title += " (" + pn.Reason + ")"
		}
		steps = append(steps, WizardStep{
			Key:    "port " + pStr,
			Title:  title,
			State:  StepSkip,
			Detail: "check on the server: ss -ltnup | grep :" + strconv.Itoa(pn.Port),
		})
	}

	if len(needs.Sysctl) > 0 {
		steps = append(steps, WizardStep{
			Key:    "sysctl",
			Title:  "sysctl: " + strings.Join(needs.Sysctl, ", "),
			State:  StepSkip,
			Detail: "the vynel installer enables them itself; with your own setup, do it manually",
		})
	}
	return steps
}

// PreviewNodeConfigApply computes the complete preview ("what will be on the node") for applying
// a template or raw config.json onto nodeID without modifying the database.
func (s *Service) PreviewNodeConfigApply(
	ctx context.Context,
	nodeID int64,
	in NodeConfigApplyInput,
	includeSecrets bool,
) (*NodeConfigPreviewResult, error) {
	return s.previewNodeConfigApply(ctx, nodeID, in, includeSecrets, true)
}

func (s *Service) previewNodeConfigApply(ctx context.Context, nodeID int64, in NodeConfigApplyInput, includeSecrets, includeDetails bool) (*NodeConfigPreviewResult, error) {
	q := s.st.DB
	nodeCp, err := store.GetNode(ctx, q, nodeID)
	if err != nil {
		return nil, err
	}
	node := *nodeCp
	if in.Domain != nil {
		if d := strings.ToLower(strings.TrimSpace(*in.Domain)); d != "" {
			if err := checkNodeDomain(d); err != nil {
				return nil, err
			}
			node.Domain = d
		}
	}

	prev, err := store.GetNodeConfig(ctx, q, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	var prevCfg string
	if prev != nil {
		prevCfg = prev.ConfigJSON
	}

	existingNIs, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
	if err != nil {
		return nil, err
	}
	resolved, err := s.resolveApplySource(ctx, q, prev, existingNIs, in)
	if err != nil {
		return nil, err
	}

	doc, err := xrayconf.ParseConfigJSON(resolved.configJSON)
	if err != nil {
		return nil, invalid("%v", err)
	}
	for _, sysKey := range xrayconf.SystemKeys {
		delete(doc, sysKey)
	}
	prettyCfg, err := xrayconf.MarshalIndent(doc)
	if err != nil {
		return nil, err
	}
	resolved.configJSON = string(prettyCfg)

	ruleProbs := xrayconf.ValidatePortRules(doc, resolved.ports)
	needs := xrayconf.ComputeNodeNeeds(doc, resolved.ports)

	addrs, err := store.ListAddresses(ctx, q, nodeID)
	if err != nil {
		return nil, err
	}
	res := &NodeConfigPreviewResult{
		TemplateID:       resolved.templateID,
		TemplateTitle:    resolved.templateTitle,
		TemplateVersion:  resolved.templateVersion,
		NodeDomain:       node.Domain,
		ConfigJSON:       resolved.configJSON,
		PreviousConfig:   prevCfg,
		Ports:            resolved.ports,
		Needs:            needs,
		ExtractedClients: resolved.extractedClients,
		Notes:            resolved.notes,
		RuleProblems:     ruleProbs,
		PortRuleIndexes:  resolved.portRuleIndexes,
		Blocked:          len(ruleProbs) > 0,
		source:           resolved,
		previousInbounds: existingNIs,
	}
	if includeDetails {
		res.Checklist = s.evaluateNodeNeedsChecklist(ctx, &node, addrs, needs)
	}
	if len(ruleProbs) > 0 {
		return res, nil
	}

	// Simulate in-place node_inbounds sync (reusing existing keys/bindings, generating temporary keys for new Reality inbounds).
	existingByTag := map[string]*store.NodeInbound{}
	for _, ni := range existingNIs {
		existingByTag[ni.Tag] = ni
	}

	var simulatedNIs []*store.NodeInbound
	newTagSet := map[string]bool{}
	for idx, raw := range anyList(doc["inbounds"]) {
		inMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		proto := str(inMap["protocol"])
		tag := strings.TrimSpace(str(inMap["tag"]))
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" || !xrayconf.AcceptsClients(proto) {
			continue
		}
		newTagSet[tag] = true
		if prevNI, exists := existingByTag[tag]; exists {
			res.KeptTags = append(res.KeptTags, tag)
			vals, _, err := xrayconf.EnsureInboundSecrets(inMap, prevNI.Values)
			if err != nil {
				return nil, err
			}
			cp := *prevNI
			cp.Values = vals
			simulatedNIs = append(simulatedNIs, &cp)
		} else {
			res.AddedTags = append(res.AddedTags, tag)
			vals, _, err := xrayconf.EnsureInboundSecrets(inMap, nil)
			if err != nil {
				return nil, err
			}
			simulatedNIs = append(simulatedNIs, &store.NodeInbound{
				NodeID:  node.ID,
				Tag:     tag,
				Enabled: true,
				Sort:    int64(idx),
				Values:  vals,
				Host:    map[string]any{},
			})
		}
	}

	if includeDetails {
		cascades, err := store.ListCascades(ctx, q)
		if err != nil {
			return nil, err
		}
		balancers, err := store.ListBalancers(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, oldNI := range existingNIs {
			if !newTagSet[oldNI.Tag] {
				w := RemovedInboundWarning{ID: oldNI.ID, Tag: oldNI.Tag}
				droppedCascades := map[int64]bool{}
				for _, c := range cascades {
					if c.EntryInboundID == oldNI.ID || c.ExitInboundID == oldNI.ID {
						w.Cascades = append(w.Cascades, c.Name)
						droppedCascades[c.ID] = true
					}
				}
				for _, b := range balancers {
					for _, m := range b.Members {
						if (m.NodeInboundID != nil && *m.NodeInboundID == oldNI.ID) ||
							(m.CascadeID != nil && droppedCascades[*m.CascadeID]) {
							w.Balancers = append(w.Balancers, b.Name)
							break
						}
					}
				}
				res.RemovedInbounds = append(res.RemovedInbounds, w)
			}
		}
	}

	draftNC := &store.NodeXrayConfig{
		NodeID:          node.ID,
		ConfigJSON:      resolved.configJSON,
		Ports:           resolved.ports,
		ClientJSON:      resolved.clientJSON,
		InboundClients:  resolved.inboundClients,
		TemplateID:      resolved.templateID,
		TemplateVersion: resolved.templateVersion,
	}

	if includeDetails {
		res.Inbounds, res.InternalInbounds = s.buildNodeInboundEndpoints(ctx, q, &node, draftNC, addrs, simulatedNIs)
	}

	fallback, err := s.defaultBaseMap(ctx, q)
	if err != nil {
		return nil, err
	}
	compiled, err := renderNodeConfigDoc(&node, draftNC, addrs, simulatedNIs, false, fallback)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if !includeDetails {
		// Web planning uses the settings cache. Discard the snapshot if a refresh or
		// invalidation could make it read settings from more than one revision.
		settings, err := s.settingsMap(ctx)
		if err != nil {
			return nil, err
		}
		s.cache.mu.Lock()
		settingsGen, settingsAt := s.cache.gen, s.cache.settingsAt
		s.cache.mu.Unlock()
		res.fleetLayout = newFleetNodeLayout(nodeCp, addrs, settings, fallback)
		defer func() {
			s.cache.mu.Lock()
			defer s.cache.mu.Unlock()
			if s.cache.gen != settingsGen || s.cache.settingsAt != settingsAt || s.cache.settingsG != settingsGen ||
				!reflect.DeepEqual(s.cache.settings, settings) {
				res.fleetLayout.settings = nil
			}
		}()
	}
	if !hasNonEmptyLog(compiled.Base) {
		logLevel, err := s.nodeSetting(ctx, SettingXrayLog, node.Code, DefaultXrayLog)
		if err != nil {
			return nil, err
		}
		compiled.Base["log"] = XrayLog(logLevel)
	}

	var problems []string
	if needs.NeedsDomain && strings.TrimSpace(node.Domain) == "" {
		problems = append(problems, "node domain is required for this configuration ($NODE_DOMAIN is empty)")
	}

	var nginxConf string
	if node.Domain != "" || !needs.NeedsDomain {
		var webProblems []string
		nginxConf, webProblems = s.planNodeConfigWeb(ctx, &node, compiled)
		problems = append(problems, webProblems...)
	}
	res.hasNginxConfig = nginxConf != ""
	if !res.hasNginxConfig {
		nginxConf = "# nginx is not configured for this node"
		if !node.Manual && !NodeUsesNginx(&node) {
			nginxConf = "# this node uses Caddy"
		}
	}
	res.CompiledNginx = nginxConf
	res.Problems = problems

	// Inject active users into compiled Xray preview so "what will be on the node" shows real clients.
	activeUsers, err := store.ListUsers(ctx, q, store.UserFilter{Status: store.StatusActive})
	if err != nil {
		return nil, err
	}
	clientsByTag := map[string][]xrayconf.Client{}
	for idx, r := range compiled.Inbounds {
		if !xrayconf.AcceptsClients(r.Protocol) {
			continue
		}
		niID := int64(idx + 1)
		if prev := existingByTag[r.Tag]; prev != nil {
			niID = prev.ID
		}
		cs := make([]xrayconf.Client, 0, len(activeUsers))
		for _, u := range activeUsers {
			cs = append(cs, xrayconf.Client{Email: InboundEmail(u.ID, niID), ID: u.UUID})
		}
		sort.Slice(cs, func(i, j int) bool { return cs[i].Email < cs[j].Email })
		clientsByTag[r.Tag] = cs
	}

	wp, err := s.planWarp(ctx, q, []*store.Node{&node})
	if err != nil {
		return nil, err
	}
	apiAddr, err := s.nodeXrayAPIAddr(ctx, node.Code)
	if err != nil {
		return nil, err
	}
	res.fleetLayout.warp = wp.configs[nodeID]

	cfg, err := buildNodeConfigForValidation(xrayconf.NodeConfig{
		Base:     compiled.Base,
		Inbounds: compiled.Inbounds,
		Clients:  clientsByTag,
		APIAddr:  apiAddr,
		Warp:     wp.configs[node.ID],
	})
	if err != nil {
		res.xrayBuildErr = err
		res.Problems = append(res.Problems, fmt.Sprintf("xray config: %v", err))
		res.Blocked = true
		return res, nil
	}
	rawTest, _ := json.Marshal(cfg)
	res.RawXrayForTest = rawTest

	if !includeSecrets {
		maskCompiledConfig(cfg)
	}
	prettyCompiled, _ := xrayconf.MarshalIndent(cfg)
	res.CompiledXray = string(prettyCompiled)
	res.Blocked = res.blockingProblem() != nil
	return res, nil
}

// Node-specific validation includes the panel-managed API listener alongside proxy inbounds.
func buildNodeConfigForValidation(cfg xrayconf.NodeConfig) (map[string]any, error) {
	apiHost, apiPortStr, _ := net.SplitHostPort(cfg.APIAddr)
	apiPort, _ := strconv.Atoi(apiPortStr)
	apiIP := net.ParseIP(apiHost)
	for _, r := range cfg.Inbounds {
		if apiPort <= 0 || toInt(r.Inbound["port"]) != apiPort || xrayconf.Transport(r.Inbound) != "tcp" {
			continue
		}
		listen := strings.TrimSpace(str(r.Inbound["listen"]))
		ip := net.ParseIP(listen)
		if listen == "" || listen == apiHost || ip.IsUnspecified() || ip.Equal(apiIP) {
			return nil, fmt.Errorf("inbound %s conflicts with the Xray API listener on %s", r.Tag, cfg.APIAddr)
		}
	}
	return xrayconf.BuildConfig(cfg)
}

// NodeUsesNginx reports whether the node gets an nginx plan: it can run nginx, or it never
// reported and gets nginx, the web server installed by default.
func NodeUsesNginx(n *store.Node) bool {
	unreported := n.LastSeenAt == nil && n.AgentVersion == "" &&
		len(n.Capabilities) == 0 && n.CaddyVersion == "" && n.NginxVersion == ""
	return n.Can(CapNginx) || unreported
}

func (s *Service) planNodeConfigWeb(ctx context.Context, n *store.Node, compiled *xrayconf.CompiledDocument) (string, []string) {
	if n.Manual {
		return "", nil
	}
	if NodeUsesNginx(n) {
		spec, problems, err := s.nginxSpecWithRules(ctx, n, compiled.Inbounds, compiled.Ports)
		if err != nil {
			return "", []string{"nginx: " + err.Error()}
		}
		conf, err := nginxconf.Build(spec)
		if err != nil {
			problems = append(problems, "nginx: "+err.Error())
		}
		return conf, problems
	}
	spec, problems, err := s.caddySpecWithRules(ctx, n, compiled.Inbounds, compiled.Ports)
	if err != nil {
		return "", []string{"caddy: " + err.Error()}
	}
	if _, err := caddyconf.Build(spec); err != nil {
		problems = append(problems, "caddy: "+err.Error())
	}
	return "", problems
}

// isBlockingWebProblem identifies layout conflicts that would drop a web/panel site or leave
// an inbound unreachable, while letting non-fatal warnings (like custom decoy fallback) pass.
func isBlockingWebProblem(p string) bool {
	return strings.HasPrefix(p, "nginx: ") ||
		strings.HasPrefix(p, "caddy: ") ||
		strings.Contains(p, "is taken by inbound") ||
		strings.Contains(p, "the site cannot share it") ||
		strings.Contains(p, "the site cannot hide behind it") ||
		strings.Contains(p, "shares port ") ||
		strings.Contains(p, "nginx needs 127.0.0.1:") ||
		strings.Contains(p, "Caddy needs 127.0.0.1:") ||
		strings.Contains(p, "which nginx needs for certificates") ||
		strings.Contains(p, "which Caddy needs for certificates")
}

type inboundTemplateSource struct {
	id  string
	tag string
}

type resolvedApplySource struct {
	templateID       string
	templateIDs      []string
	templateTitle    string
	templateVersion  int
	configJSON       string
	ports            []xrayconf.PortRule
	portRuleIndexes  []int
	clientJSON       string
	inboundClients   map[string]string
	extractedClients []xrayconf.ExtractedClient
	notes            []string
	detached         bool
	inboundSources   map[string]inboundTemplateSource
	previousConfig   *store.NodeXrayConfig
}

// Keep the base while any client inbound uses it. Otherwise document order selects the new base.
func normalizeNodeClientProfiles(doc map[string]any, base string, overrides map[string]string) (string, map[string]string) {
	if len(overrides) == 0 {
		return base, nil
	}
	var first string
	usesBase := false
	kept := make(map[string]string, len(overrides))
	for _, raw := range anyList(doc["inbounds"]) {
		inbound, _ := raw.(map[string]any)
		tag := strings.TrimSpace(str(inbound["tag"]))
		if tag == "" || !xrayconf.AcceptsClients(str(inbound["protocol"])) {
			continue
		}
		client, ok := overrides[tag]
		if !ok || client == base {
			usesBase = true
			continue
		}
		if len(kept) == 0 {
			first = client
		}
		kept[tag] = client
	}
	if !usesBase && len(kept) > 0 {
		base = first
		maps.DeleteFunc(kept, func(_, client string) bool { return client == base })
	}
	if len(kept) == 0 {
		return base, nil
	}
	return base, kept
}

func (s *Service) resolveApplySource(ctx context.Context, q store.DBTX, prev *store.NodeXrayConfig, existingNIs []*store.NodeInbound, in NodeConfigApplyInput) (*resolvedApplySource, error) {
	if in.Append && in.SaveAsTemplate != nil {
		return nil, invalid("cannot save as template when appending to a node configuration")
	}
	out := &resolvedApplySource{previousConfig: prev}
	templateIDs := []string{}
	seen := map[string]bool{}
	for _, id := range append([]string{in.TemplateID}, in.TemplateIDs...) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			templateIDs = append(templateIDs, id)
		}
	}
	out.templateIDs = templateIDs
	if in.Append {
		if prev != nil && prev.TemplateID != "" && seen[prev.TemplateID] {
			return nil, invalid("template %s is already applied to this node", prev.TemplateID)
		}
		for _, ni := range existingNIs {
			if seen[ni.TemplateID] {
				return nil, invalid("template %s is already applied to this node", ni.TemplateID)
			}
		}
	}
	var doc map[string]any
	if len(templateIDs) > 0 {
		tpl, _, err := s.resolveXrayTemplateTx(ctx, q, templateIDs[0])
		if err != nil {
			return nil, err
		}
		out.templateID = tpl.ID
		out.templateTitle = tpl.Title
		out.templateVersion = tpl.Version
		out.configJSON = tpl.ConfigJSON
		out.ports = append([]xrayconf.PortRule(nil), tpl.Ports...)
		out.clientJSON = tpl.ClientJSON
		if strings.TrimSpace(in.ConfigJSON) != "" {
			out.configJSON = in.ConfigJSON
		}
		if in.Ports != nil {
			out.ports = nonNilPortSlice(in.Ports)
		}
	} else {
		if strings.TrimSpace(in.ConfigJSON) == "" {
			return nil, invalid("either templateId or configJson is required")
		}
		analyzed, err := xrayconf.AnalyzeConfig(in.ConfigJSON, false)
		if err != nil {
			return nil, invalid("%v", err)
		}
		doc = analyzed.Doc
		out.configJSON = analyzed.ConfigJSON
		out.extractedClients = analyzed.Clients
		out.notes = analyzed.Notes
		if in.Ports != nil {
			out.ports = nonNilPortSlice(in.Ports)
		} else {
			out.ports = nonNilPortSlice(analyzed.Ports)
		}
	}
	// Appending to an empty node is a plain apply: keep the template link.
	out.detached = (in.Append && prev != nil) || len(templateIDs) > 1
	if out.detached {
		if doc == nil {
			var err error
			doc, err = xrayconf.ParseConfigJSON(out.configJSON)
			if err != nil {
				return nil, invalid("%v", err)
			}
		}
		// Every merged part gets the base sections it omits, or its inbounds lose the base rules.
		fallback, err := s.defaultBaseMap(ctx, q)
		if err != nil {
			return nil, err
		}
		xrayconf.FillNodeDocumentFallback(doc, fallback)
		out.inboundSources = map[string]inboundTemplateSource{}
		out.inboundClients = map[string]string{}
		for tag, inbound := range xrayconf.InboundByTagMap(doc) {
			if !xrayconf.AcceptsClients(str(inbound["protocol"])) {
				continue
			}
			out.inboundClients[tag] = out.clientJSON
			if in.Append && prev != nil && len(templateIDs) == 0 {
				out.inboundClients[tag] = prev.ClientJSON
			}
			if out.templateID != "" {
				out.inboundSources[tag] = inboundTemplateSource{id: out.templateID, tag: tag}
			}
		}
		for i := 1; i < len(templateIDs); i++ {
			tpl, _, err := s.resolveXrayTemplateTx(ctx, q, templateIDs[i])
			if err != nil {
				return nil, err
			}
			src, err := xrayconf.ParseConfigJSON(tpl.ConfigJSON)
			if err != nil {
				return nil, invalid("%v", err)
			}
			xrayconf.FillNodeDocumentFallback(src, fallback)
			var renamed map[string]string
			doc, out.ports, renamed = xrayconf.MergeConfigs(doc, out.ports, src, tpl.Ports)
			for tag, inbound := range xrayconf.InboundByTagMap(src) {
				if !xrayconf.AcceptsClients(str(inbound["protocol"])) {
					continue
				}
				finalTag := tag
				if next := renamed[tag]; next != "" {
					finalTag = next
				}
				out.inboundSources[finalTag] = inboundTemplateSource{id: tpl.ID, tag: tag}
				out.inboundClients[finalTag] = tpl.ClientJSON
			}
			if out.clientJSON == "" {
				out.clientJSON = tpl.ClientJSON
			}
		}
		if in.Append {
			if prev != nil {
				dst, err := xrayconf.ParseConfigJSON(prev.ConfigJSON)
				if err != nil {
					return nil, invalid("%v", err)
				}
				xrayconf.FillNodeDocumentFallback(dst, fallback)
				clients := make(map[string]string, len(out.inboundClients)+len(existingNIs))
				for tag, inbound := range xrayconf.InboundByTagMap(dst) {
					if xrayconf.AcceptsClients(str(inbound["protocol"])) {
						clients[tag] = prev.ClientForInbound(tag)
					}
				}
				var renamed map[string]string
				doc, out.ports, renamed, out.portRuleIndexes = xrayconf.MergeConfigsWithPortRuleIndexes(dst, prev.Ports, doc, out.ports)
				for tag, client := range out.inboundClients {
					if next := renamed[tag]; next != "" {
						tag = next
					}
					clients[tag] = client
				}
				out.inboundClients = clients
				sources := make(map[string]inboundTemplateSource, len(out.inboundSources))
				for tag, source := range out.inboundSources {
					if next := renamed[tag]; next != "" {
						tag = next
					}
					sources[tag] = source
				}
				out.inboundSources = sources
				for i := range out.extractedClients {
					if next := renamed[out.extractedClients[i].InboundTag]; next != "" {
						out.extractedClients[i].InboundTag = next
					}
				}
				if prev.ClientJSON != "" {
					out.clientJSON = prev.ClientJSON
				}
				backfillDetachedTemplateSources(doc, prev, existingNIs, out.inboundSources)
			}
		}
		raw, err := xrayconf.MarshalIndent(doc)
		if err != nil {
			return nil, err
		}
		out.configJSON = string(raw)
		out.templateID, out.templateTitle, out.templateVersion = "", "", 0
	}
	if len(templateIDs) == 0 && !in.DetachTemplate && !in.Append && len(in.InboundTemplates) > 0 {
		inboundsByTag := xrayconf.InboundByTagMap(doc)
		picked := map[string]inboundTemplateSource{}
		for rawTag, ref := range in.InboundTemplates {
			tag := strings.TrimSpace(rawTag)
			if tag == "" || inboundsByTag[tag] == nil || !xrayconf.AcceptsClients(str(inboundsByTag[tag]["protocol"])) {
				continue
			}
			tplID := strings.TrimSpace(ref.TemplateID)
			if tplID == "" {
				continue
			}
			tpl, _, err := s.resolveXrayTemplateTx(ctx, q, tplID)
			if err != nil {
				return nil, err
			}
			tplTag, err := resolveTemplateInboundTag(tpl, ref.TemplateTag, tag)
			if err != nil {
				return nil, err
			}
			picked[tag] = inboundTemplateSource{
				id:  tplID,
				tag: tplTag,
			}
		}
		if len(picked) > 0 {
			if prev != nil && prev.TemplateID != "" {
				for _, src := range picked {
					if src.id != prev.TemplateID {
						out.detached = true
						break
					}
				}
			}
			if out.detached {
				backfillDetachedTemplateSources(doc, prev, existingNIs, picked)
			}
			out.inboundSources = picked
		}
	}
	if in.Client != nil {
		raw, err := encodeClient(*in.Client)
		if err != nil {
			return nil, err
		}
		out.clientJSON = raw
		out.inboundClients = nil
	} else if prev != nil && len(templateIDs) == 0 && !in.Append {
		out.clientJSON = prev.ClientJSON
		out.inboundClients = prev.InboundClients
	}
	out.clientJSON, out.inboundClients = normalizeNodeClientProfiles(doc, out.clientJSON, out.inboundClients)
	if in.SaveAsTemplate != nil && len(out.inboundClients) > 0 {
		return nil, invalid("нельзя сохранить шаблон: у входов разные клиентские настройки")
	}
	return out, nil
}

func resolveTemplateInboundTag(tpl *store.XrayTemplate, requestedTag, fallbackTag string) (string, error) {
	doc, err := xrayconf.ParseConfigJSON(tpl.ConfigJSON)
	if err != nil {
		return "", invalid("%v", err)
	}
	var tags []string
	tagSet := map[string]bool{}
	for _, raw := range anyList(doc["inbounds"]) {
		inMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		proto := str(inMap["protocol"])
		tag := strings.TrimSpace(str(inMap["tag"]))
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" || !xrayconf.AcceptsClients(proto) || tagSet[tag] {
			continue
		}
		tagSet[tag] = true
		tags = append(tags, tag)
	}
	if req := strings.TrimSpace(requestedTag); req != "" {
		if !tagSet[req] {
			return "", invalid("inbound %s not found in template %s", req, tpl.ID)
		}
		return req, nil
	}
	if tagSet[fallbackTag] {
		return fallbackTag, nil
	}
	if len(tags) == 1 {
		return tags[0], nil
	}
	return "", invalid("templateTag is required for template %s", tpl.ID)
}

func backfillDetachedTemplateSources(
	doc map[string]any,
	prev *store.NodeXrayConfig,
	existingNIs []*store.NodeInbound,
	sources map[string]inboundTemplateSource,
) {
	if prev == nil || prev.TemplateID == "" || len(existingNIs) == 0 {
		return
	}
	inboundsByTag := xrayconf.InboundByTagMap(doc)
	for _, ni := range existingNIs {
		if ni.TemplateID != "" || ni.Tag == "" || sources[ni.Tag].id != "" {
			continue
		}
		inb := inboundsByTag[ni.Tag]
		if inb == nil || !xrayconf.AcceptsClients(str(inb["protocol"])) {
			continue
		}
		sources[ni.Tag] = inboundTemplateSource{
			id:  prev.TemplateID,
			tag: firstNonEmpty(ni.TemplateTag, ni.Tag),
		}
	}
}

func (preview *NodeConfigPreviewResult) blockingProblem() error {
	if len(preview.RuleProblems) > 0 {
		return invalid("port rule #%d: %s", preview.RuleProblems[0].Index+1, preview.RuleProblems[0].Message)
	}
	if preview.xrayBuildErr != nil {
		return invalid("xray config: %v", preview.xrayBuildErr)
	}
	for _, p := range preview.Problems {
		if strings.Contains(p, "$NODE_DOMAIN is empty") {
			return InField("domain", invalid("node domain is required for this template"))
		}
		if isBlockingWebProblem(p) {
			return invalid("%s", p)
		}
	}
	return nil
}

func validateNodeConfigPreview(preview *NodeConfigPreviewResult) error {
	if err := preview.blockingProblem(); err != nil {
		return err
	}
	if preview.hasNginxConfig {
		if err := runNginxCheck(preview.CompiledNginx); err != nil {
			return invalid("nginx: %v", err)
		}
	}
	return nil
}

// ApplyNodeConfig validates and saves a template copy or custom config.json + PortRule list onto nodeID,
// syncing node_inbounds in place by tag while preserving existing IDs and Reality keys.
func (s *Service) ApplyNodeConfig(ctx context.Context, actor Actor, nodeID int64, in NodeConfigApplyInput) (*NodeXrayConfigDetail, error) {
	preview, err := s.PreviewNodeConfigApply(ctx, nodeID, in, true)
	if err != nil {
		return nil, err
	}
	if err := validateNodeConfigPreview(preview); err != nil {
		return nil, err
	}

	resolved := preview.source
	doc, err := xrayconf.ParseConfigJSON(preview.ConfigJSON)
	if err != nil {
		return nil, invalid("%v", err)
	}

	err = s.mutate(ctx, change{
		actor:    actor,
		action:   "node.xray_config.apply",
		entity:   "node",
		entityID: func() int64 { return nodeID },
		event:    EvNodeChanged,
		diff:     map[string]any{"templateId": resolved.templateID, "templateIds": resolved.templateIDs, "append": in.Append},
	}, func(q store.DBTX) error {
		node, err := store.GetNode(ctx, q, nodeID)
		if err != nil {
			return err
		}
		grantDefaultGroup := false
		if in.Append || in.GrantDefaultGroup {
			current, err := store.GetNodeConfig(ctx, q, nodeID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if in.Append && !reflect.DeepEqual(current, resolved.previousConfig) {
				return ErrNodeConfigChanged
			}
			if in.GrantDefaultGroup && current == nil && node.BaseConfigID == nil {
				inbounds, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
				if err != nil {
					return err
				}
				grantDefaultGroup = len(inbounds) == 0
			}
		}
		if in.Domain != nil {
			if d := strings.ToLower(strings.TrimSpace(*in.Domain)); d != "" && d != node.Domain {
				node.Domain = d
				if err := store.UpdateNode(ctx, q, node); err != nil {
					return err
				}
			}
		}

		// Optional "Save as template" from a pasted config.json.
		tplID := resolved.templateID
		tplVer := resolved.templateVersion
		sources := resolved.inboundSources
		appliedHash := ""
		if in.SaveAsTemplate != nil {
			title := strings.TrimSpace(in.SaveAsTemplate.Title)
			if title == "" {
				return InField("title", invalid("template title is required"))
			}
			slug := strings.TrimSpace(in.SaveAsTemplate.ID)
			if in.SaveAsTemplate.Replace && slug == "" {
				return InField("id", invalid("choose a template to replace"))
			}
			if slug == "" {
				slug = slugifyTemplateTitle(title)
			}
			if !templateSlugRe.MatchString(slug) {
				return InField("id", invalid("template id must use lowercase latin letters, digits, '-' or '_'"))
			}
			tplClientJSON := resolved.clientJSON
			if in.SaveAsTemplate.Replace {
				if xrayconf.IsBuiltinPreset(slug) {
					return InField("id", invalid("choose a custom template to replace"))
				}
				existing, err := store.GetXrayTemplate(ctx, q, slug)
				if err != nil {
					return err
				}
				if in.Client == nil && tplClientJSON == "" {
					tplClientJSON = existing.ClientJSON
				}
			} else if err := requireNewTemplateID(ctx, q, slug); err != nil {
				return err
			}
			tokenized, aErr := xrayconf.AnalyzeConfig(preview.ConfigJSON, true)
			if aErr != nil {
				return invalid("%v", aErr)
			}
			tplPorts := resolved.ports
			if len(tplPorts) == 0 {
				tplPorts = tokenized.Ports
			}
			newTpl := &store.XrayTemplate{
				ID:         slug,
				Title:      title,
				Summary:    strings.TrimSpace(in.SaveAsTemplate.Summary),
				ConfigJSON: tokenized.ConfigJSON,
				Ports:      tplPorts,
				ClientJSON: tplClientJSON,
			}
			if err := store.SaveXrayTemplate(ctx, q, newTpl); err != nil {
				return err
			}
			tplID = newTpl.ID
			tplVer = newTpl.Version
			sources = nil
		}

		if tplID != "" {
			if tpl, _, tErr := s.resolveXrayTemplateTx(ctx, q, tplID); tErr == nil {
				appliedHash = xrayconf.ConfigContentHash(tpl.ConfigJSON, tpl.Ports)
				if tplVer == 0 {
					tplVer = tpl.Version
				}
			}
		} else if !in.DetachTemplate && len(resolved.templateIDs) == 0 && !in.Append {
			if prevNC, pErr := store.GetNodeConfig(ctx, q, node.ID); pErr == nil {
				if !resolved.detached && prevNC.TemplateID != "" {
					tplID = prevNC.TemplateID
					tplVer = prevNC.TemplateVersion
					appliedHash = prevNC.AppliedHash
				} else if sources == nil {
					// Keep per-inbound template provenance when editing a merged/multi-template node config in place.
					sources = map[string]inboundTemplateSource{}
				}
			}
		}

		if err := syncNodeInboundsTx(ctx, q, node.ID, doc, tplID, sources); err != nil {
			return err
		}

		// Reset legacy per-node BaseConfigID when node_configs takes over so there is a single source of truth.
		if node.BaseConfigID != nil {
			if err := store.SetNodeBaseConfig(ctx, q, node.ID, nil); err != nil {
				return err
			}
		}

		nc := &store.NodeXrayConfig{
			NodeID:          node.ID,
			ConfigJSON:      preview.ConfigJSON,
			Ports:           resolved.ports,
			ClientJSON:      resolved.clientJSON,
			InboundClients:  resolved.inboundClients,
			TemplateID:      tplID,
			TemplateVersion: tplVer,
			AppliedHash:     appliedHash,
		}
		if err := store.SaveNodeConfig(ctx, q, nc); err != nil {
			return err
		}

		if grantDefaultGroup {
			ids := resolved.templateIDs
			if len(ids) == 0 || in.SaveAsTemplate != nil {
				ids = []string{tplID}
			}
			if err := ensureDefaultGroupCoversNodeTx(ctx, q, node.ID, ids); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if in.ImportClients && len(resolved.extractedClients) > 0 {
		if err := s.importExtractedClients(ctx, actor, resolved.extractedClients); err != nil {
			return nil, err
		}
	}

	return s.GetNodeXrayConfig(ctx, nodeID, false)
}

func syncNodeInboundsTx(ctx context.Context, q store.DBTX, nodeID int64, doc map[string]any, templateID string, sources map[string]inboundTemplateSource) error {
	existing, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
	if err != nil {
		return err
	}
	byTag := map[string]*store.NodeInbound{}
	for _, ni := range existing {
		byTag[ni.Tag] = ni
	}

	kept := map[int64]bool{}
	sortIdx := int64(0)
	for _, raw := range anyList(doc["inbounds"]) {
		inMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		proto := str(inMap["protocol"])
		tag := strings.TrimSpace(str(inMap["tag"]))
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" || !xrayconf.AcceptsClients(proto) {
			continue
		}
		sortIdx++
		source, fromTemplate := sources[tag]
		if !fromTemplate {
			source = inboundTemplateSource{id: templateID, tag: tag}
		}
		if prev, ok := byTag[tag]; ok {
			kept[prev.ID] = true
			vals, _, err := xrayconf.EnsureInboundSecrets(inMap, prev.Values)
			if err != nil {
				return err
			}
			prev.Values = vals
			// Merged configs keep existing template-based access on retained inbounds.
			if sources == nil || fromTemplate {
				prev.TemplateID = source.id
				prev.TemplateTag = source.tag
			}
			prev.Sort = sortIdx
			if err := store.UpdateNodeInbound(ctx, q, prev); err != nil {
				return err
			}
		} else {
			vals, _, err := xrayconf.EnsureInboundSecrets(inMap, nil)
			if err != nil {
				return err
			}
			ni := &store.NodeInbound{
				NodeID:      nodeID,
				TemplateID:  source.id,
				TemplateTag: source.tag,
				Tag:         tag,
				Values:      vals,
				Override:    map[string]any{},
				Host:        map[string]any{},
				Enabled:     true,
				Sort:        sortIdx,
			}
			if err := store.CreateNodeInbound(ctx, q, ni); err != nil {
				return err
			}
			kept[ni.ID] = true
		}
	}

	for _, old := range existing {
		if !kept[old.ID] {
			if err := store.DeleteNodeInbound(ctx, q, old.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureDefaultGroupCoversNodeTx(ctx context.Context, q store.DBTX, nodeID int64, tplIDs []string) error {
	g, err := store.GetGroupByName(ctx, q, "Основная")
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	rules, err := store.ListAccessRules(ctx, q, g.ID)
	if err != nil {
		return err
	}
	for _, r := range rules {
		if r.Kind == store.AccessAll || r.Kind == store.AccessEverything {
			return nil
		}
		if (r.Kind == store.AccessNode || r.Kind == store.AccessNodeExclude) && r.RefID == nodeID {
			return nil
		}
	}
	covered := len(tplIDs) > 0
	for _, id := range tplIDs {
		if id == "" || !slices.ContainsFunc(rules, func(r *store.AccessRule) bool { return r.Kind == store.AccessXrayTemplate && r.RefKey == id }) {
			covered = false
			break
		}
	}
	if covered {
		return nil
	}
	return store.AddAccessRule(ctx, q, &store.AccessRule{
		GroupID: g.ID,
		Kind:    store.AccessNode,
		RefID:   nodeID,
	})
}

var sanitizeUserRe = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

func (s *Service) importExtractedClients(ctx context.Context, actor Actor, clients []xrayconf.ExtractedClient) error {
	var users []usertransfer.TransferUser
	seenNames := map[string]bool{}
	for idx, c := range clients {
		if strings.TrimSpace(c.ID) == "" {
			continue
		}
		name := strings.TrimSpace(c.Email)
		if at := strings.IndexByte(name, '@'); at > 0 {
			name = name[:at]
		}
		name = strings.Trim(sanitizeUserRe.ReplaceAllString(name, "_"), "_.-")
		if len(name) < 2 {
			short := strings.ReplaceAll(c.ID, "-", "")
			if len(short) > 8 {
				short = short[:8]
			}
			name = fmt.Sprintf("user_%s", short)
		}
		if len(name) > 32 {
			name = name[:32]
		}
		base := name
		for seenNames[strings.ToLower(name)] {
			idx++
			name = fmt.Sprintf("%s_%d", base, idx)
		}
		seenNames[strings.ToLower(name)] = true
		users = append(users, usertransfer.TransferUser{
			Username: name,
			UUID:     c.ID,
			Status:   store.StatusActive,
			Groups:   []string{"Основная"},
		})
	}
	if len(users) == 0 {
		return nil
	}
	file := &usertransfer.ExportFile{
		Meta: usertransfer.ExportMeta{
			Format:    1,
			CreatedAt: s.now().Unix(),
			Source:    "xray-config",
			Users:     len(users),
		},
		Users: users,
	}
	im := usertransfer.NewImporter(s.st, usertransfer.ImportOptions{
		Mode:  usertransfer.ModeRename,
		Actor: actor.Kind + ":" + actor.ID,
	})
	im.NewTokenFn = NewSubToken
	_, err := im.Import(ctx, file)
	s.Invalidate()
	if s.OnChange != nil {
		s.OnChange()
	}
	return err
}

// RegenerateNodeInboundKeys rotates Reality privateKey and shortId for a single node inbound.
func (s *Service) RegenerateNodeInboundKeys(ctx context.Context, actor Actor, niID int64) error {
	priv, _, err := xrayconf.NewX25519()
	if err != nil {
		return err
	}
	sid, err := xrayconf.NewShortID()
	if err != nil {
		return err
	}
	return s.mutate(ctx, change{
		actor:    actor,
		action:   "inbound.rekey",
		entity:   "node_inbound",
		entityID: func() int64 { return niID },
		event:    EvInboundChanged,
	}, func(q store.DBTX) error {
		ni, err := store.GetNodeInbound(ctx, q, niID)
		if err != nil {
			return err
		}
		if ni.Values == nil {
			ni.Values = map[string]any{}
		}
		ni.Values[xrayconf.TokRealityPrivateKey] = priv
		ni.Values[xrayconf.TokRealityShortID] = sid
		return store.UpdateNodeInbound(ctx, q, ni)
	})
}

// SetNodeInboundBinding updates enabled state, listen/egress IP bindings, and optional port override
// on a node_configs inbound without losing its Reality keys or Host overrides.
func (s *Service) SetNodeInboundBinding(
	ctx context.Context,
	actor Actor,
	niID int64,
	enabled *bool,
	listenAddrID, egressAddrID *int64,
	clearAddresses bool,
	portOverride *int,
) error {
	if portOverride != nil && (*portOverride < 0 || *portOverride > 65535) {
		return invalid("port must be 0..65535")
	}
	if err := s.validateNodeInboundBinding(ctx, niID, enabled, listenAddrID, egressAddrID, clearAddresses, portOverride); err != nil {
		return err
	}
	return s.mutate(ctx, change{
		actor:    actor,
		action:   "inbound.update",
		entity:   "node_inbound",
		entityID: func() int64 { return niID },
		event:    EvInboundChanged,
	}, func(q store.DBTX) error {
		ni, err := store.GetNodeInbound(ctx, q, niID)
		if err != nil {
			return err
		}
		if err := s.checkAddresses(ctx, q, ni.NodeID, listenAddrID, egressAddrID); err != nil {
			return err
		}
		applyInboundBindingPatch(ni, enabled, listenAddrID, egressAddrID, clearAddresses, portOverride)
		return store.UpdateNodeInbound(ctx, q, ni)
	})
}

func applyInboundBindingPatch(
	ni *store.NodeInbound,
	enabled *bool,
	listenAddrID, egressAddrID *int64,
	clearAddresses bool,
	portOverride *int,
) {
	if enabled != nil {
		ni.Enabled = *enabled
	}
	if clearAddresses {
		ni.ListenAddressID, ni.EgressAddressID = nil, nil
	} else {
		if listenAddrID != nil {
			ni.ListenAddressID = listenAddrID
		}
		if egressAddrID != nil {
			ni.EgressAddressID = egressAddrID
		}
	}
	if portOverride != nil {
		ni.PortOverride = *portOverride
	}
}

func (s *Service) validateNodeInboundBinding(
	ctx context.Context,
	niID int64,
	enabled *bool,
	listenAddrID, egressAddrID *int64,
	clearAddresses bool,
	portOverride *int,
) error {
	q := s.st.DB
	ni, err := store.GetNodeInbound(ctx, q, niID)
	if err != nil {
		return err
	}
	if err := s.checkAddresses(ctx, q, ni.NodeID, listenAddrID, egressAddrID); err != nil {
		return err
	}
	nc, err := store.GetNodeConfig(ctx, q, ni.NodeID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	node, err := store.GetNode(ctx, q, ni.NodeID)
	if err != nil {
		return err
	}
	addrs, err := store.ListAddresses(ctx, q, ni.NodeID)
	if err != nil {
		return err
	}
	allNIs, err := store.ListNodeInbounds(ctx, q, ni.NodeID, 0)
	if err != nil {
		return err
	}
	var updatedEnabled bool
	for _, item := range allNIs {
		if item.ID == niID {
			applyInboundBindingPatch(item, enabled, listenAddrID, egressAddrID, clearAddresses, portOverride)
			updatedEnabled = item.Enabled
			break
		}
	}
	// Turning an inbound off is always allowed so an admin can resolve conflicts.
	if !updatedEnabled {
		return nil
	}
	compiled, err := s.compileNodeConfigDoc(ctx, q, node, nc, addrs, allNIs, false)
	if err != nil {
		return invalid("%v", err)
	}
	if !hasNonEmptyLog(compiled.Base) {
		logLevel, _ := s.nodeSetting(ctx, SettingXrayLog, node.Code, DefaultXrayLog)
		compiled.Base["log"] = XrayLog(logLevel)
	}
	_, problems := s.planNodeConfigWeb(ctx, node, compiled)
	for _, p := range problems {
		if isBlockingWebProblem(p) {
			return invalid("%s", p)
		}
	}
	apiAddr, _ := s.nodeXrayAPIAddr(ctx, node.Code)
	if _, err := buildNodeConfigForValidation(xrayconf.NodeConfig{
		Base:     compiled.Base,
		Inbounds: compiled.Inbounds,
		APIAddr:  apiAddr,
	}); err != nil {
		return invalid("xray config: %v", err)
	}
	return nil
}

// PreviewTemplateFleetUpdate lists all nodes created from templateID, distinguishing clean nodes
// (safe automatic update) from manually modified nodes (diff shown, explicit confirmation required).
func (s *Service) PreviewTemplateFleetUpdate(ctx context.Context, templateID string) (*FleetUpdatePreview, error) {
	q := s.st.DB
	tpl, _, err := s.resolveXrayTemplateTx(ctx, q, templateID)
	if err != nil {
		return nil, err
	}
	doc, err := xrayconf.ParseConfigJSON(tpl.ConfigJSON)
	if err != nil {
		return nil, invalid("%v", err)
	}
	prettyNew, _ := xrayconf.MarshalIndent(doc)

	configs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return nil, err
	}
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	nodeByID := map[int64]*store.Node{}
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	out := &FleetUpdatePreview{
		TemplateID:    tpl.ID,
		TemplateTitle: tpl.Title,
		LatestVersion: tpl.Version,
		Nodes:         []FleetUpdateNodeDiff{},
	}
	targetHash := xrayconf.ConfigContentHash(tpl.ConfigJSON, tpl.Ports)

	for _, nc := range configs {
		if nc.TemplateID != tpl.ID {
			continue
		}
		n := nodeByID[nc.NodeID]
		if n == nil {
			continue
		}
		curHash := xrayconf.ConfigContentHash(nc.ConfigJSON, nc.Ports)
		modified := nc.AppliedHash != "" && curHash != nc.AppliedHash
		outdated := nc.TemplateVersion < tpl.Version || curHash != targetHash
		if !outdated && !modified {
			continue
		}
		out.Nodes = append(out.Nodes, FleetUpdateNodeDiff{
			NodeID:         n.ID,
			NodeCode:       n.Code,
			NodeName:       n.Name,
			Flag:           xrayconf.CountryFlag(n.Country),
			AppliedVersion: nc.TemplateVersion,
			LatestVersion:  tpl.Version,
			Outdated:       outdated,
			Modified:       modified,
			OldConfigJSON:  nc.ConfigJSON,
			NewConfigJSON:  string(prettyNew),
			OldPorts:       nonNilPortSlice(nc.Ports),
			NewPorts:       nonNilPortSlice(tpl.Ports),
		})
	}
	return out, nil
}

// fleetNodeLayout holds the inputs that can change the validated Xray listeners or web config.
type fleetNodeLayout struct {
	node      store.Node
	nginx     bool
	addresses []*store.Address
	settings  map[string]string
	base      map[string]any
	warp      *xrayconf.WarpConfig
}

// newFleetNodeLayout drops what a live node changes on its own (heartbeats, stats, reported
// facts, inventory and bot bookkeeping), so an update is not skipped because the node is online.
func newFleetNodeLayout(n *store.Node, addrs []*store.Address, settings map[string]string, base map[string]any) fleetNodeLayout {
	node := *n
	node.LastSeenAt, node.AgentVersion, node.XrayVersion, node.CertSerial = nil, "", "", ""
	node.DesiredRevision, node.DesiredHash, node.AppliedHash, node.LastError = 0, "", "", ""
	node.UpdatedAt, node.StatsEpoch, node.StatsSeq, node.Warnings, node.PeerIPs = 0, "", 0, nil, nil
	var kept map[string]string
	if settings != nil {
		kept = make(map[string]string, len(settings))
		for k, v := range settings {
			if !strings.HasPrefix(k, nodeInventorySettingPrefix) && !strings.HasPrefix(k, "bot.") {
				kept[k] = v
			}
		}
	}
	return fleetNodeLayout{node: node, nginx: NodeUsesNginx(n), addresses: addrs, settings: kept, base: base}
}

func (s *Service) currentFleetNodeLayout(ctx context.Context, q store.DBTX, nodeID int64) (fleetNodeLayout, error) {
	var layout fleetNodeLayout
	node, err := store.GetNode(ctx, q, nodeID)
	if err != nil {
		return layout, err
	}
	addrs, err := store.ListAddresses(ctx, q, nodeID)
	if err != nil {
		return layout, err
	}
	settings, err := store.AllSettings(ctx, q)
	if err != nil {
		return layout, err
	}
	base, err := s.defaultBaseMap(ctx, q)
	if err != nil {
		return layout, err
	}
	wp, err := s.planWarp(ctx, q, []*store.Node{node})
	if err != nil {
		return layout, err
	}
	layout = newFleetNodeLayout(node, addrs, settings, base)
	layout.warp = wp.configs[nodeID]
	return layout, nil
}

// UpdateNodesFromTemplate updates nodes using templateID to its latest version, keeping every
// node's own Reality keys and domain. Manually modified nodes are skipped unless listed in overwriteNodeIDs.
func (s *Service) UpdateNodesFromTemplate(
	ctx context.Context,
	actor Actor,
	templateID string,
	nodeIDs []int64,
	overwriteNodeIDs []int64,
) (*FleetUpdateResult, error) {
	wantSet := map[int64]bool{}
	for _, id := range nodeIDs {
		wantSet[id] = true
	}
	overwriteSet := map[int64]bool{}
	for _, id := range overwriteNodeIDs {
		overwriteSet[id] = true
	}

	res := &FleetUpdateResult{Updated: []string{}, Skipped: []string{}}
	if err := s.syncTemplates(ctx); err != nil {
		return res, err
	}
	q := s.st.DB
	tpl, _, err := s.resolveXrayTemplateTx(ctx, q, templateID)
	if err != nil {
		return res, err
	}
	configs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return res, err
	}
	targetHash := xrayconf.ConfigContentHash(tpl.ConfigJSON, tpl.Ports)
	const changedDuringUpdate = " (changed during update)"
	type pendingUpdate struct {
		code    string
		preview *NodeConfigPreviewResult
		doc     map[string]any
	}
	var updates []pendingUpdate
	input := NodeConfigApplyInput{TemplateID: tpl.ID, ConfigJSON: tpl.ConfigJSON, Ports: tpl.Ports}
	// Preview and run the nginx check before taking SQLite's single connection for writing.
	for _, nc := range configs {
		if nc.TemplateID != tpl.ID || (len(wantSet) > 0 && !wantSet[nc.NodeID]) {
			continue
		}
		node, err := store.GetNode(ctx, q, nc.NodeID)
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted after the list was read
		}
		if err != nil {
			return res, err
		}
		curHash := xrayconf.ConfigContentHash(nc.ConfigJSON, nc.Ports)
		modified := nc.AppliedHash != "" && curHash != nc.AppliedHash
		if modified && !overwriteSet[nc.NodeID] {
			res.Skipped = append(res.Skipped, node.Code+" (modified manually)")
			continue
		}
		preview, err := s.previewNodeConfigApply(ctx, node.ID, input, true, false)
		if err == nil {
			if preview.TemplateVersion != tpl.Version || !reflect.DeepEqual(preview.source.previousConfig, nc) {
				res.Skipped = append(res.Skipped, node.Code+changedDuringUpdate)
				continue
			}
			err = validateNodeConfigPreview(preview)
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted during the preview
		}
		if errors.Is(err, ErrInvalid) {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s (%v)", node.Code, err))
			continue
		}
		if err != nil {
			return res, err
		}
		doc, err := xrayconf.ParseConfigJSON(preview.ConfigJSON)
		if err != nil {
			return res, err
		}
		updates = append(updates, pendingUpdate{code: node.Code, preview: preview, doc: doc})
	}
	if len(updates) == 0 {
		return res, nil
	}

	var updated []string
	err = s.st.Tx(ctx, func(q store.DBTX) error {
		current, _, err := s.resolveXrayTemplateTx(ctx, q, templateID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		templateChanged := !reflect.DeepEqual(current, tpl)
		for _, update := range updates {
			if templateChanged {
				res.Skipped = append(res.Skipped, update.code+changedDuringUpdate)
				continue
			}
			preview := update.preview
			previous := preview.source.previousConfig
			nc, err := store.GetNodeConfig(ctx, q, previous.NodeID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if !reflect.DeepEqual(nc, previous) {
				res.Skipped = append(res.Skipped, update.code+changedDuringUpdate)
				continue
			}
			inbounds, err := store.ListNodeInbounds(ctx, q, nc.NodeID, 0)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(inbounds, preview.previousInbounds) {
				res.Skipped = append(res.Skipped, update.code+changedDuringUpdate)
				continue
			}
			// Compare with the inputs used by the preview while holding the write transaction.
			layout, err := s.currentFleetNodeLayout(ctx, q, nc.NodeID)
			if errors.Is(err, store.ErrNotFound) {
				res.Skipped = append(res.Skipped, update.code+changedDuringUpdate)
				continue
			}
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(layout, preview.fleetLayout) {
				res.Skipped = append(res.Skipped, update.code+" (node layout or settings changed during update)")
				continue
			}
			if err := syncNodeInboundsTx(ctx, q, nc.NodeID, update.doc, tpl.ID, nil); err != nil {
				return fmt.Errorf("node %s: %w", update.code, err)
			}
			nc.ConfigJSON = preview.ConfigJSON
			nc.Ports = preview.Ports
			nc.ClientJSON = tpl.ClientJSON
			nc.InboundClients = nil
			nc.TemplateVersion = tpl.Version
			nc.AppliedHash = targetHash
			if err := store.SaveNodeConfig(ctx, q, nc); err != nil {
				return err
			}
			updated = append(updated, update.code)
		}
		if len(updated) == 0 {
			return nil
		}
		diff, err := json.Marshal(map[string]any{"templateId": templateID, "version": tpl.Version})
		if err != nil {
			return err
		}
		if err := store.AddAudit(ctx, q, store.AuditEntry{
			Actor: actor.Kind, ActorID: actor.ID, Action: "xray_template.update_nodes", Entity: "xray_template", Diff: string(diff),
		}); err != nil {
			return err
		}
		return store.AddEvent(ctx, q, EvNodeChanged, 0, nil)
	})
	if err != nil || len(updated) == 0 {
		return res, err
	}
	res.Updated = updated
	s.Invalidate()
	if s.OnChange != nil {
		s.OnChange()
	}
	return res, nil
}
