package service

import (
	"context"
	"errors"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// MigrateLegacyToNodeConfigs performs an idempotent one-time conversion of existing legacy nodes
// (whose inbounds were attached via YAML profile_templates + profiles + base_configs) into
// node_configs while preserving node_inbounds.id, tags, keys, Host subscription endpoints,
// and byte-identical compiled Xray + nginx configs.
func (s *Service) MigrateLegacyToNodeConfigs(ctx context.Context) error {
	if err := s.syncTemplates(ctx); err != nil {
		return err
	}
	defer s.Invalidate()
	return s.st.Tx(ctx, func(q store.DBTX) error {
		return s.migrateLegacyTx(ctx, q)
	})
}

func (s *Service) migrateLegacyTx(ctx context.Context, q store.DBTX) error {
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return err
	}
	existingConfigs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return err
	}
	cfgByNode := map[int64]*store.NodeXrayConfig{}
	for _, nc := range existingConfigs {
		cfgByNode[nc.NodeID] = nc
	}

	// Migrate any custom YAML profile_templates into custom JSON xray_templates as well.
	customYAML, err := store.ListProfileTemplates(ctx, q)
	if err != nil {
		return err
	}
	existingXT, err := store.ListXrayTemplates(ctx, q)
	if err != nil {
		return err
	}
	haveXT := map[string]bool{}
	for _, xt := range existingXT {
		haveXT[xt.ID] = true
	}
	for _, pt := range customYAML {
		if haveXT[pt.ID] || xrayconf.IsBuiltinPreset(pt.ID) {
			continue
		}
		tpl, pErr := xrayconf.ParseTemplate([]byte(pt.Source))
		if pErr != nil {
			continue
		}
		if xt := convertYAMLTemplateToXrayTemplate(tpl); xt != nil {
			if err := store.SaveXrayTemplate(ctx, q, xt); err != nil {
				return err
			}
			haveXT[xt.ID] = true
		}
	}

	allNIs, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return err
	}
	nisByNode := map[int64][]*store.NodeInbound{}
	for _, ni := range allNIs {
		nisByNode[ni.NodeID] = append(nisByNode[ni.NodeID], ni)
	}

	for _, n := range nodes {
		if nc := cfgByNode[n.ID]; nc != nil {
			// Reconcile any orphaned node_inbounds rows whose tags do not exist in node_configs.
			if doc, pErr := xrayconf.ParseConfigJSON(nc.ConfigJSON); pErr == nil {
				validTags := validNodeConfigTags(doc)
				if len(validTags) > 0 {
					for _, ni := range nisByNode[n.ID] {
						if !validTags[ni.Tag] {
							if err := store.DeleteNodeInbound(ctx, q, ni.ID); err != nil {
								return err
							}
						}
					}
				}
			}
			continue
		}
		nis := nisByNode[n.ID]
		if len(nis) == 0 && n.BaseConfigID == nil {
			continue
		}

		// Resolve exact base config for this node (preserving custom node base_configs if set).
		var base *store.BaseConfig
		if base, err = store.GetBaseConfig(ctx, q, n.BaseConfigID); errors.Is(err, store.ErrNotFound) {
			base = &store.BaseConfig{JSON: xrayconf.DefaultBaseJSON}
		} else if err != nil {
			return err
		}
		baseMap, err := xrayconf.ParseBase(base.JSON)
		if err != nil {
			continue
		}

		var inboundsJSON []any
		var allRenderedForRules []*xrayconf.RenderedInbound
		var clientJSON string
		singleTplID := ""
		multiTpl := false
		migratedIDs := map[int64]bool{}

		for _, ni := range nis {
			if ni.ProfileID == 0 {
				continue
			}
			p, pErr := store.GetProfile(ctx, q, ni.ProfileID)
			if pErr != nil {
				continue
			}
			r, rErr := s.renderLegacyNodeInbound(ctx, q, n, ni, p)
			if rErr != nil {
				continue
			}

			// Capture exact legacy Host fields into ni.Host so HostFor after migration is identical
			// even if the legacy profile had custom RemarkPattern, Fingerprint, XHTTP client-only keys, etc.
			if legacyHost, hErr := buildLegacyHostPatch(n, ni, p, r); hErr == nil && len(legacyHost) > 0 {
				ni.Host = legacyHost
			}
			if p.TemplateID != "" {
				ni.TemplateID = p.TemplateID
				ni.TemplateTag = ni.Tag
				if singleTplID == "" {
					singleTplID = p.TemplateID
				} else if singleTplID != p.TemplateID {
					multiTpl = true
				}
			}
			// Clear ListenAddressID only in the rendered JSON? No: keep ni.ListenAddressID as-is!
			// renderLegacyNodeInbound already wrote LISTEN_IP into r.Inbound["listen"].
			if err := store.UpdateNodeInbound(ctx, q, ni); err != nil {
				return err
			}
			if clientJSON == "" && p.Client != "" {
				clientJSON = p.Client
			}
			inboundsJSON = append(inboundsJSON, r.Inbound)
			allRenderedForRules = append(allRenderedForRules, r)
			migratedIDs[ni.ID] = true
		}

		if len(inboundsJSON) == 0 && len(nis) > 0 {
			// Inbounds still missing required variables (e.g. unconfigured wizard node): skip until configured.
			continue
		}
		for _, ni := range nis {
			if !migratedIDs[ni.ID] {
				if err := store.DeleteNodeInbound(ctx, q, ni.ID); err != nil {
					return err
				}
			}
		}

		rules, _ := legacyRulesFromInbounds(allRenderedForRules)
		doc := deepCopyMap(baseMap)
		if doc == nil {
			doc = map[string]any{}
		}
		doc["inbounds"] = inboundsJSON
		prettyDoc, err := xrayconf.MarshalIndent(doc)
		if err != nil {
			return err
		}

		tplID := singleTplID
		if multiTpl {
			tplID = ""
		}
		nc := &store.NodeXrayConfig{
			NodeID:          n.ID,
			ConfigJSON:      string(prettyDoc),
			Ports:           nonNilPortSlice(rules),
			ClientJSON:      clientJSON,
			TemplateID:      tplID,
			TemplateVersion: 1,
			AppliedHash:     xrayconf.ConfigContentHash(string(prettyDoc), rules),
		}
		if err := store.SaveNodeConfig(ctx, q, nc); err != nil {
			return err
		}
	}
	return nil
}

