package subscription

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

// strictXrayDoc mirrors Xray-core v26 infra/conf JSON schema for strict field & semantic validation
// without pulling extra transitive modules into go.mod.
type strictXrayDoc struct {
	Log *struct {
		Loglevel string `json:"loglevel"`
	} `json:"log"`
	DNS *struct {
		Tag           string `json:"tag"`
		Servers       []any  `json:"servers"`
		QueryStrategy string `json:"queryStrategy"`
	} `json:"dns"`
	Inbounds []struct {
		Tag      string         `json:"tag"`
		Listen   string         `json:"listen"`
		Port     int            `json:"port"`
		Protocol string         `json:"protocol"`
		Settings map[string]any `json:"settings"`
		Sniffing map[string]any `json:"sniffing"`
	} `json:"inbounds"`
	Outbounds []struct {
		Tag            string         `json:"tag"`
		Protocol       string         `json:"protocol"`
		SendThrough    string         `json:"sendThrough"`
		Settings       map[string]any `json:"settings"`
		StreamSettings map[string]any `json:"streamSettings"`
		Mux            map[string]any `json:"mux"`
	} `json:"outbounds"`
	Routing *struct {
		DomainStrategy string `json:"domainStrategy"`
		DomainMatcher  string `json:"domainMatcher"`
		Balancers      []struct {
			Tag         string   `json:"tag"`
			Selector    []string `json:"selector"`
			FallbackTag string   `json:"fallbackTag"`
			Strategy    struct {
				Type     string          `json:"type"`
				Settings json.RawMessage `json:"settings"`
			} `json:"strategy"`
		} `json:"balancers"`
		Rules []struct {
			Type        string   `json:"type"`
			RuleTag     string   `json:"ruleTag"`
			InboundTag  []string `json:"inboundTag"`
			OutboundTag string   `json:"outboundTag"`
			BalancerTag string   `json:"balancerTag"`
			Domain      []string `json:"domain"`
			IP          []string `json:"ip"`
			Port        any      `json:"port"`
			Network     string   `json:"network"`
			Protocol    []string `json:"protocol"`
			Process     []string `json:"process"`
		} `json:"rules"`
	} `json:"routing"`
	Stats            map[string]any `json:"stats"`
	Observatory      map[string]any `json:"observatory"`
	BurstObservatory *struct {
		SubjectSelector []string `json:"subjectSelector"`
		PingConfig      *struct {
			Destination  string `json:"destination"`
			Connectivity string `json:"connectivity"`
			Interval     string `json:"interval"`
			Sampling     int    `json:"sampling"`
			Timeout      string `json:"timeout"`
			HTTPMethod   string `json:"httpMethod"`
		} `json:"pingConfig"`
	} `json:"burstObservatory"`
}

type strictLeastLoadSettings struct {
	Expected  int32    `json:"expected"`
	MaxRTT    string   `json:"maxRTT"`
	Tolerance float64  `json:"tolerance"`
	Baselines []string `json:"baselines"`
	Costs     []struct {
		Regexp bool    `json:"regexp"`
		Match  string  `json:"match"`
		Value  float32 `json:"value"`
	} `json:"costs"`
}

