package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/warp"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func TestDesiredFallbackDiagnosesWarpSeparately(t *testing.T) {
	for _, brokenWarp := range []bool{false, true} {
		name := "valid WARP with no working inbound"
		if brokenWarp {
			name = "broken WARP with a working inbound"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			n, _ := must2(f.s.CreateNode(f.ctx, ActorCLI, NodeInput{Name: "NL", Country: "nl", Manual: true}))
			w := &store.NodeWarp{
				NodeID: n.ID, Enabled: true, Transport: warp.TransportWireGuard, RuleMode: warp.RuleModeAll,
				SecretKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AddrV4: "172.16.0.2/32",
				Endpoint: warp.DefaultEndpoint,
			}
			inbounds := `{"tag":"vpn","port":10085,"listen":"127.0.0.1","protocol":"vless"}`
			var outbounds string
			if brokenWarp {
				inbounds += `,{"tag":"working","port":443,"protocol":"vless"}`
				outbounds = `,"outbounds":[{"tag":"` + xrayconf.WarpTag + `","protocol":"freedom"}]`
			}
			must0(t, store.UpsertNodeWarp(f.ctx, f.s.st.DB, w))
			must0(t, store.SaveNodeConfig(f.ctx, f.s.st.DB, &store.NodeXrayConfig{
				NodeID: n.ID, ConfigJSON: `{"inbounds":[` + inbounds + `]` + outbounds + `}`,
			}))
			ds := must(f.s.DesiredState(f.ctx, n.ID))
			const warpProblem = `warp: base config already defines outbound "` + xrayconf.WarpTag + `"`
			problems := slices.Clone(ds.Problems)
			if brokenWarp {
				if !slices.Contains(problems, warpProblem) || len(ds.Inbounds) != 1 || ds.Inbounds[0].Tag != "working" {
					t.Fatalf("expected the real WARP error and the working inbound, got %v, %v", ds.Problems, ds.Inbounds)
				}
				problems = slices.DeleteFunc(problems, func(s string) bool { return s == warpProblem })
			} else if len(ds.Inbounds) != 0 || !strings.Contains(string(ds.Config), xrayconf.WarpTag) {
				t.Fatalf("valid WARP should survive the rejected inbound: %v, %s", ds.Inbounds, ds.Config)
			}
			if len(problems) != 1 || !strings.HasPrefix(problems[0], "vpn: ") || !strings.Contains(problems[0], "10085") {
				t.Fatalf("expected one inbound error, got %v", ds.Problems)
			}
		})
	}
}

func TestRulesForInboundsKeepsStandaloneRules(t *testing.T) {
	open := xrayconf.PortRule{Kind: xrayconf.RuleOpenPort, Port: 8443}
	tagged := xrayconf.PortRule{Kind: xrayconf.RuleOpenPort, Port: 9443, InboundTag: "gone"}
	if got := rulesForInbounds([]xrayconf.PortRule{open, tagged}, nil); len(got) != 1 || got[0].Port != open.Port || got[0].InboundTag != "" {
		t.Fatalf("rules without inbounds = %+v, want only the standalone open port", got)
	}
}