func validNodeConfigTags(doc map[string]any) map[string]bool {
	tags := map[string]bool{}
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
		if tag != "" && xrayconf.AcceptsClients(proto) {
			tags[tag] = true
		}
	}
	return tags
}

func (s *Service) renderLegacyNodeInbound(
	ctx context.Context,
	q store.DBTX,
	node *store.Node,
	ni *store.NodeInbound,
	p *store.Profile,
) (*xrayconf.RenderedInbound, error) {
	nctx := xrayconf.NodeContext{Code: node.Code, Name: node.Name, Country: node.Country, Domain: node.Domain, Tag: ni.Tag}
	var egress string
	if ni.ListenAddressID != nil {
		a, err := store.GetAddress(ctx, q, *ni.ListenAddressID)
		if err != nil {
			return nil, err
		}
		nctx.ListenIP = a.IP
	}
	if ni.EgressAddressID != nil {
		a, err := store.GetAddress(ctx, q, *ni.EgressAddressID)
		if err != nil {
			return nil, err
		}
		egress = a.IP
	}
	tpl, err := s.template(ctx, p.TemplateID)
	if err != nil {
		return nil, err
	}
	if tpl, err = tpl.WithSources(p.Inbound, p.Host); err != nil {
		return nil, err
	}
	return xrayconf.RenderInbound(xrayconf.InboundSpec{
		TemplateID:      p.TemplateID,
		Template:        tpl,
		ProfileValues:   p.Values,
		NodeValues:      ni.Values,
		ProfileOverride: p.Override,
		NodeOverride:    ni.Override,
		PortOverride:    ni.PortOverride,
		EgressIP:        egress,
		Context:         nctx,
	})
}