// validateXrayConfigInProcess strictly validates a generated Xray client JSON config against
// Xray-core v26 schema, referential integrity, and client safety invariants (and additionally
// runs real `xray run -test -c` when XRAY_BIN is provided in the environment).
func validateXrayConfigInProcess(t *testing.T, cfg map[string]any) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal xray config: %v", err)
	}
	var strictMap map[string]any
	if err := json.Unmarshal(raw, &strictMap); err != nil {
		t.Fatalf("clone xray config: %v", err)
	}
	delete(strictMap, "remarks")
	delete(strictMap, "meta")
	strictRaw, err := json.Marshal(strictMap)
	if err != nil {
		t.Fatalf("marshal strict xray config: %v", err)
	}
	var doc strictXrayDoc
	dec := json.NewDecoder(bytes.NewReader(strictRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("xray strict JSON schema rejected config: %v\n%s", err, strictRaw)
	}
	if doc.Observatory != nil && doc.BurstObservatory != nil {
		t.Fatalf("xray forbids observatory and burstObservatory simultaneously:\n%s", strictRaw)
	}
	if len(doc.Inbounds) == 0 || len(doc.Outbounds) == 0 || doc.Routing == nil {
		t.Fatalf("incomplete xray config (inbounds=%d outbounds=%d routing=%v)", len(doc.Inbounds), len(doc.Outbounds), doc.Routing != nil)
	}
	for _, in := range doc.Inbounds {
		if in.Protocol == "mixed" {
			t.Fatalf("local inbound uses mixed protocol (breaks Happ iOS): %+v", in)
		}
		if in.Tag == "" || in.Port <= 0 {
			t.Fatalf("invalid local inbound: %+v", in)
		}
	}
	outboundTags := map[string]bool{}
	for _, ob := range doc.Outbounds {
		if ob.Tag == "" || ob.Protocol == "" {
			t.Fatalf("invalid outbound: %+v", ob)
		}
		if outboundTags[ob.Tag] {
			t.Fatalf("duplicate outbound tag %q", ob.Tag)
		}
		outboundTags[ob.Tag] = true
	}
	balancerTags := map[string]bool{}
	for _, b := range doc.Routing.Balancers {
		if b.Tag == "" || len(b.Selector) == 0 {
			t.Fatalf("invalid balancer: %+v", b)
		}
		balancerTags[b.Tag] = true
		if b.FallbackTag == "" || b.FallbackTag == "direct" || b.FallbackTag == "block" || !outboundTags[b.FallbackTag] {
			t.Fatalf("unsafe or missing fallbackTag %q (outbounds=%v)", b.FallbackTag, outboundTags)
		}
		matched := 0
		for tag := range outboundTags {
			for _, sel := range b.Selector {
				if strings.HasPrefix(tag, sel) {
					matched++
					break
				}
			}
		}
		if matched < 2 {
			t.Fatalf("balancer %q selector %v matched only %d outbounds", b.Tag, b.Selector, matched)
		}
		switch b.Strategy.Type {
		case "leastPing", "roundRobin", "random":
		case "leastLoad":
			var ll strictLeastLoadSettings
			ldec := json.NewDecoder(bytes.NewReader(b.Strategy.Settings))
			ldec.DisallowUnknownFields()
			if err := ldec.Decode(&ll); err != nil {
				t.Fatalf("invalid leastLoad settings: %v\n%s", err, b.Strategy.Settings)
			}
			if ll.Expected < 1 {
				t.Fatalf("leastLoad expected must be >=1, got %d", ll.Expected)
			}
			if ll.MaxRTT != "" {
				if _, err := time.ParseDuration(ll.MaxRTT); err != nil {
					t.Fatalf("invalid leastLoad maxRTT %q: %v", ll.MaxRTT, err)
				}
			}
			for _, bl := range ll.Baselines {
				if _, err := time.ParseDuration(bl); err != nil {
					t.Fatalf("invalid leastLoad baseline %q: %v", bl, err)
				}
			}
			for _, c := range ll.Costs {
				if c.Value <= 0 || c.Match == "" {
					t.Fatalf("invalid leastLoad cost entry: %+v", c)
				}
				if c.Regexp {
					if _, err := regexp.Compile(c.Match); err != nil {
						t.Fatalf("invalid leastLoad cost regexp %q: %v", c.Match, err)
					}
				}
			}
		default:
			t.Fatalf("unknown balancer strategy %q", b.Strategy.Type)
		}
	}
	if doc.BurstObservatory != nil {
		if len(doc.BurstObservatory.SubjectSelector) == 0 || doc.BurstObservatory.PingConfig == nil {
			t.Fatalf("incomplete burstObservatory: %+v", doc.BurstObservatory)
		}
		pc := doc.BurstObservatory.PingConfig
		if u, err := url.Parse(pc.Destination); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			t.Fatalf("invalid burstObservatory destination %q", pc.Destination)
		}
		if d, err := time.ParseDuration(pc.Interval); err != nil || d < 10*time.Second {
			t.Fatalf("invalid burstObservatory interval %q: %v", pc.Interval, err)
		}
		if d, err := time.ParseDuration(pc.Timeout); err != nil || d <= 0 {
			t.Fatalf("invalid burstObservatory timeout %q: %v", pc.Timeout, err)
		}
		if pc.Sampling < 1 {
			t.Fatalf("invalid burstObservatory sampling %d", pc.Sampling)
		}
	}
	for i, rule := range doc.Routing.Rules {
		if rule.Type != "field" {
			t.Fatalf("rule #%d invalid type %q", i, rule.Type)
		}
		hasOut, hasBal := rule.OutboundTag != "", rule.BalancerTag != ""
		if hasOut == hasBal {
			t.Fatalf("rule #%d must set exactly one of outboundTag or balancerTag: %+v", i, rule)
		}
		if hasOut && !outboundTags[rule.OutboundTag] {
			t.Fatalf("rule #%d references unknown outboundTag %q", i, rule.OutboundTag)
		}
		if hasBal && !balancerTags[rule.BalancerTag] {
			t.Fatalf("rule #%d references unknown balancerTag %q", i, rule.BalancerTag)
		}
	}
	if xrayBin := os.Getenv("XRAY_BIN"); xrayBin != "" {
		f := filepath.Join(t.TempDir(), "xray-client.json")
		if err := os.WriteFile(f, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(xrayBin, "run", "-test", "-c", f).CombinedOutput(); err != nil {
			t.Fatalf("XRAY_BIN rejected config: %v\n%s\n%s", err, out, raw)
		}
	}
}

// balancerEnv creates NL (Reality + XHTTP TLS), DE (Reality), FI (Hysteria2), and a cascade NL→DE.
// AccessAll is revoked on the main group so individual grants/access rules are tested precisely.
type balFixture struct {
	e       *env
	nl      *store.Node
	de      *store.Node
	fi      *store.Node
	nlReal  *store.NodeInbound
	nlXHTTP *store.NodeInbound
	deReal  *store.NodeInbound
	fiHy2   *store.NodeInbound
	cascade *store.Cascade
	mainGrp *store.Group
}

