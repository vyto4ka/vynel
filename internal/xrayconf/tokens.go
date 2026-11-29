package xrayconf

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

// Closed set of node tokens allowed in Xray templates and node configs.
// Matching only known uppercase tokens ensures nginx variables ($host, $uri) and regex anchors ($)
// are never touched.
const (
	TokNodeDomain        = "NODE_DOMAIN"
	TokNodeIP            = "NODE_IP"
	TokNodeCode          = "NODE_CODE"
	TokNodeName          = "NODE_NAME"
	TokNodeFlag          = "NODE_FLAG"
	TokNodeCountry       = "NODE_COUNTRY"
	TokRealityPrivateKey = "REALITY_PRIVATE_KEY"
	TokRealityShortID    = "REALITY_SHORT_ID"
)

// KnownNodeTokens lists all supported tokens in display order.
var KnownNodeTokens = []string{
	TokNodeDomain,
	TokNodeIP,
	TokNodeCode,
	TokNodeName,
	TokNodeFlag,
	TokNodeCountry,
	TokRealityPrivateKey,
	TokRealityShortID,
}

var nodeTokenRe = regexp.MustCompile(`\$\{(NODE_DOMAIN|NODE_IP|NODE_CODE|NODE_NAME|NODE_FLAG|NODE_COUNTRY|REALITY_PRIVATE_KEY|REALITY_SHORT_ID)\}|\$(NODE_DOMAIN|NODE_IP|NODE_CODE|NODE_NAME|NODE_FLAG|NODE_COUNTRY|REALITY_PRIVATE_KEY|REALITY_SHORT_ID)\b`)

func tokenNameFromMatch(m string) string {
	if strings.HasPrefix(m, "${") && strings.HasSuffix(m, "}") {
		return m[2 : len(m)-1]
	}
	return strings.TrimPrefix(m, "$")
}

// NodeTokenValues builds the base node-level token map from NodeContext.
func NodeTokenValues(ctx NodeContext) map[string]string {
	return map[string]string{
		TokNodeDomain:  strings.TrimSpace(ctx.Domain),
		TokNodeIP:      strings.TrimSpace(ctx.ListenIP),
		TokNodeCode:    strings.TrimSpace(ctx.Code),
		TokNodeName:    strings.TrimSpace(ctx.Name),
		TokNodeFlag:    CountryFlag(ctx.Country),
		TokNodeCountry: strings.ToUpper(strings.TrimSpace(ctx.Country)),
	}
}

// ExpandNodeTokensString replaces known $TOKEN / ${TOKEN} placeholders in s.
// If a token has no value in vals, it is replaced with "".
func ExpandNodeTokensString(s string, vals map[string]string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	return nodeTokenRe.ReplaceAllStringFunc(s, func(m string) string {
		return vals[tokenNameFromMatch(m)]
	})
}

// ExpandNodeTokensValue recursively expands known node tokens in a decoded JSON value (returning a deep copy).
func ExpandNodeTokensValue(v any, vals map[string]string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, elem := range x {
			out[k] = ExpandNodeTokensValue(elem, vals)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = ExpandNodeTokensValue(elem, vals)
		}
		return out
	case string:
		return ExpandNodeTokensString(x, vals)
	default:
		return normalize(v)
	}
}

// UsedNodeTokens returns the sorted unique list of known tokens referenced in raw.
func UsedNodeTokens(raw string) []string {
	matches := nodeTokenRe.FindAllString(raw, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		name := tokenNameFromMatch(m)
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ContainsToken reports whether v (string or JSON structure) references a specific known token.
func ContainsToken(v any, tokenName string) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	for _, t := range UsedNodeTokens(string(b)) {
		if t == tokenName {
			return true
		}
	}
	return false
}

// NewShortID generates a random 8-byte hex Reality shortId (16 hex characters).
func NewShortID() (string, error) {
	return randomHex(8)
}

// EnsureInboundSecrets ensures existing contains generated REALITY_PRIVATE_KEY and REALITY_SHORT_ID
// whenever inboundMap references those tokens. Existing secrets are preserved across updates.
func EnsureInboundSecrets(inboundMap map[string]any, existing map[string]any) (map[string]any, bool, error) {
	out := map[string]any{}
	for k, v := range existing {
		out[k] = v
	}
	changed := false
	if ContainsToken(inboundMap, TokRealityPrivateKey) {
		if s, _ := out[TokRealityPrivateKey].(string); strings.TrimSpace(s) == "" {
			priv, _, err := NewX25519()
			if err != nil {
				return nil, false, err
			}
			out[TokRealityPrivateKey] = priv
			changed = true
		}
	}
	if ContainsToken(inboundMap, TokRealityShortID) {
		if s, _ := out[TokRealityShortID].(string); strings.TrimSpace(s) == "" {
			sid, err := NewShortID()
			if err != nil {
				return nil, false, err
			}
			out[TokRealityShortID] = sid
			changed = true
		}
	}
	return out, changed, nil
}

// CheckTemplateSecrets warns when a template hardcodes a literal Reality privateKey instead of
// $REALITY_PRIVATE_KEY (meaning every node created from it would share the same key).
func CheckTemplateSecrets(doc map[string]any) []string {
	var warnings []string
	inbounds, _ := doc["inbounds"].([]any)
	for _, raw := range inbounds {
		in, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := in["tag"].(string)
		ss, _ := in["streamSettings"].(map[string]any)
		if ss == nil || ss["security"] != "reality" {
			continue
		}
		rs, _ := ss["realitySettings"].(map[string]any)
		if rs == nil {
			continue
		}
		pk, _ := rs["privateKey"].(string)
		pk = strings.TrimSpace(pk)
		if pk != "" && !ContainsToken(pk, TokRealityPrivateKey) {
			if tag != "" {
				warnings = append(warnings, "inbound "+tag+" contains a literal privateKey; use $REALITY_PRIVATE_KEY so each node gets its own key")
			} else {
				warnings = append(warnings, "inbound contains a literal privateKey; use $REALITY_PRIVATE_KEY so each node gets its own key")
			}
		}
	}
	return warnings
}
