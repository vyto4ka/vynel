package xrayconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ExtractedClient represents a client entry found in a pasted Xray config.json so the admin can
// optionally import existing users into the panel with the same UUIDs.
type ExtractedClient struct {
	ID         string `json:"id"`
	Email      string `json:"email,omitempty"`
	Flow       string `json:"flow,omitempty"`
	InboundTag string `json:"inboundTag,omitempty"`
}

// AnalyzedConfig is the result of parsing and sanitizing a pasted/uploaded Xray config.json.
type AnalyzedConfig struct {
	ConfigJSON string            `json:"configJson"`
	Doc        map[string]any    `json:"-"`
	Ports      []PortRule        `json:"ports"`
	Needs      NodeNeeds         `json:"needs"`
	Clients    []ExtractedClient `json:"clients,omitempty"`
	Notes      []string          `json:"notes,omitempty"`
	Warnings   []string          `json:"warnings,omitempty"`
}

var (
	letsEncryptCertRe = regexp.MustCompile(`^/etc/letsencrypt/live/([^/]+)/fullchain\.pem$`)
	letsEncryptKeyRe  = regexp.MustCompile(`^/etc/letsencrypt/live/([^/]+)/privkey\.pem$`)
	acmeShCertRe      = regexp.MustCompile(`^/(?:root|etc)/\.?acme\.sh/([^/_]+)(?:_ecc)?/(?:fullchain\.cer|[^/]+\.cer)$`)
	acmeShKeyRe       = regexp.MustCompile(`^/(?:root|etc)/\.?acme\.sh/([^/_]+)(?:_ecc)?/[^/]+\.key$`)
)