func buildLegacyHostPatch(
	node *store.Node,
	ni *store.NodeInbound,
	p *store.Profile,
	r *xrayconf.RenderedInbound,
) (map[string]any, error) {
	tpl := r.Template
	vals := copyMap(r.Values)
	port, _ := r.Inbound["port"].(int)
	vals["INBOUND_PORT"] = port
	hm, err := xrayconf.ExpandTree(tpl.Host, vals)
	if err != nil {
		return nil, err
	}
	if len(ni.Host) > 0 {
		hm = xrayconf.MergePatch(hm, copyMap(ni.Host))
	}
	remark, _ := xrayconf.Expand(p.RemarkPattern, vals)
	out := map[string]any{}
	if v := str(hm["remark"]); v != "" {
		out["remark"] = v
	} else if strings.TrimSpace(remark) != "" {
		out["remark"] = strings.TrimSpace(remark)
	}
	for _, k := range []string{"address", "security", "sni", "host", "path", "fingerprint"} {
		if v := str(hm[k]); v != "" {
			out[k] = v
		}
	}
	if pVal := toInt(hm["port"]); pVal > 0 {
		out["port"] = pVal
	}
	if r.Flow != "" {
		out["flow"] = r.Flow
	}
	for _, bk := range []string{"hidden", "mihomo", "mihomo_x25519mlkem768"} {
		if b, ok := hm[bk].(bool); ok {
			out[bk] = b
		}
	}
	if l, ok := hm["alpn"].([]any); ok && len(l) > 0 {
		out["alpn"] = l
	}
	if fm, ok := hm["finalmask"].(map[string]any); ok && len(fm) > 0 {
		out["finalmask"] = copyMap(fm)
	}
	if full, ok := hm["xhttp_client_extra"].(map[string]any); ok {
		out["xhttp_client_extra"] = copyMap(full)
	}
	if co, ok := hm["xhttp_client_only"].(map[string]any); ok {
		out["xhttp_client_only"] = copyMap(co)
	}
	// Preserve explicit overrides from ni.Host if any (e.g. overridden sni/path).
	for k, v := range ni.Host {
		if v != nil {
			out[k] = v
		}
	}
	// When sni was not explicitly overridden in ni.Host on a Reality inbound, rendered serverNames[0] wins.
	if str(hm["security"]) == "reality" {
		if _, overridden := ni.Host["sni"]; !overridden {
			if ss, _ := r.Inbound["streamSettings"].(map[string]any); ss != nil {
				if rs, _ := ss["realitySettings"].(map[string]any); rs != nil {
					if sn := firstString(rs["serverNames"]); sn != "" {
						out["sni"] = sn
					}
				}
			}
		}
	}
	_ = node
	return out, nil
}

func convertYAMLTemplateToXrayTemplate(tpl *xrayconf.Template) *store.XrayTemplate {
	sample, err := xrayconf.SampleRender(tpl)
	if err != nil {
		return nil
	}
	inMap := deepCopyMap(sample.Inbound)
	tag := tpl.ID
	inMap["tag"] = tag
	if ss, _ := inMap["streamSettings"].(map[string]any); ss != nil && ss["security"] == "reality" {
		if rs, _ := ss["realitySettings"].(map[string]any); rs != nil {
			rs["privateKey"] = "$" + xrayconf.TokRealityPrivateKey
			rs["shortIds"] = []any{"$" + xrayconf.TokRealityShortID}
			if names := anyList(rs["serverNames"]); len(names) == 1 && str(names[0]) == xrayconf.SampleContext.Domain {
				rs["serverNames"] = []any{"$" + xrayconf.TokNodeDomain}
			}
		}
	}
	base, err := xrayconf.ParseBase(xrayconf.DefaultBaseJSON)
	if err != nil {
		base = map[string]any{}
	}
	base["inbounds"] = []any{inMap}
	pretty, err := xrayconf.MarshalIndent(base)
	if err != nil {
		return nil
	}
	sampleCp := *sample
	sampleCp.Tag = tag
	rules, _ := legacyRulesFromInbounds([]*xrayconf.RenderedInbound{&sampleCp})
	for i := range rules {
		if rules[i].Domain == xrayconf.SampleContext.Domain {
			rules[i].Domain = "$" + xrayconf.TokNodeDomain
		}
	}
	return &store.XrayTemplate{
		ID:         tpl.ID,
		Title:      firstNonEmpty(tpl.Title, tpl.ID),
		Summary:    tpl.Summary,
		ConfigJSON: string(pretty),
		Ports:      rules,
	}
}