func newBalancerFixture(t *testing.T) *balFixture {
	t.Helper()
	e := newEnv(t)
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDLimit, "0"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDAllowNone, "true"); err != nil {
		t.Fatal(err)
	}
	mainGrp, err := e.svc.GroupByName(e.ctx, "Основная")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := e.svc.AccessRules(e.ctx, mainGrp.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if err := e.svc.RevokeAccess(e.ctx, actor, mainGrp.ID, r.Kind, r.RefID); err != nil {
			t.Fatal(err)
		}
	}
	nl, err := e.svc.NodeByCode(e.ctx, "NL")
	if err != nil {
		t.Fatal(err)
	}
	de, _, err := e.svc.CreateNode(e.ctx, actor, service.NodeInput{Name: "Германия", Country: "de", Domain: "de.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	fi, _, err := e.svc.CreateNode(e.ctx, actor, service.NodeInput{Name: "Финляндия", Country: "fi", Domain: "fi.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	profReal, err := e.svc.ProfileByName(e.ctx, "Reality")
	if err != nil {
		t.Fatal(err)
	}
	deReal, err := e.svc.AttachProfile(e.ctx, actor, service.AttachInput{NodeID: de.ID, ProfileID: profReal.ID})
	if err != nil {
		t.Fatal(err)
	}
	profXHTTP, err := e.svc.CreateProfile(e.ctx, actor, service.ProfileInput{Name: "XHTTP TLS Bal", TemplateID: "vless-xhttp-tls"})
	if err != nil {
		t.Fatal(err)
	}
	nlXHTTP, err := e.svc.AttachProfile(e.ctx, actor, service.AttachInput{NodeID: nl.ID, ProfileID: profXHTTP.ID, PortOverride: 8445})
	if err != nil {
		t.Fatal(err)
	}
	profHy2, err := e.svc.CreateProfile(e.ctx, actor, service.ProfileInput{Name: "Hysteria2 Bal", TemplateID: "hysteria2"})
	if err != nil {
		t.Fatal(err)
	}
	fiHy2, err := e.svc.AttachProfile(e.ctx, actor, service.AttachInput{NodeID: fi.ID, ProfileID: profHy2.ID, PortOverride: 8443})
	if err != nil {
		t.Fatal(err)
	}
	nlReal, err := e.svc.NodeInboundByTag(e.ctx, "VLESS_NL")
	if err != nil {
		t.Fatal(err)
	}
	casc, err := e.svc.CreateCascade(e.ctx, actor, service.CascadeInput{
		Name: "NL-DE", EntryInboundID: nlReal.ID, ExitInboundID: deReal.ID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &balFixture{
		e: e, nl: nl, de: de, fi: fi,
		nlReal: nlReal, nlXHTTP: nlXHTTP, deReal: deReal, fiHy2: fiHy2,
		cascade: casc, mainGrp: mainGrp,
	}
}

func TestBalancerLifecycleDesiredStateAndAccess(t *testing.T) {
	f := newBalancerFixture(t)

	// Reject fewer than 2 members.
	if _, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "TooSmall", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1}},
	}); err == nil {
		t.Fatal("balancer with 1 member must be rejected")
	}

	b, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "Европа Авто", Remark: "🇪🇺 Европа Авто", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.nlXHTTP.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
			{Kind: "cascade", RefID: f.cascade.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatalf("CreateBalancer: %v", err)
	}

	// User has no direct node access; granting ONLY the balancer must provision them on all
	// member node inbounds AND on the member cascade's entry inbound.
	grant, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
		UserID: f.e.user.ID, Kind: store.GrantBalancer, RefID: b.ID,
	})
	if err != nil {
		t.Fatalf("PutGrant balancer: %v", err)
	}

	states, err := f.e.svc.DesiredStates(f.e.ctx)
	if err != nil {
		t.Fatalf("DesiredStates: %v", err)
	}
	expectMember := func(nodeID int64, tag, email, uuid string) {
		t.Helper()
		want := email + "=" + uuid
		if !slices.Contains(clientsOf(states[nodeID], tag), want) {
			t.Fatalf("node %d inbound %s missing client %s: got %v", nodeID, tag, want, clientsOf(states[nodeID], tag))
		}
	}
	expectMember(f.de.ID, f.deReal.Tag, service.InboundEmail(f.e.user.ID, f.deReal.ID), f.e.user.UUID)
	expectMember(f.nl.ID, f.nlXHTTP.Tag, service.InboundEmail(f.e.user.ID, f.nlXHTTP.ID), f.e.user.UUID)
	expectMember(f.fi.ID, f.fiHy2.Tag, service.InboundEmail(f.e.user.ID, f.fiHy2.ID), f.e.user.UUID)
	expectMember(f.nl.ID, f.nlReal.Tag, service.CascadeEmail(f.e.user.ID, f.cascade.ID), service.CascadeUUID(f.e.user.UUID, f.cascade.ID))

	// Expiring the balancer grant removes the user from every member inbound and cascade.
	past := time.Now().Add(-time.Minute)
	if _, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
		UserID: f.e.user.ID, Kind: store.GrantBalancer, RefID: b.ID, ExpireAt: &past,
	}); err != nil {
		t.Fatal(err)
	}
	states, err = f.e.svc.DesiredStates(f.e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(clientsOf(states[f.de.ID], f.deReal.Tag)) != 1 { // only cascade service user remains on DE exit
		t.Fatalf("expired balancer grant left user on DE: %v", clientsOf(states[f.de.ID], f.deReal.Tag))
	}
	if len(clientsOf(states[f.fi.ID], f.fiHy2.Tag)) != 0 {
		t.Fatalf("expired balancer grant left user on FI: %v", clientsOf(states[f.fi.ID], f.fiHy2.Tag))
	}

	// Re-grant and delete the balancer: trigger must clean up grants and never reuse ID.
	if _, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
		UserID: f.e.user.ID, Kind: store.GrantBalancer, RefID: b.ID,
	}); err != nil {
		t.Fatal(err)
	}
	oldID := b.ID
	if err := f.e.svc.DeleteBalancer(f.e.ctx, actor, b.ID); err != nil {
		t.Fatal(err)
	}
	_ = grant
	gs, err := f.e.svc.Grants(f.e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Kind == store.GrantBalancer && g.RefID == oldID {
			t.Fatalf("orphan balancer grant remained after DeleteBalancer: %+v", g)
		}
	}
	b2, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "Европа Авто 2", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if b2.ID <= oldID {
		t.Fatalf("balancer ID reused: old=%d new=%d", oldID, b2.ID)
	}
}

