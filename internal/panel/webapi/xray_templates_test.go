package webapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/xray/xraytest"
)

func TestXrayTemplatesAndNodeConfigAPI(t *testing.T) {
	c, svc, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}

	// 1. Built-in templates list + English localization.
	w := c.do("GET", "/api/xray/templates", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"vless-reality-selfsteal"`) {
		t.Fatalf("templates list: %d %s", w.Code, w.Body.String())
	}
	c.lang = "en"
	wEn := c.do("GET", "/api/xray/templates", "", false)
	c.lang = ""
	if wEn.Code != 200 || !strings.Contains(wEn.Body.String(), "VLESS XHTTP behind nginx / CDN") {
		t.Fatalf("templates en: %d %s", wEn.Code, wEn.Body.String())
	}

	// 2. Analyze pasted JSONC config with certbot paths and embedded clients.
	rawPaste := `{
		// Comment inside pasted config
		"stats": {},
		"inbounds": [
			{
				"tag": "vless-tls",
				"port": 443,
				"protocol": "vless",
				"settings": {
					"clients": [{"id": "11111111-2222-3333-4444-555555555555", "email": "alice_import"}],
					"decryption": "none"
				},
				"streamSettings": {
					"network": "xhttp",
					"security": "tls",
					"tlsSettings": {
						"certificates": [{
							"certificateFile": "/etc/letsencrypt/live/nl.example.com/fullchain.pem",
							"keyFile": "/etc/letsencrypt/live/nl.example.com/privkey.pem",
						}],
					},
					"xhttpSettings": {"path": "/cdn"}
				}
			}
		],
		"outbounds": [{"protocol": "freedom", "tag": "direct"}]
	}`
	analyzeReq, _ := json.Marshal(map[string]any{"raw": rawPaste, "forTemplate": false})
	w = c.do("POST", "/api/xray/analyze", string(analyzeReq), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `vynel:cert:nl.example.com`) || !strings.Contains(w.Body.String(), `"alice_import"`) {
		t.Fatalf("analyze: %d %s", w.Code, w.Body.String())
	}

	// 3. Create two nodes and a user, then preview & apply a template in 2 clicks.
	n1, _, err := svc.CreateNode(context.Background(), service.ActorCLI, service.NodeInput{
		Name: "Нидерланды", Country: "nl", Domain: "nl.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	n2, _, err := svc.CreateNode(context.Background(), service.ActorCLI, service.NodeInput{
		Name: "Германия", Country: "de", Domain: "de.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(context.Background(), service.ActorCLI, service.CreateUserInput{Username: "tester"}); err != nil {
		t.Fatal(err)
	}

	applyBody := `{"templateId":"vless-xhttp-nginx"}`
	w = c.do("POST", "/api/nodes/"+itoa(n1.ID)+"/xray-config/preview", applyBody, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"compiledNginx"`) || !strings.Contains(w.Body.String(), `"sampleLink":"vless://`) {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}

	for _, nid := range []int64{n1.ID, n2.ID} {
		w = c.do("POST", "/api/nodes/"+itoa(nid)+"/xray-config/apply", applyBody, true)
		if w.Code != 200 {
			t.Fatalf("apply node %d: %d %s", nid, w.Code, w.Body.String())
		}
	}

	// GET node xray-config returns compiled Xray WITH injected clients.
	w = c.do("GET", "/api/nodes/"+itoa(n1.ID)+"/xray-config", "", false)
	var gotN1Detail service.NodeXrayConfigDetail
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &gotN1Detail) != nil || !strings.Contains(gotN1Detail.CompiledXray, `"1.i1"`) {
		t.Fatalf("node xray-config get: %d %s", w.Code, w.Body.String())
	}

	// 4. Modify n2 manually, update the template, and run fleet update.
	var detail struct {
		ConfigJSON string `json:"configJson"`
		Ports      any    `json:"ports"`
	}
	if err := json.Unmarshal(c.do("GET", "/api/nodes/"+itoa(n2.ID)+"/xray-config?secrets=1", "", false).Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	modBody, _ := json.Marshal(map[string]any{
		"configJson": strings.Replace(detail.ConfigJSON, `"/api/stream"`, `"/custom-de"`, 1),
		"ports":      detail.Ports,
	})
	if w := c.do("POST", "/api/nodes/"+itoa(n2.ID)+"/xray-config/apply", string(modBody), true); w.Code != 200 {
		t.Fatalf("manual edit n2: %d %s", w.Code, w.Body.String())
	}

	// Edit template path from /api/stream to /api/stream-v2.
	var tpl service.XrayTemplateInfo
	if err := json.Unmarshal(c.do("GET", "/api/xray/templates/vless-xhttp-nginx", "", false).Body.Bytes(), &tpl); err != nil {
		t.Fatal(err)
	}
	saveTpl, _ := json.Marshal(map[string]any{
		"title":      tpl.Title,
		"summary":    tpl.Summary,
		"configJson": strings.ReplaceAll(tpl.ConfigJSON, `"/api/stream"`, `"/api/stream-v2"`),
		"ports":      tpl.Ports,
	})
	if w := c.do("PUT", "/api/xray/templates/vless-xhttp-nginx", string(saveTpl), true); w.Code != 200 {
		t.Fatalf("save template: %d %s", w.Code, w.Body.String())
	}

	// Fleet preview shows 1 clean node (n1) and 1 modified node (n2).
	w = c.do("GET", "/api/xray/templates/vless-xhttp-nginx/update-nodes", "", false)
	var fp service.FleetUpdatePreview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &fp) != nil || fp.LatestVersion != 2 || len(fp.Nodes) != 2 || fp.Nodes[0].Modified || !fp.Nodes[1].Modified {
		t.Fatalf("fleet preview: %d %s", w.Code, w.Body.String())
	}

	// Fleet update without overwrite updates n1 and leaves n2 untouched.
	w = c.do("POST", "/api/xray/templates/vless-xhttp-nginx/update-nodes", `{}`, true)
	var fr service.FleetUpdateResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &fr) != nil || len(fr.Updated) != 1 || len(fr.Skipped) != 1 {
		t.Fatalf("fleet update: %d %s", w.Code, w.Body.String())
	}
	if gotN1 := c.do("GET", "/api/nodes/"+itoa(n1.ID)+"/xray-config", "", false).Body.String(); !strings.Contains(gotN1, `/api/stream-v2`) {
		t.Fatalf("n1 was not updated: %s", gotN1)
	}
	if gotN2 := c.do("GET", "/api/nodes/"+itoa(n2.ID)+"/xray-config", "", false).Body.String(); !strings.Contains(gotN2, `/custom-de`) {
		t.Fatalf("n2 manual edit was overwritten: %s", gotN2)
	}
}

