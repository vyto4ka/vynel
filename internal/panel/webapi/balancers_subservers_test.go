package webapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/vyto4ka/vynel/internal/panel/service"
)

func TestBalancersAPIAndSubscriptionServersTab(t *testing.T) {
	c, svc, pw := newServer(t)
	if w := c.do("POST", "/api/login", `{"login":"boss","password":"`+pw+`"}`, true); w.Code != 200 {
		t.Fatal("login")
	}
	ctx := context.Background()
	n1, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "Нидерланды", Country: "nl", Domain: "nl.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	n2, _, err := svc.CreateNode(ctx, service.ActorCLI, service.NodeInput{Name: "Германия", Country: "de", Domain: "de.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	prof, err := svc.CreateProfile(ctx, service.ActorCLI, service.ProfileInput{Name: "Reality", TemplateID: "vless-reality-selfsteal"})
	if err != nil {
		t.Fatal(err)
	}
	ni1, err := svc.AttachProfile(ctx, service.ActorCLI, service.AttachInput{NodeID: n1.ID, ProfileID: prof.ID})
	if err != nil {
		t.Fatal(err)
	}
	ni2, err := svc.AttachProfile(ctx, service.ActorCLI, service.AttachInput{NodeID: n2.ID, ProfileID: prof.ID})
	if err != nil {
		t.Fatal(err)
	}
	u, err := svc.CreateUser(ctx, service.ActorCLI, service.CreateUserInput{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. CRUD /api/balancers
	createBody := fmt.Sprintf(`{"name":"Europe Auto","remark":"🇪🇺 Авто","strategy":"leastPing","enabled":true,"members":[{"kind":"node_inbound","refId":%d,"weight":1},{"kind":"node_inbound","refId":%d,"weight":1}]}`, ni1.ID, ni2.ID)
	w := c.do("POST", "/api/balancers", createBody, true)
	if w.Code != 200 {
		t.Fatalf("POST /api/balancers = %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == 0 {
		t.Fatalf("bad create response: %s", w.Body.String())
	}

	w = c.do("GET", "/api/balancers", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Europe Auto"`) || !strings.Contains(w.Body.String(), `"🇪🇺 Авто"`) {
		t.Fatalf("GET /api/balancers = %d: %s", w.Code, w.Body.String())
	}

	// 2. GET /api/subscription returns servers including both inbounds and the balancer.
	w = c.do("GET", "/api/subscription", "", true)
	if w.Code != 200 {
		t.Fatalf("GET /api/subscription = %d: %s", w.Code, w.Body.String())
	}
	var subCfg struct {
		Servers []service.SubServerItem `json:"servers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &subCfg); err != nil || len(subCfg.Servers) != 3 {
		t.Fatalf("expected 3 servers in subCfg, got %d (%v): %s", len(subCfg.Servers), err, w.Body.String())
	}

	// 3. Test unsaved draft order/rename/hide in POST /api/subscription/test without mutating DB.
	draftBody := fmt.Sprintf(`{
		"userId": %d,
		"userAgent": "INCY/3.6.5",
		"servers": [
			{"key": "%s", "remark": "🇪🇺 Авто Черновик", "hidden": false},
			{"key": "%s", "remark": "🇩🇪 Берлин Черновик", "hidden": false},
			{"key": "%s", "remark": "", "hidden": true}
		]
	}`, u.ID, service.SubKeyBalancer(created.ID), service.SubKeyNodeInbound(ni2.ID), service.SubKeyNodeInbound(ni1.ID))
	w = c.do("POST", "/api/subscription/test", draftBody, true)
	if w.Code != 200 {
		t.Fatalf("POST /api/subscription/test INCY = %d: %s", w.Code, w.Body.String())
	}
	var testResp struct {
		Format               string         `json:"format"`
		RoutingProfileFormat string         `json:"routingProfileFormat"`
		RoutingProfile       map[string]any `json:"routingProfile"`
		Selection            struct {
			Servers []struct {
				Name     string `json:"name"`
				Excluded string `json:"excluded"`
			} `json:"servers"`
		} `json:"selection"`
		DecodedUris string `json:"decodedUris"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &testResp); err != nil {
		t.Fatal(err)
	}
	if testResp.RoutingProfileFormat != "incy" || testResp.RoutingProfile == nil || testResp.RoutingProfile["RouteOrder"] != "block-proxy-direct" {
		t.Fatalf("INCY routingProfile not decoded in subTest: format=%q profile=%v", testResp.RoutingProfileFormat, testResp.RoutingProfile)
	}
	if len(testResp.Selection.Servers) != 3 ||
		testResp.Selection.Servers[0].Name != "🇪🇺 Авто Черновик" || testResp.Selection.Servers[0].Excluded != "balancer" ||
		testResp.Selection.Servers[1].Name != "🇩🇪 Берлин Черновик · alice" || testResp.Selection.Servers[1].Excluded != "" ||
		testResp.Selection.Servers[2].Excluded != "hidden" {
		t.Fatalf("unsaved server draft not applied in subTest: %+v", testResp.Selection.Servers)
	}

	// Verify KeqDroid and v2RayTun routing decoding in POST /api/subscription/test as well.
	for _, tc := range []struct {
		ua   string
		want string
	}{
		{"keqdroid/0.39.3", "keqdroid"},
		{"v2RayTun/5.25.82", "v2raytun"},
		{"Happ/4.8.0", "happ"},
	} {
		wt := c.do("POST", "/api/subscription/test", fmt.Sprintf(`{"userId":%d,"userAgent":%q}`, u.ID, tc.ua), true)
		if wt.Code != 200 {
			t.Fatalf("subTest(%s) = %d: %s", tc.ua, wt.Code, wt.Body.String())
		}
		var tr struct {
			RoutingProfileFormat string `json:"routingProfileFormat"`
			RoutingProfile       any    `json:"routingProfile"`
		}
		if err := json.Unmarshal(wt.Body.Bytes(), &tr); err != nil || tr.RoutingProfile == nil || tr.RoutingProfileFormat != tc.want {
			t.Fatalf("subTest(%s) routing decode mismatch: format=%q profile=%v", tc.ua, tr.RoutingProfileFormat, tr.RoutingProfile)
		}
	}

	// 4. Persist order, custom remarks, and hidden via PUT /api/subscription, then reset order only.
	saveBody := fmt.Sprintf(`{"servers":[
		{"key":"%s","remark":"🇪🇺 Авто Сохранённый","hidden":false},
		{"key":"%s","remark":"🇩🇪 Берлин","hidden":false},
		{"key":"%s","remark":"","hidden":true}
	]}`, service.SubKeyBalancer(created.ID), service.SubKeyNodeInbound(ni2.ID), service.SubKeyNodeInbound(ni1.ID))
	w = c.do("PUT", "/api/subscription", saveBody, true)
	if w.Code != 200 {
		t.Fatalf("PUT /api/subscription servers = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &subCfg); err != nil {
		t.Fatal(err)
	}
	if subCfg.Servers[0].Key != service.SubKeyBalancer(created.ID) || subCfg.Servers[0].Remark != "🇪🇺 Авто Сохранённый" ||
		subCfg.Servers[1].Key != service.SubKeyNodeInbound(ni2.ID) || subCfg.Servers[1].Remark != "🇩🇪 Берлин" ||
		!subCfg.Servers[2].Hidden {
		t.Fatalf("saved servers mismatch: %+v", subCfg.Servers)
	}

	// Resetting order keeps custom remarks & hidden flag while restoring natural ordering.
	w = c.do("POST", "/api/subscription/reset", `{"part":"servers"}`, true)
	if w.Code != 200 {
		t.Fatalf("POST /api/subscription/reset servers = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &subCfg); err != nil {
		t.Fatal(err)
	}
	if subCfg.Servers[0].Key != service.SubKeyNodeInbound(ni1.ID) || !subCfg.Servers[0].Hidden ||
		subCfg.Servers[1].Remark != "🇩🇪 Берлин" ||
		subCfg.Servers[2].Remark != "🇪🇺 Авто Сохранённый" {
		t.Fatalf("reset order should restore natural order while keeping remarks/hidden: %+v", subCfg.Servers)
	}

	// 5. Delete balancer via API.
	if w := c.do("DELETE", fmt.Sprintf("/api/balancers/%d", created.ID), "", true); w.Code != 204 && w.Code != 200 {
		t.Fatalf("DELETE /api/balancers = %d: %s", w.Code, w.Body.String())
	}

	// 6. Verify firstConfigUsername toggle in /api/subscription and draft override in /api/subscription/test.
	w = c.do("POST", "/api/subscription/test", fmt.Sprintf(`{"userId":%d,"userAgent":"v2rayNG/2.2.6","basics":{"title":"VPN","updateHours":12,"firstConfigUsername":false}}`, u.ID), true)
	if w.Code != 200 {
		t.Fatalf("subTest firstConfigUsername=false = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &testResp); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(testResp.DecodedUris, "alice") {
		t.Fatalf("draft firstConfigUsername=false still included username: %s", testResp.DecodedUris)
	}

	w = c.do("PUT", "/api/subscription", `{"basics":{"title":"VPN","updateHours":12,"firstConfigUsername":false}}`, true)
	if w.Code != 200 {
		t.Fatalf("PUT /api/subscription firstConfigUsername=false = %d: %s", w.Code, w.Body.String())
	}
	if svc.SubFirstUsernameEnabled(ctx) {
		t.Fatal("expected SubFirstUsernameEnabled=false after PUT /api/subscription")
	}

	// 7. Verify hwid.inactive_days setting bounds validation.
	for _, bad := range []string{"-1", "3651", "abc"} {
		if w := c.do("PUT", "/api/settings", fmt.Sprintf(`{"key":%q,"value":%q}`, service.SettingHWIDInactiveDays, bad), true); w.Code != 400 {
			t.Fatalf("PUT /api/settings %s=%q = %d, want 400", service.SettingHWIDInactiveDays, bad, w.Code)
		}
	}
	for _, okVal := range []string{"0", "3", "14"} {
		if w := c.do("PUT", "/api/settings", fmt.Sprintf(`{"key":%q,"value":%q}`, service.SettingHWIDInactiveDays, okVal), true); w.Code != 200 {
			t.Fatalf("PUT /api/settings %s=%q = %d: %s", service.SettingHWIDInactiveDays, okVal, w.Code, w.Body.String())
		}
	}
}
