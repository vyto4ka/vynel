package xrayconf

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// InboundNodeBinding carries per-inbound runtime bindings stored in node_inbounds for one inbound tag.
type InboundNodeBinding struct {
	Enabled      bool
	ListenIP     string // non-empty when ListenAddressID is set on node_inbounds
	EgressIP     string // non-empty when EgressAddressID is set on node_inbounds
	PortOverride int    // >0 overrides port
	FlowOverride *string
	Values       map[string]any // holds REALITY_PRIVATE_KEY, REALITY_SHORT_ID, etc.
}

// CompiledDocument holds the expanded base document (without inbounds/system keys), rendered
// inbounds, and expanded port rules for a single node.
type CompiledDocument struct {
	Base     map[string]any
	Inbounds []*RenderedInbound
	AllTags  []string // all proxy inbound tags present in config.json (including disabled ones)
	Ports    []PortRule
}

// InboundDefaultFlow infers the client/server VLESS flow from a rendered inbound JSON object.
func InboundDefaultFlow(in map[string]any) string {
	proto, _ := in["protocol"].(string)
	if proto != "vless" {
		return ""
	}
	if settings, _ := in["settings"].(map[string]any); settings != nil {
		if clients, _ := settings["clients"].([]any); len(clients) > 0 {
			if cm, ok := clients[0].(map[string]any); ok {
				if f, _ := cm["flow"].(string); strings.TrimSpace(f) != "" {
					return strings.TrimSpace(f)
				}
			}
		}
	}
	ss, _ := in["streamSettings"].(map[string]any)
	if ss == nil {
		return ""
	}
	netw, _ := ss["network"].(string)
	sec, _ := ss["security"].(string)
	if (netw == "" || netw == "raw" || netw == "tcp") && sec == "reality" {
		return "xtls-rprx-vision"
	}
	return ""
}

// ConfigContentHash returns a canonical SHA-256 hex digest of (configJSON, ports) so the panel can
// detect whether a node's config or port rules were edited manually after applying a template.
func ConfigContentHash(configJSON string, ports []PortRule) string {
	doc, err := ParseConfigJSON(configJSON)
	var normCfg []byte
	if err == nil {
		normCfg, _ = json.Marshal(doc)
	} else {
		normCfg = []byte(strings.TrimSpace(configJSON))
	}
	normPorts, _ := json.Marshal(ports)
	h := sha256.New()
	h.Write(normCfg)
	h.Write([]byte{0})
	h.Write(normPorts)
	return hex.EncodeToString(h.Sum(nil))
}