func TestBalancerXrayCoreInProcessValidation(t *testing.T) {
	f := newBalancerFixture(t)
	r := service.DefaultClientRouting()
	r.BlockAds = true
	r.RUDirect = true
	r.Torrent = "direct"
	r.Direct = []string{"corp.example", "198.51.100.0/24"}
	r.Proxy = []string{"openai.com", "203.0.113.10"}
	r.Block = []string{"ads.example"}
	r.Fragment.Enabled = true
	r.Fragment.Packets = "tlshello"
	r.Fragment.Length = "10-20"
	r.Fragment.Delay = "5-15"
	if err := f.e.svc.SetClientRouting(f.e.ctx, actor, &r); err != nil {
		t.Fatal(err)
	}

	strategies := []struct {
		name     string
		expected int
		weights  []float64
	}{
		{name: service.BalancerLeastPing, expected: 1, weights: []float64{1, 1, 1, 1}},
		{name: service.BalancerLeastLoad, expected: 2, weights: []float64{0.5, 1.0, 1.5, 2.0}},
		{name: service.BalancerRoundRobin, expected: 1, weights: []float64{1, 1, 1, 1}},
		{name: service.BalancerRandom, expected: 1, weights: []float64{1, 1, 1, 1}},
	}

	for _, tc := range strategies {
		t.Run(tc.name, func(t *testing.T) {
			b, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
				Name:          "Bal-" + tc.name,
				Remark:        "🇪🇺 Bal " + tc.name,
				Strategy:      tc.name,
				Expected:      tc.expected,
				ProbeURL:      "https://connectivitycheck.gstatic.com/generate_204",
				ProbeInterval: "25s",
				ProbeSampling: 4,
				Enabled:       true,
				Members: []service.BalancerMemberInput{
					{Kind: "node_inbound", RefID: f.deReal.ID, Weight: tc.weights[0]},
					{Kind: "node_inbound", RefID: f.nlXHTTP.ID, Weight: tc.weights[1]},
					{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: tc.weights[2]},
					{Kind: "cascade", RefID: f.cascade.ID, Weight: tc.weights[3]},
				},
			})
			if err != nil {
				t.Fatalf("CreateBalancer(%s): %v", tc.name, err)
			}
			defer func() { _ = f.e.svc.DeleteBalancer(f.e.ctx, actor, b.ID) }()

			if _, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
				UserID: f.e.user.ID, Kind: store.GrantBalancer, RefID: b.ID,
			}); err != nil {
				t.Fatal(err)
			}

			rec := f.e.get(f.e.path()+"/json", "Happ/4.8.0", "hw-bal-"+tc.name)
			if rec.Code != 200 {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
			}
			var configs []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &configs); err != nil || len(configs) != 1 {
				t.Fatalf("expected 1 xray balancer config, got %d err=%v\n%s", len(configs), err, rec.Body.String())
			}
			cfg := configs[0]

			// Strict Xray-core v26 in-process parse & build validation!
			validateXrayConfigInProcess(t, cfg)

			if cfg["remarks"] != "🇪🇺 Bal "+tc.name+" · alice" {
				t.Fatalf("unexpected remarks: %v", cfg["remarks"])
			}
			if _, hasObs := cfg["observatory"]; hasObs {
				t.Fatal("config must not contain both observatory and burstObservatory")
			}
			if _, hasBurst := cfg["burstObservatory"]; !hasBurst {
				t.Fatal("missing burstObservatory")
			}

			// Verify inbounds use socks + http (never mixed).
			for _, rawIn := range cfg["inbounds"].([]any) {
				in := rawIn.(map[string]any)
				if in["protocol"] == "mixed" {
					t.Fatal("local inbound must not use mixed protocol (breaks Happ iOS)")
				}
			}

			// Verify outbounds: 4 proxies + direct + block + dns-out, fragment on TCP VLESS only (not Hysteria2).
			obs := cfg["outbounds"].([]any)
			if len(obs) != 7 {
				t.Fatalf("expected 7 outbounds (4 proxies + direct/block/dns-out), got %d", len(obs))
			}
			for i := 0; i < 4; i++ {
				ob := obs[i].(map[string]any)
				ss, _ := ob["streamSettings"].(map[string]any)
				if ob["protocol"] == "hysteria" {
					if ss != nil && ss["finalmask"] != nil {
						t.Fatalf("hysteria outbound must not receive TCP fragment finalmask: %v", ob)
					}
				} else {
					if ss == nil || ss["finalmask"] == nil {
						t.Fatalf("VLESS outbound #%d missing fragment finalmask: %v", i+1, ob)
					}
				}
			}

			// Verify routing.balancers and balancerTag rules.
			routing := cfg["routing"].(map[string]any)
			bals := routing["balancers"].([]any)
			bal0 := bals[0].(map[string]any)
			if bal0["fallbackTag"] != "proxy-1" {
				t.Fatalf("fallbackTag must be proxy-1 (never direct), got %v", bal0["fallbackTag"])
			}
			balRulesCount := 0
			for _, rawRule := range routing["rules"].([]any) {
				rule := rawRule.(map[string]any)
				if rule["outboundTag"] == "proxy" {
					t.Fatalf("rule still targets outboundTag=proxy instead of balancerTag: %v", rule)
				}
				if rule["balancerTag"] == balancerTag {
					if _, hasOut := rule["outboundTag"]; hasOut {
						t.Fatalf("rule must not set both balancerTag and outboundTag: %v", rule)
					}
					balRulesCount++
				}
			}
			// dns-in + r.Proxy (domain + ip) + catch-all = 4 balancer rules.
			if balRulesCount < 3 {
				t.Fatalf("expected >=3 rules targeting balancerTag, got %d", balRulesCount)
			}

			// Also verify custom Xray JSON template injection (XrayJSONFromTemplate / withBalancer).
			tpl := `{"log":{"loglevel":"warning"},"inbounds":[{"tag":"socks","listen":"127.0.0.1","port":10808,"protocol":"socks","settings":{"udp":true}}],"outbounds":[{"tag":"proxy","protocol":"vless"},{"tag":"direct","protocol":"freedom"}],"routing":{"domainStrategy":"IPIfNonMatch","rules":[{"type":"field","ip":["0.0.0.0/0","::/0"],"outboundTag":"proxy"}]}}`
			hosts, err := f.e.svc.CurrentHosts(f.e.ctx, f.e.user)
			if err != nil {
				t.Fatal(err)
			}
			tplBytes, err := XrayJSONFromTemplate(hosts, f.e.user.UUID, tpl)
			if err != nil {
				t.Fatalf("XrayJSONFromTemplate: %v", err)
			}
			var tplCfgs []map[string]any
			if err := json.Unmarshal(tplBytes, &tplCfgs); err != nil || len(tplCfgs) != 1 {
				t.Fatalf("bad template output: %v\n%s", err, tplBytes)
			}
			validateXrayConfigInProcess(t, tplCfgs[0])
		})
	}

	// Verify graceful degradation when only 1 member remains live.
	bDeg, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "DegradeTest", Remark: "🇪🇺 Degrade", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.svc.PutGrant(f.e.ctx, actor, service.GrantInput{
		UserID: f.e.user.ID, Kind: store.GrantBalancer, RefID: bDeg.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.svc.UpdateNode(f.e.ctx, actor, f.fi.ID, service.NodeInput{Name: f.fi.Name, Country: f.fi.Country, Domain: f.fi.Domain}, false); err != nil {
		t.Fatal(err)
	}
	rec := f.e.get(f.e.path()+"/json", "Happ/4.8.0", "hw-degrade")
	var degCfgs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &degCfgs); err != nil || len(degCfgs) != 1 {
		t.Fatalf("degraded balancer failed: %v\n%s", err, rec.Body.String())
	}
	validateXrayConfigInProcess(t, degCfgs[0])
	if degCfgs[0]["remarks"] != "🇪🇺 Degrade · alice" {
		t.Fatalf("degraded balancer lost remark: %v", degCfgs[0]["remarks"])
	}
	if _, hasBurst := degCfgs[0]["burstObservatory"]; hasBurst {
		t.Fatal("degraded single-member balancer should not emit burstObservatory")
	}
}