// StripJSONC removes // line comments, /* block comments */, and trailing commas before } or ]
// while preserving string literals untouched.
func StripJSONC(raw string) []byte {
	var out bytes.Buffer
	out.Grow(len(raw))
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inStr {
			out.WriteByte(c)
			if c == '\\' && i+1 < len(raw) {
				i++
				out.WriteByte(raw[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(raw) && raw[i+1] == '/' {
			i += 2
			for i < len(raw) && raw[i] != '\n' {
				i++
			}
			if i < len(raw) {
				out.WriteByte('\n')
			}
			continue
		}
		if c == '/' && i+1 < len(raw) && raw[i+1] == '*' {
			i += 2
			for i+1 < len(raw) && (raw[i] != '*' || raw[i+1] != '/') {
				if raw[i] == '\n' {
					out.WriteByte('\n')
				}
				i++
			}
			i++
			continue
		}
		out.WriteByte(c)
	}

	// Second pass: drop trailing commas before } or ].
	cleaned := out.Bytes()
	var res bytes.Buffer
	res.Grow(len(cleaned))
	inStr = false
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if inStr {
			res.WriteByte(c)
			if c == '\\' && i+1 < len(cleaned) {
				i++
				res.WriteByte(cleaned[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			res.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(cleaned) && (cleaned[j] == ' ' || cleaned[j] == '\t' || cleaned[j] == '\r' || cleaned[j] == '\n') {
				j++
			}
			if j < len(cleaned) && (cleaned[j] == '}' || cleaned[j] == ']') {
				continue
			}
		}
		res.WriteByte(c)
	}
	return res.Bytes()
}

// ParseConfigJSON decodes a full or partial Xray config.json (allowing JSONC comments and trailing commas).
func ParseConfigJSON(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("config.json is empty")
	}
	var doc map[string]any
	if err := json.Unmarshal(StripJSONC(trimmed), &doc); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("config.json must be a JSON object")
	}
	normalizeTree(doc)
	return doc, nil
}

// AnalyzeConfig inspects a pasted Xray config.json (or a single inbound object), strips panel-owned
// API/stats/policy sections, converts certbot/acme.sh paths to vynel:cert:<domain>, extracts clients
// for optional user import, and auto-detects PortRule entries.
func AnalyzeConfig(raw string, tokenizeForTemplate bool) (*AnalyzedConfig, error) {
	doc, err := ParseConfigJSON(raw)
	if err != nil {
		return nil, err
	}
	var notes []string

	// Support pasting a single inbound object directly ({ "protocol": "vless", "port": 443, ... }).
	if _, hasInbounds := doc["inbounds"]; !hasInbounds {
		if _, hasProto := doc["protocol"]; hasProto {
			doc = map[string]any{"inbounds": []any{doc}}
			notes = append(notes, "single inbound object wrapped into config.json")
		}
	}

	// Strip panel-managed top-level sections.
	var stripped []string
	for _, k := range SystemKeys {
		if _, ok := doc[k]; ok {
			delete(doc, k)
			stripped = append(stripped, k)
		}
	}
	if len(stripped) > 0 {
		notes = append(notes, "removed panel-managed sections: "+strings.Join(stripped, ", "))
	}

	rawInbounds, _ := doc["inbounds"].([]any)
	if len(rawInbounds) == 0 {
		return nil, fmt.Errorf("config.json contains no inbounds")
	}

	seenTags := map[string]bool{}
	for _, raw := range rawInbounds {
		in, _ := raw.(map[string]any)
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)
		if tag == "" || (in["protocol"] == "dokodemo-door" && (tag == "api" || tag == "API")) {
			continue
		}
		if seenTags[tag] {
			return nil, fmt.Errorf("duplicate inbound tag %q", tag)
		}
		seenTags[tag] = true
	}
	var keptInbounds []any
	seenClientIDs := map[string]bool{}
	var clients []ExtractedClient

	for idx, item := range rawInbounds {
		in, ok := item.(map[string]any)
		if !ok {
			continue
		}
		proto, _ := in["protocol"].(string)
		tag, _ := in["tag"].(string)
		tag = strings.TrimSpace(tag)

		// Drop Xray's gRPC API dokodemo-door inbound; BuildConfig injects its own API listener.
		if proto == "dokodemo-door" && (tag == "api" || tag == "API") {
			notes = append(notes, "removed api dokodemo-door inbound (managed by the panel)")
			continue
		}

		if tag == "" {
			base := proto
			if base == "" {
				base = "inbound"
			}
			tag = base + "-" + strconv.Itoa(idx+1)
			for seenTags[tag] {
				idx++
				tag = base + "-" + strconv.Itoa(idx+1)
			}
			in["tag"] = tag
			seenTags[tag] = true
			notes = append(notes, fmt.Sprintf("assigned tag %q to untagged inbound", tag))
		}

		// Extract existing clients and preserve any non-default flow hint viainbound settings/flow.
		if settings, _ := in["settings"].(map[string]any); settings != nil && AcceptsClients(proto) {
			if rawClients, _ := settings["clients"].([]any); len(rawClients) > 0 {
				var firstFlow string
				for _, cRaw := range rawClients {
					cm, ok := cRaw.(map[string]any)
					if !ok {
						continue
					}
					cid := firstNonEmptyStr(cm["id"], cm["password"], cm["auth"])
					email, _ := cm["email"].(string)
					flow, _ := cm["flow"].(string)
					if firstFlow == "" && flow != "" {
						firstFlow = flow
					}
					if cid != "" && !seenClientIDs[cid] {
						seenClientIDs[cid] = true
						clients = append(clients, ExtractedClient{
							ID:         cid,
							Email:      email,
							Flow:       flow,
							InboundTag: tag,
						})
					}
				}
				// Preserve explicit client flow on the inbound's settings["flow"] when needed
				// (Xray ignores unknown keys in VLESS settings, or we read settings.clients[0].flow).
				// Even cleaner: keep zero clients in settings["clients"] and infer Vision for
				// vless+raw/tcp+reality, or store non-standard flow in settings["vynelFlow"]? No:
				// keep config.json 100% pure Xray JSON! Standard VLESS Reality raw/tcp defaults to
				// xtls-rprx-vision automatically; if VLESS TCP+TLS had xtls-rprx-vision, keep a
				// placeholder or let InboundDefaultFlow detect it cleanly.
				_ = firstFlow
				settings["clients"] = []any{}
			}
		}

		// Convert certbot / acme.sh certificate file paths to vynel:cert:<domain> / vynel:key:<domain>.
		if ss, _ := in["streamSettings"].(map[string]any); ss != nil {
			if ts, _ := ss["tlsSettings"].(map[string]any); ts != nil {
				if certs, _ := ts["certificates"].([]any); len(certs) > 0 {
					for _, cRaw := range certs {
						cm, ok := cRaw.(map[string]any)
						if !ok {
							continue
						}
						cf, _ := cm["certificateFile"].(string)
						kf, _ := cm["keyFile"].(string)
						if dom := matchCertDomain(cf); dom != "" {
							cm["certificateFile"] = "vynel:cert:" + dom
							if matchKeyDomain(kf) == dom || kf != "" {
								cm["keyFile"] = "vynel:key:" + dom
							}
							notes = append(notes, fmt.Sprintf("%s: replaced certificate paths for %s with panel-managed vynel:cert:%s", tag, dom, dom))
						}
					}
				}
			}
			if tokenizeForTemplate && ss["security"] == "reality" {
				if rs, _ := ss["realitySettings"].(map[string]any); rs != nil {
					if pk, _ := rs["privateKey"].(string); pk != "" && !ContainsToken(pk, TokRealityPrivateKey) {
						rs["privateKey"] = "$" + TokRealityPrivateKey
						notes = append(notes, fmt.Sprintf("%s: replaced privateKey with $REALITY_PRIVATE_KEY", tag))
					}
					if sids := stringSlice(rs["shortIds"]); len(sids) > 0 && !ContainsToken(rs["shortIds"], TokRealityShortID) {
						rs["shortIds"] = []any{"$" + TokRealityShortID}
						notes = append(notes, fmt.Sprintf("%s: replaced shortIds with $REALITY_SHORT_ID", tag))
					}
				}
			}
		}

		keptInbounds = append(keptInbounds, in)
	}
	if len(keptInbounds) == 0 {
		return nil, fmt.Errorf("config.json has no proxy inbounds after removing api inbound")
	}
	doc["inbounds"] = keptInbounds

	// Clean api -> api rule from routing.rules if present.
	if routing, _ := doc["routing"].(map[string]any); routing != nil {
		if rules, _ := routing["rules"].([]any); len(rules) > 0 {
			var keptRules []any
			for _, rRaw := range rules {
				rm, ok := rRaw.(map[string]any)
				if !ok {
					continue
				}
				if ot, _ := rm["outboundTag"].(string); ot == "api" || ot == "API" {
					inTags := stringSlice(rm["inboundTag"])
					if len(inTags) == 1 && (inTags[0] == "api" || inTags[0] == "API") {
						continue
					}
				}
				keptRules = append(keptRules, rm)
			}
			routing["rules"] = keptRules
		}
	}

	if len(clients) > 0 {
		notes = append(notes, fmt.Sprintf("found %d client(s) in settings.clients (available for user import)", len(clients)))
	}

	ports, detectNotes := DetectPortRules(doc)
	notes = append(notes, detectNotes...)
	needs := ComputeNodeNeeds(doc, ports)
	var warnings []string
	if !tokenizeForTemplate {
		// On a single node literal privateKey is completely normal; warnings are for templates.
	} else {
		warnings = CheckTemplateSecrets(doc)
	}

	pretty, err := MarshalIndent(doc)
	if err != nil {
		return nil, err
	}
	return &AnalyzedConfig{
		ConfigJSON: string(pretty),
		Doc:        doc,
		Ports:      ports,
		Needs:      needs,
		Clients:    clients,
		Notes:      notes,
		Warnings:   warnings,
	}, nil
}

func matchCertDomain(path string) string {
	path = strings.TrimSpace(path)
	if m := letsEncryptCertRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	if m := acmeShCertRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	return ""
}

func matchKeyDomain(path string) string {
	path = strings.TrimSpace(path)
	if m := letsEncryptKeyRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	if m := acmeShKeyRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	return ""
}

func firstNonEmptyStr(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
