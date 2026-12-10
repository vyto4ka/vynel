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
	doc, rules, renamed, _ := MergeConfigsWithPortRuleIndexes(dst, dstRules, src, srcRules)
	return doc, rules, renamed
}

// MergeConfigsWithPortRuleIndexes also returns the original index in srcRules for each
// merged port rule, or -1 for a rule retained from dstRules.
func MergeConfigsWithPortRuleIndexes(dst map[string]any, dstRules []PortRule, src map[string]any, srcRules []PortRule) (map[string]any, []PortRule, map[string]string, []int) {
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
		tag = strings.TrimSpace(tag)
		if in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API") {
			apiTag = tag
			break
		}
	}
	renamed := map[string]string{}
	seenIncoming := map[string]bool{}
	var incomingTags []any
	for _, raw := range srcInbounds {
		in, ok := raw.(map[string]any)
		if !ok || in == nil {
			inbounds = append(inbounds, raw)
			continue
		}
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)
		isAPI := in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API")
		if isAPI {
			if apiTag != "" {
				if tag != apiTag && !seenIncoming[tag] {
					renamed[tag] = apiTag
				}
				seenIncoming[tag] = true
				continue
			}
		}
		baseTag := tag
		if baseTag == "" {
			proto, _ := in["protocol"].(string)
			baseTag = nonEmpty(strings.TrimSpace(proto), "inbound") + "-in"
		}
		next := baseTag
		if used[next] != nil || (tag == "" && reserved[next] != nil) {
			for n := 2; ; n++ {
				next = baseTag + "-" + strconv.Itoa(n)
				if used[next] == nil && reserved[next] == nil {
					break
				}
			}
		}
		in["tag"] = next
		used[next] = in
		if tag != "" {
			// References to duplicate incoming tags still target the first inbound.
			if next != tag && !seenIncoming[tag] {
				renamed[tag] = next
			}
			seenIncoming[tag] = true
		}
		if isAPI {
			apiTag = next
		} else {
			incomingTags = append(incomingTags, next)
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
		tag = strings.TrimSpace(tag)
		if next := renamed[tag]; next != "" {
			return next
		}
		return tag
	}
	srcRouting, _ := incoming["routing"].(map[string]any)
	if _, ok := doc["dns"]; !ok {
		if dns, ok := incoming["dns"]; ok {
			doc["dns"] = dns
		}
	}
	if len(srcRouting) > 0 {
		routing, _ := doc["routing"].(map[string]any)
		if routing == nil {
			routing = map[string]any{}
			doc["routing"] = routing
		}
		for _, k := range []string{"domainStrategy", "domainMatcher"} {
			if _, exists := routing[k]; !exists {
				if v, ok := srcRouting[k]; ok {
					routing[k] = v
				}
			}
		}
		balancerRenames := mergeRoutingBalancers(routing, srcRouting)
		srcRoutes, _ := srcRouting["rules"].([]any)
		for _, raw := range srcRoutes {
			rule, _ := raw.(map[string]any)
			switch tags := rule["inboundTag"].(type) {
			case string:
				parts := strings.Split(tags, ",")
				for i, tag := range parts {
					parts[i] = routeTag(tag)
				}
				rule["inboundTag"] = strings.Join(parts, ",")
			case []any:
				for i, rawTag := range tags {
					if tag, ok := rawTag.(string); ok {
						tags[i] = routeTag(tag)
					}
				}
			}
			if tag, _ := rule["balancerTag"].(string); balancerRenames[tag] != "" {
				rule["balancerTag"] = balancerRenames[tag]
			}
		}
		routes, _ := routing["rules"].([]any)
		if len(srcRoutes) > 0 && !reflect.DeepEqual(routes, srcRoutes) {
			for _, raw := range srcRoutes {
				rule, _ := raw.(map[string]any)
				if rule != nil && len(incomingTags) > 0 && len(routingInboundTags(rule)) == 0 {
					rule["inboundTag"] = slices.Clone(incomingTags)
				}
			}
			if len(incomingTags) == 0 {
				// Rules without incoming inbounds cannot be scoped, so they must not outrank dst rules.
				routing["rules"] = append(routes, srcRoutes...)
			} else {
				routing["rules"] = append(srcRoutes, routes...)
			}
			uniqueRuleTags(routing["rules"].([]any))
		}
	}

	rules := make([]PortRule, 0, len(dstRules)+len(srcRules))
	indexes := make([]int, 0, cap(rules))
	seen := map[string]bool{}
	addRule := func(rule PortRule, index int) {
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
			indexes = append(indexes, index)
		}
	}
	for _, rule := range dstRules {
		addRule(rule, -1)
	}
	for i, rule := range srcRules {
		rule.InboundTag = routeTag(rule.InboundTag)
		addRule(rule, i)
	}
	return doc, rules, renamed, indexes
}

func mergeRoutingBalancers(routing, srcRouting map[string]any) map[string]string {
	rawSrc, ok := srcRouting["balancers"]
	if !ok {
		return nil
	}
	if _, exists := routing["balancers"]; !exists {
		routing["balancers"] = rawSrc
		return nil
	}
	src, ok := rawSrc.([]any)
	if !ok || len(src) == 0 {
		return nil
	}
	dst, _ := routing["balancers"].([]any)

	used := map[string]map[string]any{}
	for _, raw := range dst {
		if balancer, ok := raw.(map[string]any); ok {
			tag, _ := balancer["tag"].(string)
			used[tag] = balancer
		}
	}
	reserved := map[string]bool{}
	for _, raw := range src {
		if balancer, ok := raw.(map[string]any); ok {
			tag, _ := balancer["tag"].(string)
			reserved[tag] = true
		}
	}
	renamed := map[string]string{}
	for _, raw := range src {
		balancer, ok := raw.(map[string]any)
		if !ok || balancer == nil {
			continue
		}
		tag, _ := balancer["tag"].(string)
		if reflect.DeepEqual(used[tag], balancer) {
			continue
		}
		next := tag
		if used[next] != nil {
			for n := 2; ; n++ {
				next = tag + "-" + strconv.Itoa(n)
				if used[next] == nil && !reserved[next] {
					break
				}
			}
			balancer["tag"] = next
			renamed[tag] = next
		}
		used[next] = balancer
		dst = append(dst, balancer)
	}
	routing["balancers"] = dst
	return renamed
}
