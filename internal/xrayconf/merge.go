package xrayconf

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// MergeConfigs adds the incoming inbounds, outbounds and rules to a copy of dst.
func MergeConfigs(dst map[string]any, dstRules []PortRule, src map[string]any, srcRules []PortRule) (map[string]any, []PortRule, map[string]string) {
	doc := deepCopy(dst)
	if doc == nil {
		doc = map[string]any{}
	}
	incoming := deepCopy(src)
	inbounds, _ := doc["inbounds"].([]any)
	srcInbounds, _ := incoming["inbounds"].([]any)
	used := InboundByTagMap(doc)
	reserved := InboundByTagMap(incoming)
	var apiTag string
	for _, raw := range inbounds {
		in, _ := raw.(map[string]any)
		tag, _ := in["tag"].(string)
		if in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API") {
			apiTag = tag
			break
		}
	}
	renamed := map[string]string{}
	var incomingTags []any
	for _, raw := range srcInbounds {
		in, _ := raw.(map[string]any)
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)
		isAPI := in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API")
		if isAPI {
			if apiTag != "" {
				if tag != apiTag {
					renamed[tag] = apiTag
				}
				continue
			}
			apiTag = tag
		}
		if tag != "" {
			next := tag
			if used[next] != nil {
				for n := 2; ; n++ {
					next = tag + "-" + strconv.Itoa(n)
					if used[next] == nil && reserved[next] == nil {
						break
					}
				}
				in["tag"] = next
				renamed[tag] = next
			}
			used[next] = in
			if !isAPI {
				incomingTags = append(incomingTags, next)
			}
		}
		inbounds = append(inbounds, raw)
	}
	if len(srcInbounds) > 0 {
		doc["inbounds"] = inbounds
	}

	outbounds, _ := doc["outbounds"].([]any)
	srcOutbounds, _ := incoming["outbounds"].([]any)
	outboundTags := map[string]bool{}
	for _, raw := range outbounds {
		out, _ := raw.(map[string]any)
		tag, _ := out["tag"].(string)
		outboundTags[tag] = true
	}
	for _, raw := range srcOutbounds {
		out, _ := raw.(map[string]any)
		tag, _ := out["tag"].(string)
		if !outboundTags[tag] {
			outbounds = append(outbounds, raw)
			outboundTags[tag] = true
		}
	}
	if len(srcOutbounds) > 0 {
		doc["outbounds"] = outbounds
	}

	routeTag := func(tag string) string {
		if next := renamed[strings.TrimSpace(tag)]; next != "" {
			return next
		}
		return tag
	}
	srcRouting, _ := incoming["routing"].(map[string]any)
	srcRoutes, _ := srcRouting["rules"].([]any)
	if len(srcRoutes) > 0 {
		routing, _ := doc["routing"].(map[string]any)
		if routing == nil {
			routing = map[string]any{}
			doc["routing"] = routing
		}
		routes, _ := routing["rules"].([]any)
		var incomingRoutes []any
		for _, raw := range srcRoutes {
			rule, _ := raw.(map[string]any)
			rawTags := rule["inboundTag"]
			tags, hasTags := rawTags.([]any)
			for i, rawTag := range tags {
				if tag, ok := rawTag.(string); ok {
					tags[i] = routeTag(tag)
				}
			}
			// Limit unscoped rules to incoming inbounds before comparing or moving them.
			if rule != nil && len(incomingTags) > 0 && (rawTags == nil || (hasTags && len(tags) == 0)) {
				rule["inboundTag"] = slices.Clone(incomingTags)
			}
			if slices.ContainsFunc(routes, func(existing any) bool { return reflect.DeepEqual(existing, raw) }) {
				continue
			}
			if len(incomingTags) == 0 {
				routes = append(routes, raw)
			} else {
				incomingRoutes = append(incomingRoutes, raw)
			}
		}
		routing["rules"] = append(incomingRoutes, routes...)
	}

	rules := make([]PortRule, 0, len(dstRules)+len(srcRules))
	seen := map[string]bool{}
	addRule := func(rule PortRule) {
		normalized := rule
		normalized.Proto = strings.ToLower(strings.TrimSpace(rule.Proto))
		if normalized.Proto == "" {
			normalized.Proto = "tcp"
		}
		key, _ := json.Marshal(normalized)
		if !seen[string(key)] {
			seen[string(key)] = true
			rule.ExtraDomains = slices.Clone(rule.ExtraDomains)
			rules = append(rules, rule)
		}
	}
	for _, rule := range dstRules {
		addRule(rule)
	}
	for _, rule := range srcRules {
		rule.InboundTag = routeTag(rule.InboundTag)
		addRule(rule)
	}
	return doc, rules, renamed
}
