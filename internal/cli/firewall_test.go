package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/node/firewall"
)

func TestWriteFirewallScriptStatusShowsGatewayNodes(t *testing.T) {
	script := firewall.Render(firewall.Spec{
		SSH: []int{22},
		Ports: []firewall.Port{
			{Port: 80, Proto: "tcp", Why: "http"},
			{Port: 443, Proto: "tcp", Why: "https"},
			{Port: 9443, Proto: "tcp", Why: "node gateway", From: []string{"203.0.113.5", "2001:db8::7"}, Restricted: true},
		},
	})
	var buf bytes.Buffer
	writeFirewallScriptStatus(&buf, firewall.Conf{Enabled: true}, script)
	out := buf.String()
	for _, want := range []string{
		"open tcp   { 80, 443 }",
		"nodes only 9443/tcp (from 203.0.113.5, 2001:db8::7)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in firewall status:\n%s", want, out)
		}
	}

	buf.Reset()
	openScript := firewall.Render(firewall.Spec{
		SSH: []int{22},
		Ports: []firewall.Port{
			{Port: 9443, Proto: "tcp", Why: "node gateway", From: []string{"203.0.113.5"}, Restricted: true},
		},
		Conf: firewall.Conf{Enabled: true, GatewayOpen: true},
	})
	writeFirewallScriptStatus(&buf, firewall.Conf{Enabled: true, GatewayOpen: true}, openScript)
	if !strings.Contains(buf.String(), "gateway    open to everyone") {
		t.Fatalf("expected gateway open hint, got:\n%s", buf.String())
	}
}