func TestBalancerMihomoSingBoxHiddenMembersAndOrder(t *testing.T) {
	f := newBalancerFixture(t)
	// Grant user direct access to all nodes via AccessAll, PLUS two balancers.
	if err := f.e.svc.GrantAccess(f.e.ctx, actor, f.mainGrp.ID, store.AccessAll, 0); err != nil {
		t.Fatal(err)
	}
	balAuto, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "Europe Auto", Remark: "🇪🇺 Авто", Strategy: service.BalancerLeastPing, Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.nlXHTTP.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	balRR, err := f.e.svc.CreateBalancer(f.e.ctx, actor, service.BalancerInput{
		Name: "Europe RR", Remark: "⚖️ Баланс", Strategy: service.BalancerRoundRobin, ProbeInterval: "45s", Enabled: true,
		Members: []service.BalancerMemberInput{
			{Kind: "node_inbound", RefID: f.deReal.ID, Weight: 1},
			{Kind: "node_inbound", RefID: f.fiHy2.ID, Weight: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hide raw DE and FI nodes via SetSubServers while keeping NL visible, rename NL, and order:
	// [balAuto, balRR, nlReal (renamed)].
	if err := f.e.svc.SetSubServers(f.e.ctx, actor, []service.SubServerEdit{
		{Key: service.SubKeyBalancer(balAuto.ID), Remark: "🇪🇺 Авто Топ"},
		{Key: service.SubKeyBalancer(balRR.ID), Remark: "⚖️ Баланс"},
		{Key: service.SubKeyNodeInbound(f.nlReal.ID), Remark: "🇳🇱 Амстердам"},
		{Key: service.SubKeyNodeInbound(f.deReal.ID), Hidden: true},
		{Key: service.SubKeyNodeInbound(f.nlXHTTP.ID), Hidden: true},
		{Key: service.SubKeyNodeInbound(f.fiHy2.ID), Hidden: true},
	}); err != nil {
		t.Fatalf("SetSubServers: %v", err)
	}

	// 1. Mihomo: hidden DE/FI must NOT appear directly inside VPN select, ONLY inside balancer groups,
	// and VPN select order must match [Auto, 🇪🇺 Авто Топ, ⚖️ Баланс, 🇳🇱 Амстердам, ...].
	mRec := f.e.get(f.e.path(), "FlClashX/0.5.8 core/1.19.34", "")
	if mRec.Code != 200 {
		t.Fatalf("Mihomo HTTP %d: %s", mRec.Code, mRec.Body.String())
	}
	var mDoc map[string]any
	if err := yaml.Unmarshal(mRec.Body.Bytes(), &mDoc); err != nil {
		t.Fatalf("Mihomo YAML: %v\n%s", err, mRec.Body.String())
	}
	groupsByName := map[string]map[string]any{}
	for _, raw := range mDoc["proxy-groups"].([]any) {
		g := raw.(map[string]any)
		groupsByName[g["name"].(string)] = g
	}
	vpnGroup := groupsByName["VPN"]
	if vpnGroup == nil {
		t.Fatalf("missing VPN group: %v", groupsByName)
	}
	var vpnProxies []string
	for _, x := range vpnGroup["proxies"].([]any) {
		vpnProxies = append(vpnProxies, x.(string))
	}
	// First 4 entries must be Auto, 🇪🇺 Авто Топ · alice, ⚖️ Баланс, 🇳🇱 Амстердам.
	if len(vpnProxies) < 4 || vpnProxies[0] != "Auto" || vpnProxies[1] != "🇪🇺 Авто Топ · alice" || vpnProxies[2] != "⚖️ Баланс" || vpnProxies[3] != "🇳🇱 Амстердам" {
		t.Fatalf("unexpected Mihomo VPN order: %v", vpnProxies)
	}
	// Hidden DE and FI must not appear directly in VPN.
	for _, p := range vpnProxies {
		if strings.Contains(p, "Германия") && !strings.Contains(p, "→") {
			t.Fatalf("hidden DE node leaked into VPN select: %v", vpnProxies)
		}
		if strings.Contains(p, "Финляндия") {
			t.Fatalf("hidden FI node leaked into VPN select: %v", vpnProxies)
		}
	}
	// Check balancer group types & no duplicate proxies in top-level proxies list.
	if groupsByName["🇪🇺 Авто Топ · alice"]["type"] != "url-test" {
		t.Fatalf("leastPing balancer must be url-test in Mihomo: %v", groupsByName["🇪🇺 Авто Топ · alice"])
	}
	rrGroup := groupsByName["⚖️ Баланс"]
	if rrGroup["type"] != "load-balance" || rrGroup["strategy"] != "consistent-hashing" || rrGroup["interval"] != 45 {
		t.Fatalf("roundRobin balancer mismatch in Mihomo: %v", rrGroup)
	}
	seenProxyNames := map[string]bool{}
	for _, raw := range mDoc["proxies"].([]any) {
		name := raw.(map[string]any)["name"].(string)
		if seenProxyNames[name] {
			t.Fatalf("duplicate Mihomo proxy name %q", name)
		}
		seenProxyNames[name] = true
	}

	if mihomoBin := os.Getenv("MIHOMO_BIN"); mihomoBin != "" {
		dir := t.TempDir()
		mf := filepath.Join(dir, "config.yaml")
		var doc map[string]any
		_ = yaml.Unmarshal(mRec.Body.Bytes(), &doc)
		doc["rules"] = []string{"DOMAIN-SUFFIX,ru,DIRECT", "MATCH,VPN"}
		if dns, ok := doc["dns"].(map[string]any); ok {
			delete(dns, "nameserver-policy")
		}
		mb, _ := yaml.Marshal(doc)
		_ = os.WriteFile(mf, mb, 0600)
		if out, err := exec.Command(mihomoBin, "-d", dir, "-t", "-f", mf).CombinedOutput(); err != nil {
			t.Fatalf("MIHOMO_BIN rejected balancer YAML: %v\n%s\n%s", err, out, mb)
		}
	}

	// 2. sing-box: balancer urltest outbounds exclude XHTTP, keep DE Reality + FI Hysteria2,
	// and selector "proxy" follows exact order.
	sbRec := f.e.get(f.e.path(), "SFA/1.14.0", "")
	if sbRec.Code != 200 {
		t.Fatalf("sing-box HTTP %d: %s", sbRec.Code, sbRec.Body.String())
	}
	if singboxBin := os.Getenv("SINGBOX_BIN"); singboxBin != "" {
		sf := filepath.Join(t.TempDir(), "singbox-bal.json")
		_ = os.WriteFile(sf, sbRec.Body.Bytes(), 0600)
		if out, err := exec.Command(singboxBin, "check", "-c", sf).CombinedOutput(); err != nil {
			t.Fatalf("SINGBOX_BIN rejected balancer JSON: %v\n%s\n%s", err, out, sbRec.Body.String())
		}
	}
	var sbDoc map[string]any
	if err := json.Unmarshal(sbRec.Body.Bytes(), &sbDoc); err != nil {
		t.Fatalf("sing-box JSON: %v", err)
	}
	sbByTag := map[string]map[string]any{}
	for _, raw := range sbDoc["outbounds"].([]any) {
		o := raw.(map[string]any)
		sbByTag[o["tag"].(string)] = o
	}
	sel := sbByTag["proxy"]
	var selOut []string
	for _, x := range sel["outbounds"].([]any) {
		selOut = append(selOut, x.(string))
	}
	if len(selOut) < 3 || selOut[0] != "🇪🇺 Авто Топ · alice" || selOut[1] != "⚖️ Баланс" || selOut[2] != "🇳🇱 Амстердам" {
		t.Fatalf("unexpected sing-box selector order: %v", selOut)
	}
	autoSB := sbByTag["🇪🇺 Авто Топ · alice"]
	if autoSB == nil || autoSB["type"] != "urltest" {
		t.Fatalf("missing sing-box urltest balancer: %v", autoSB)
	}
	// nlXHTTP must be filtered out of sing-box urltest, leaving DE Reality + FI Hysteria2 (2 members).
	if len(autoSB["outbounds"].([]any)) != 2 {
		t.Fatalf("sing-box urltest should have 2 non-XHTTP members, got: %v", autoSB["outbounds"])
	}

	// Verify SingBoxFromTemplate preserves balancer urltest member lists instead of overwriting them.
	sbTpl := `{"outbounds":[{"type":"selector","tag":"proxy"},{"type":"urltest","tag":"auto"},{"type":"direct","tag":"direct"}]}`
	hosts, err := f.e.svc.CurrentHosts(f.e.ctx, f.e.user)
	if err != nil {
		t.Fatal(err)
	}
	visible := make([]service.Host, 0, len(hosts))
	for _, h := range hosts {
		if !h.Hidden && FormatSingBox.Supports(h) {
			visible = append(visible, h)
		}
	}
	tplOut, err := SingBoxFromTemplate(visible, f.e.user.UUID, sbTpl)
	if err != nil {
		t.Fatalf("SingBoxFromTemplate: %v", err)
	}
	if singboxBin := os.Getenv("SINGBOX_BIN"); singboxBin != "" {
		tf := filepath.Join(t.TempDir(), "singbox-tpl.json")
		_ = os.WriteFile(tf, tplOut, 0600)
		if out, err := exec.Command(singboxBin, "check", "-c", tf).CombinedOutput(); err != nil {
			t.Fatalf("SINGBOX_BIN rejected template balancer JSON: %v\n%s\n%s", err, out, tplOut)
		}
	}
	var sbTplDoc map[string]any
	if err := json.Unmarshal(tplOut, &sbTplDoc); err != nil {
		t.Fatal(err)
	}
	for _, raw := range sbTplDoc["outbounds"].([]any) {
		o := raw.(map[string]any)
		if o["tag"] == "🇪🇺 Авто Топ" && len(o["outbounds"].([]any)) != 2 {
			t.Fatalf("SingBoxFromTemplate overwrote balancer outbounds: %v", o)
		}
	}

	// 3. Base64 inspection marks balancers as excluded="balancer" and hidden servers as excluded="hidden".
	req := f.e.req(f.e.path(), "INCY/3.6.5", "incy-1")
	insp, err := Inspect(f.e.ctx, f.e.svc, f.e.user, req, "", FormatBase64)
	if err != nil {
		t.Fatal(err)
	}
	excl := map[string]string{}
	for _, s := range insp.Servers {
		excl[s.Name] = s.Excluded
	}
	if excl["🇪🇺 Авто Топ"] != "balancer" {
		t.Fatalf("expected balancer excluded='balancer' in base64, got %+v", insp.Servers)
	}
	if excl["🇳🇱 Амстердам"] != "" {
		t.Fatalf("renamed visible NL server should be included in base64, got %+v", insp.Servers)
	}
}

func TestBalancerMultiInboundSingleNodeConfig(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func(t *testing.T, e *env, nodeID int64)
	}{
		{
			name: "templateIds",
			apply: func(t *testing.T, e *env, nodeID int64) {
				if _, err := e.svc.ApplyNodeConfig(e.ctx, actor, nodeID, service.NodeConfigApplyInput{
					TemplateIDs: []string{"vless-xhttp-tls", "hysteria2"},
				}); err != nil {
					t.Fatalf("ApplyNodeConfig(TemplateIDs): %v", err)
				}
			},
		},
		{
			name: "append",
			apply: func(t *testing.T, e *env, nodeID int64) {
				if _, err := e.svc.ApplyNodeConfig(e.ctx, actor, nodeID, service.NodeConfigApplyInput{
					TemplateID: "vless-xhttp-tls",
				}); err != nil {
					t.Fatalf("ApplyNodeConfig(vless-xhttp-tls): %v", err)
				}
				if _, err := e.svc.ApplyNodeConfig(e.ctx, actor, nodeID, service.NodeConfigApplyInput{
					TemplateID: "hysteria2",
					Append:     true,
				}); err != nil {
					t.Fatalf("ApplyNodeConfig(hysteria2, Append): %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDLimit, "0"); err != nil {
				t.Fatal(err)
			}
			if err := e.svc.SetSetting(e.ctx, actor, service.SettingHWIDAllowNone, "true"); err != nil {
				t.Fatal(err)
			}
			mainGrp, err := e.svc.GroupByName(e.ctx, "Основная")
			if err != nil {
				t.Fatal(err)
			}
			rules, err := e.svc.AccessRules(e.ctx, mainGrp.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rules {
				if err := e.svc.RevokeAccess(e.ctx, actor, mainGrp.ID, r.Kind, r.RefID); err != nil {
					t.Fatal(err)
				}
			}

			de, _, err := e.svc.CreateNode(e.ctx, actor, service.NodeInput{
				Name: "Германия", Country: "de", Domain: "de.example.com", Manual: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.apply(t, e, de.ID)

			nis, err := e.svc.NodeInbounds(e.ctx, de.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(nis) != 2 {
				t.Fatalf("expected 2 inbounds on multi-inbound node, got %d", len(nis))
			}
			byTag := map[string]*store.NodeInbound{}
			for _, ni := range nis {
				byTag[ni.Tag] = ni
			}
			xhttpNI := byTag["vless-xhttp-tls"]
			hy2NI := byTag["hysteria2"]
			if xhttpNI == nil || hy2NI == nil {
				t.Fatalf("expected vless-xhttp-tls and hysteria2 inbounds, got %+v", nis)
			}

			bal, err := e.svc.CreateBalancer(e.ctx, actor, service.BalancerInput{
				Name: "DE Multi", Remark: "🇩🇪 DE Multi", Strategy: service.BalancerLeastPing, Enabled: true,
				Members: []service.BalancerMemberInput{
					{Kind: "node_inbound", RefID: xhttpNI.ID, Weight: 1},
					{Kind: "node_inbound", RefID: hy2NI.ID, Weight: 1},
				},
			})
			if err != nil {
				t.Fatalf("CreateBalancer: %v", err)
			}
			if _, err := e.svc.PutGrant(e.ctx, actor, service.GrantInput{
				UserID: e.user.ID, Kind: store.GrantBalancer, RefID: bal.ID,
			}); err != nil {
				t.Fatalf("PutGrant: %v", err)
			}

			// 1. DesiredStates: user is provisioned on both inbounds of the same node.
			states, err := e.svc.DesiredStates(e.ctx)
			if err != nil {
				t.Fatalf("DesiredStates: %v", err)
			}
			ds := states[de.ID]
			if ds == nil || len(ds.Problems) != 0 {
				t.Fatalf("unexpected DE desired state: %+v", ds)
			}
			for _, ni := range []*store.NodeInbound{xhttpNI, hy2NI} {
				want := service.InboundEmail(e.user.ID, ni.ID) + "=" + e.user.UUID
				if !slices.Contains(clientsOf(ds, ni.Tag), want) {
					t.Fatalf("inbound %s missing client %s: got %v", ni.Tag, want, clientsOf(ds, ni.Tag))
				}
			}

			// 2. SubServers: distinct keys, labels, and default remarks for both inbounds of the node.
			subItems, err := e.svc.SubServers(e.ctx)
			if err != nil {
				t.Fatalf("SubServers: %v", err)
			}
			itemByKey := map[string]service.SubServerItem{}
			for _, it := range subItems {
				itemByKey[it.Key] = it
			}
			itX, okX := itemByKey[service.SubKeyNodeInbound(xhttpNI.ID)]
			itH, okH := itemByKey[service.SubKeyNodeInbound(hy2NI.ID)]
			if !okX || !okH {
				t.Fatalf("SubServers missing node inbounds: xhttp=%v hy2=%v", okX, okH)
			}
			if itX.Key == itH.Key || itX.Label == itH.Label || itX.DefaultRemark == itH.DefaultRemark {
				t.Fatalf("SubServers entries collided for multi-inbound node: %+v vs %+v", itX, itH)
			}

			// 3. Xray JSON: valid config, 2 distinct proxy outbounds (vless + hysteria), no tag collisions.
			xRec := e.get(e.path()+"/json", "Happ/4.8.0", "hw-multi-"+tc.name)
			if xRec.Code != 200 {
				t.Fatalf("Xray JSON HTTP %d: %s", xRec.Code, xRec.Body.String())
			}
			var xCfgs []map[string]any
			if err := json.Unmarshal(xRec.Body.Bytes(), &xCfgs); err != nil || len(xCfgs) != 1 {
				t.Fatalf("expected 1 Xray JSON config, got %d err=%v\n%s", len(xCfgs), err, xRec.Body.String())
			}
			validateXrayConfigInProcess(t, xCfgs[0])
			var xProtos []string
			for _, raw := range xCfgs[0]["outbounds"].([]any) {
				ob := raw.(map[string]any)
				if tag, _ := ob["tag"].(string); strings.HasPrefix(tag, "proxy-") {
					xProtos = append(xProtos, ob["protocol"].(string))
				}
			}
			if !slices.Contains(xProtos, "vless") || !slices.Contains(xProtos, "hysteria") {
				t.Fatalf("expected both vless and hysteria proxy outbounds in Xray JSON, got %v", xProtos)
			}

			// 4. Mihomo YAML: unique proxy names and balancer group referencing both members.
			mRec := e.get(e.path(), "FlClashX/0.5.8 core/1.19.34", "")
			if mRec.Code != 200 {
				t.Fatalf("Mihomo HTTP %d: %s", mRec.Code, mRec.Body.String())
			}
			var mDoc map[string]any
			if err := yaml.Unmarshal(mRec.Body.Bytes(), &mDoc); err != nil {
				t.Fatalf("Mihomo YAML: %v\n%s", err, mRec.Body.String())
			}
			mProxyNames := map[string]bool{}
			for _, raw := range mDoc["proxies"].([]any) {
				name := raw.(map[string]any)["name"].(string)
				if mProxyNames[name] {
					t.Fatalf("duplicate Mihomo proxy name %q", name)
				}
				mProxyNames[name] = true
			}
			if len(mProxyNames) != 2 {
				t.Fatalf("expected 2 unique Mihomo proxies from multi-inbound node, got %v", mProxyNames)
			}
			var foundBalGroup bool
			for _, raw := range mDoc["proxy-groups"].([]any) {
				g := raw.(map[string]any)
				if g["name"] == "🇩🇪 DE Multi · alice" {
					foundBalGroup = true
					members := g["proxies"].([]any)
					if len(members) != 2 || members[0] == members[1] {
						t.Fatalf("expected 2 distinct members in Mihomo balancer group, got %v", members)
					}
				}
			}
			if !foundBalGroup {
				t.Fatalf("Mihomo missing balancer group 🇩🇪 DE Multi · alice: %v", mDoc["proxy-groups"])
			}

			// 5. sing-box JSON: no outbound tag collisions (XHTTP filtered out, Hysteria2 kept).
			sbRec := e.get(e.path(), "SFA/1.14.0", "")
			if sbRec.Code != 200 {
				t.Fatalf("sing-box HTTP %d: %s", sbRec.Code, sbRec.Body.String())
			}
			var sbDoc map[string]any
			if err := json.Unmarshal(sbRec.Body.Bytes(), &sbDoc); err != nil {
				t.Fatalf("sing-box JSON: %v\n%s", err, sbRec.Body.String())
			}
			sbTags := map[string]bool{}
			var sawHysteria bool
			for _, raw := range sbDoc["outbounds"].([]any) {
				ob := raw.(map[string]any)
				tag := ob["tag"].(string)
				if sbTags[tag] {
					t.Fatalf("duplicate sing-box outbound tag %q", tag)
				}
				sbTags[tag] = true
				if ob["type"] == "hysteria2" {
					sawHysteria = true
				}
			}
			if !sawHysteria {
				t.Fatalf("sing-box missing hysteria2 outbound from multi-inbound balancer: %v", sbDoc["outbounds"])
			}
		})
	}
}