// RenderNodeDocument parses a node's config.json + PortRule slice, merges fallback BaseConfig
// sections ("outbounds", "routing", "log", "dns") when omitted, expands node & per-inbound tokens,
// and returns the input needed for nginxSpec and BuildConfig.
func RenderNodeDocument(
	configJSON string,
	ports []PortRule,
	fallbackBase map[string]any,
	nctx NodeContext,
	bindings map[string]InboundNodeBinding,
) (*CompiledDocument, error) {
	doc, err := ParseConfigJSON(configJSON)
	if err != nil {
		return nil, err
	}
	baseVals := NodeTokenValues(nctx)

	rawInbounds, _ := doc["inbounds"].([]any)
	delete(doc, "inbounds")
	for _, k := range SystemKeys {
		delete(doc, k)
	}

	FillNodeDocumentFallback(doc, fallbackBase)
	expandedBase, _ := ExpandNodeTokensValue(doc, baseVals).(map[string]any)
	if expandedBase == nil {
		expandedBase = map[string]any{}
	}

	var rendered []*RenderedInbound
	var allTags []string
	disabledTags := map[string]bool{}

	usedTags := map[string]bool{}
	for _, raw := range rawInbounds {
		in, _ := raw.(map[string]any)
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)
		isAPI := in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API")
		if tag != "" && !isAPI {
			usedTags[tag] = true
		}
	}

	for idx, raw := range rawInbounds {
		inMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		proto, _ := inMap["protocol"].(string)
		tag, _ := inMap["tag"].(string)
		tag = strings.TrimSpace(tag)
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			continue
		}
		if tag == "" {
			base := nonEmpty(proto, "inbound")
			tag = fmt.Sprintf("%s-%d", base, idx+1)
			for i := idx + 2; usedTags[tag]; i++ {
				tag = fmt.Sprintf("%s-%d", base, i)
			}
			usedTags[tag] = true
		}

		bind, hasBind := bindings[tag]
		if AcceptsClients(proto) {
			allTags = append(allTags, tag)
			if hasBind && !bind.Enabled {
				disabledTags[tag] = true
				continue
			}
		}

		vals := make(map[string]string, len(baseVals)+4)
		for k, v := range baseVals {
			vals[k] = v
		}
		if bind.ListenIP != "" {
			vals[TokNodeIP] = bind.ListenIP
		}
		for k, v := range bind.Values {
			if s, ok := v.(string); ok {
				vals[k] = s
			} else if v != nil {
				vals[k] = fmt.Sprint(v)
			}
		}

		inExpanded, _ := ExpandNodeTokensValue(inMap, vals).(map[string]any)
		inExpanded = normalizeTree(inExpanded).(map[string]any)
		inExpanded["tag"] = tag

		if bind.PortOverride > 0 {
			inExpanded["port"] = bind.PortOverride
		}
		if bind.ListenIP != "" {
			listen, _ := inExpanded["listen"].(string)
			if !IsLoopbackHost(listen) {
				inExpanded["listen"] = bind.ListenIP
			}
		}

		flow := InboundDefaultFlow(inExpanded)
		if bind.FlowOverride != nil {
			flow = *bind.FlowOverride
		}
		if AcceptsClients(proto) {
			if settings, ok := inExpanded["settings"].(map[string]any); ok {
				settings["clients"] = []any{}
			} else {
				inExpanded["settings"] = map[string]any{"clients": []any{}}
			}
		}

		valAny := make(map[string]any, len(vals))
		for k, v := range vals {
			valAny[k] = v
		}
		if bind.ListenIP != "" {
			valAny["LISTEN_IP"] = bind.ListenIP
		}

		rendered = append(rendered, &RenderedInbound{
			Tag:      tag,
			Protocol: proto,
			Flow:     flow,
			EgressIP: bind.EgressIP,
			Inbound:  inExpanded,
			Values:   valAny,
		})
	}

	expandedPorts := make([]PortRule, 0, len(ports))
	for _, r := range ports {
		if r.InboundTag != "" && disabledTags[r.InboundTag] {
			continue
		}
		vals := baseVals
		if bind, ok := bindings[r.InboundTag]; ok && len(bind.Values) > 0 {
			merged := make(map[string]string, len(baseVals)+len(bind.Values))
			for k, v := range baseVals {
				merged[k] = v
			}
			for k, v := range bind.Values {
				if s, ok := v.(string); ok {
					merged[k] = s
				}
			}
			vals = merged
		}
		expandedPorts = append(expandedPorts, ExpandRuleTokens(r, vals))
	}

	return &CompiledDocument{
		Base:     expandedBase,
		Inbounds: rendered,
		AllTags:  allTags,
		Ports:    expandedPorts,
	}, nil
}

// FillNodeDocumentFallback fills omitted sections before merging or expanding node tokens.
func FillNodeDocumentFallback(doc, fallbackBase map[string]any) {
	for _, k := range []string{"outbounds", "routing", "dns", "log"} {
		if _, exists := doc[k]; !exists {
			if v, ok := fallbackBase[k]; ok {
				// Copy: several documents share one fallback and merging edits rules in place.
				doc[k] = deepCopy(map[string]any{"v": v})["v"]
			}
		}
	}
}