func TestXrayTemplateCheckWithRealXrayPlaceholders(t *testing.T) {
	bin := xraytest.Binary(t)
	c, _, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}
	c.srv.cfg.XrayTest = bin.Test

	var tpl service.XrayTemplateInfo
	if err := json.Unmarshal(c.do("GET", "/api/xray/templates/vless-xhttp-tls", "", false).Body.Bytes(), &tpl); err != nil {
		t.Fatal(err)
	}
	req, _ := json.Marshal(map[string]any{
		"title":      tpl.Title,
		"summary":    tpl.Summary,
		"configJson": tpl.ConfigJSON,
		"ports":      tpl.Ports,
	})
	w := c.do("POST", "/api/xray/templates/check", string(req), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) || !strings.Contains(w.Body.String(), `"tested":true`) {
		t.Fatalf("template check with real xray: %d %s", w.Code, w.Body.String())
	}
}

func TestWebAPIDisabledInboundAndDeleteInbound(t *testing.T) {
	c, svc, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}

	ee, _, err := svc.CreateNode(t.Context(), service.ActorCLI, service.NodeInput{Name: "Эстония", Country: "ee", Domain: "ee.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if w := c.do("POST", "/api/nodes/"+itoa(ee.ID)+"/xray-config/apply", `{"templateId":"reality-and-hysteria2"}`, true); w.Code != 200 {
		t.Fatalf("apply combo template: %d %s", w.Code, w.Body.String())
	}

	var nodes []Node
	if err := json.Unmarshal(c.do("GET", "/api/nodes", "", false).Body.Bytes(), &nodes); err != nil || len(nodes) != 1 || len(nodes[0].Inbounds) != 2 {
		t.Fatalf("nodes before disable: err=%v nodes=%+v", err, nodes)
	}
	firstID := nodes[0].Inbounds[0].ID

	// Disable the first inbound: GET /api/nodes must still show its port & host with no error.
	if w := c.do("PATCH", "/api/inbounds/"+itoa(firstID)+"/binding", `{"enabled":false}`, true); w.Code != 200 {
		t.Fatalf("disable inbound: %d %s", w.Code, w.Body.String())
	}
	nodes = nil
	if err := json.Unmarshal(c.do("GET", "/api/nodes", "", false).Body.Bytes(), &nodes); err != nil {
		t.Fatal(err)
	}
	inb0 := nodes[0].Inbounds[0]
	if inb0.Enabled || inb0.Error != "" || inb0.Port == 0 || inb0.Host == nil {
		t.Fatalf("disabled inbound returned error or zero port: %+v", inb0)
	}

	// Delete the disabled inbound: only the second inbound remains on the node.
	if w := c.do("DELETE", "/api/inbounds/"+itoa(firstID), "", true); w.Code != 200 {
		t.Fatalf("delete inbound: %d %s", w.Code, w.Body.String())
	}
	nodes = nil
	if err := json.Unmarshal(c.do("GET", "/api/nodes", "", false).Body.Bytes(), &nodes); err != nil || len(nodes[0].Inbounds) != 1 {
		t.Fatalf("expected 1 inbound after delete, got %+v err=%v", nodes, err)
	}
}
