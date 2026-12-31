package webapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/subscription"
)

func (s *Server) subscriptionRoutes() {
	s.handle("GET /api/subscription", s.subConfig)
	s.handle("PUT /api/subscription", s.subSave)
	s.handle("POST /api/subscription/reset", s.subReset)
	s.handle("POST /api/subscription/test", s.subTest)
	s.handle("POST /api/subscription/template", s.subTemplate)
	s.api.HandleFunc("GET /api/subscription/preview", s.subPreview)
	s.api.HandleFunc("GET /api/subscription/preview.js", s.subPreviewScript)
}

func (s *Server) subConfig(r *http.Request) (any, error) {
	ctx := r.Context()
	hs, err := s.svc.SubHeaders(ctx)
	if err != nil {
		return nil, err
	}
	page, err := s.svc.SubPage(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := s.svc.SubRules(ctx)
	if err != nil {
		return nil, err
	}
	routing, err := s.svc.ClientRouting(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := s.svc.SubServers(ctx)
	if err != nil {
		return nil, err
	}
	subDomain, _ := s.svc.Setting(ctx, service.SettingSubDomain, "")
	subPortRaw, _ := s.svc.Setting(ctx, service.SettingSubPort, "")
	subPort, _ := s.svc.SubPort(ctx)
	if subPort <= 0 {
		subPort = 443
	}
	subAddress, _ := s.svc.Setting(ctx, service.SettingSubAddress, "")
	webPortRaw, _ := s.svc.Setting(ctx, service.SettingWebPort, "")
	webDomain, _ := s.svc.Setting(ctx, service.SettingWebDomain, "")
	webAddress, _ := s.svc.Setting(ctx, service.SettingWebAddress, "")
	subDomain = strings.TrimSpace(subDomain)
	webDomain = strings.TrimSpace(webDomain)
	subAddress = strings.TrimSpace(subAddress)
	webAddress = strings.TrimSpace(webAddress)
	panelShared := strings.TrimSpace(webPortRaw) == "" &&
		(webDomain == "" || strings.EqualFold(webDomain, subDomain)) &&
		(webAddress == "" || webAddress == subAddress)
	return localize(r, map[string]any{
		"routing": routing, "defaultRouting": service.DefaultClientRouting(),
		"basics": s.svc.SubBasicsGet(ctx), "headers": hs, "page": page, "servers": servers,
		"endpoint": map[string]any{
			"domain":        subDomain,
			"port":          strings.TrimSpace(subPortRaw),
			"effectivePort": subPort,
			"prefix":        s.svc.SubPrefix(ctx),
			"address":       subAddress,
			"webPort":       strings.TrimSpace(webPortRaw),
			"webDomain":     webDomain,
			"panelShared":   panelShared,
		},
		"headerCatalog": service.SubHeaderCatalog, "appCatalog": service.SubAppCatalog,
		"defaultHeaders": service.DefaultSubHeaders(), "defaultPage": service.DefaultSubPage(),
		"variables": service.SubVariables, "rules": rules, "defaultRules": service.DefaultSubRules(), "formats": service.SubFormats,
	}, "description", "example", "apps"), nil
}

type subDraft struct {
	Basics  *service.SubBasics       `json:"basics"`
	Headers *[]service.SubHeader     `json:"headers"`
	Page    *service.SubPage         `json:"page"`
	Rules   *[]service.SubRule       `json:"rules"`
	Routing *service.ClientRouting   `json:"routing"`
	Servers *[]service.SubServerEdit `json:"servers"`
}

func (s *Server) subSave(r *http.Request) (any, error) {
	var in subDraft
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	// Everything is checked before anything is saved: an error on one tab leaves the others as
	// they were. Errors name the tab, the field and the line.
	if err := checkDraft(&in); err != nil {
		return nil, err
	}
	if in.Basics != nil {
		if err := s.svc.SetSubBasics(ctx, a, *in.Basics); err != nil {
			return nil, err
		}
	}
	if in.Headers != nil {
		hs := *in.Headers
		if hs == nil {
			hs = []service.SubHeader{}
		}
		if err := s.svc.SetSubHeaders(ctx, a, hs); err != nil {
			return nil, err
		}
	}
	if in.Page != nil {
		if err := s.svc.SetSubPage(ctx, a, in.Page); err != nil {
			return nil, err
		}
	}
	if in.Rules != nil {
		rs := *in.Rules
		if rs == nil {
			rs = []service.SubRule{}
		}
		if err := s.svc.SetSubRules(ctx, a, rs); err != nil {
			return nil, err
		}
	}
	if in.Routing != nil {
		if err := s.svc.SetClientRouting(ctx, a, in.Routing); err != nil {
			return nil, err
		}
	}
	if in.Servers != nil {
		ss := *in.Servers
		if ss == nil {
			ss = []service.SubServerEdit{}
		}
		if err := s.svc.SetSubServers(ctx, a, ss); err != nil {
			return nil, err
		}
	}
	return s.subConfig(r)
}

func (s *Server) subReset(r *http.Request) (any, error) {
	var in struct {
		Part  string `json:"part"`
		Scope string `json:"scope"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	switch in.Part {
	case "headers":
		if err := s.svc.SetSubHeaders(ctx, a, nil); err != nil {
			return nil, err
		}
	case "page":
		scope := strings.ToLower(strings.TrimSpace(in.Scope))
		if scope == "" {
			scope = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
		}
		switch scope {
		case "", "all":
			if err := s.svc.SetSubPage(ctx, a, nil); err != nil {
				return nil, err
			}
		case "page":
			cur, err := s.svc.SubPage(ctx)
			if err != nil {
				return nil, err
			}
			next := service.DefaultSubPage()
			next.Apps = cur.Apps
			if err := s.svc.SetSubPage(ctx, a, &next); err != nil {
				return nil, err
			}
		case "apps":
			cur, err := s.svc.SubPage(ctx)
			if err != nil {
				return nil, err
			}
			cur.Apps = service.DefaultSubPage().Apps
			if err := s.svc.SetSubPage(ctx, a, &cur); err != nil {
				return nil, err
			}
		default:
			return nil, badRequest("scope must be all, page or apps")
		}
	case "rules":
		if err := s.svc.SetSubRules(ctx, a, nil); err != nil {
			return nil, err
		}
	case "routing":
		if err := s.svc.SetClientRouting(ctx, a, nil); err != nil {
			return nil, err
		}
	case "servers":
		if err := s.svc.SetSubServers(ctx, a, nil); err != nil {
			return nil, err
		}
	default:
		return nil, badRequest("part must be headers, page, rules, routing or servers")
	}
	return s.subConfig(r)
}

// subUser is the user a preview is made for: the given one, else the first, else a demo.
func (s *Server) subUser(r *http.Request, id int64) *store.User {
	ctx := r.Context()
	if id > 0 {
		if u, err := s.svc.User(ctx, id); err == nil {
			return u
		}
	}
	if us, err := s.svc.Users(ctx, store.UserFilter{Limit: 1}); err == nil && len(us) > 0 {
		return us[0]
	}
	exp := time.Now().AddDate(0, 1, 0).Unix()
	limit := int64(100 << 30)
	return &store.User{Username: "demo", Status: store.StatusActive, SubToken: "demo-token", ExpireAt: &exp,
		TrafficLimitBytes: &limit, TrafficUsedBytes: 23 << 30, ResetStrategy: "month"}
}

func (s *Server) subURLFor(r *http.Request, u *store.User) string {
	if url, err := s.svc.SubscriptionURL(r.Context(), u); err == nil {
		return url
	}
	return "https://example.com/s/" + u.SubToken
}

// subTest shows what a client gets: format and headers (no device is registered).
func (s *Server) subTest(r *http.Request) (any, error) {
	var in struct {
		UserID    int64                    `json:"userId"`
		UserAgent string                   `json:"userAgent"`
		HWID      string                   `json:"hwid"`
		IP        string                   `json:"ip"`
		Format    string                   `json:"format"`
		Headers   *[]service.SubHeader     `json:"headers"` // unsaved draft
		Basics    *service.SubBasics       `json:"basics"`
		Rules     *[]service.SubRule       `json:"rules"`
		Routing   *service.ClientRouting   `json:"routing"`
		Page      *service.SubPage         `json:"page"`
		Servers   *[]service.SubServerEdit `json:"servers"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	u := s.subUser(r, in.UserID)
	hs, err := s.svc.SubHeaders(ctx)
	if err != nil {
		return nil, err
	}
	if in.Headers != nil {
		hs = *in.Headers
	}
	b := s.svc.SubBasicsGet(ctx)
	if in.Basics != nil {
		b = *in.Basics
	}
	rules, err := s.svc.SubRules(ctx)
	if err != nil {
		return nil, err
	}
	if in.Rules != nil {
		rules = *in.Rules
		if err := service.CheckSubRules(rules); err != nil {
			return nil, service.InField("«Форматы»", err)
		}
	}
	var serverDraft []service.SubServerEdit
	if in.Servers != nil {
		serverDraft = *in.Servers
		if err := service.CheckSubServers(serverDraft); err != nil {
			return nil, service.InField("«Серверы»", err)
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", in.UserAgent)
	if in.IP != "" && net.ParseIP(in.IP) == nil {
		return nil, badRequest("«Проверка»: неверный IP запроса")
	}
	if in.Format != "" {
		if _, ok := subscription.ParseFormat(in.Format); !ok {
			return nil, badRequest("«Проверка»: неизвестный формат подписки")
		}
	}
	req.RemoteAddr = net.JoinHostPort(in.IP, "0")
	req.Header.Set("x-hwid", in.HWID)
	format, rule := subscription.Pick(req, in.Format, u.ClientType, rules)
	selection := subscription.Selection{Format: format, Allowed: true, Servers: []subscription.ServerSummary{}}
	if format != subscription.FormatHTML {
		var err error
		selection, err = subscription.InspectWithDraft(ctx, s.svc, u, req, in.Format, format, serverDraft)
		if err != nil {
			return nil, err
		}
		format = selection.Format
	}
	routing, err := s.svc.ClientRouting(ctx)
	if err != nil {
		return nil, err
	}
	if in.Routing != nil {
		routing = *in.Routing
	}
	if err := service.CheckClientRouting(&routing); err != nil {
		return nil, err
	}
	subURL := s.subURLFor(r, u)
	var renderedBody string
	var decodedUris string
	var bodyBytes []byte
	if format != subscription.FormatHTML {
		hosts := selection.Hosts
		if selection.Reason == "" && b.FirstUsernameEnabled() {
			hosts = service.WithFirstConfigUsername(hosts, u.Username)
			if len(hosts) > 0 {
				for i := range selection.Servers {
					if selection.Servers[i].Excluded == "" {
						selection.Servers[i].Name = hosts[0].Remark
						break
					}
				}
			}
		}
		var uris string
		bodyBytes, _, uris, err = subscription.RenderBody(format, hosts, selection.Reason, u.UUID, in.UserAgent, subURL, rule, routing)
		if err != nil {
			return nil, err
		}
		renderedBody = string(bodyBytes)
		decodedUris = uris
	}
	vars := subscription.UserVars(u, subURL, b, time.Now())
	headers := subscription.RenderClientHeaders(hs, vars, in.UserAgent, format, routing)
	// Automatic provider routing for link-based and Happ/INCY JSON subscriptions.
	if subscription.LinkRouting(format, in.UserAgent, selection.Hosts) {
		headers = subscription.RoutingHeadersForBody(hs, headers, in.UserAgent, b.Title, format, routing, bodyBytes)
	}
	headers = subscription.FragmentHeaders(hs, headers, in.UserAgent, format, routing)
	page, err := s.svc.SubPage(ctx)
	if err != nil {
		return nil, err
	}
	headers = append(headers, selection.Headers...)
	if in.Page != nil {
		page = *in.Page
	}
	appLinks := []subscription.HeaderValue{}
	uaLow := strings.ToLower(in.UserAgent)
	for _, app := range page.Apps {
		link := strings.TrimSpace(app.Link)
		if link == "" {
			continue
		}
		uaMatches := app.ID != "" && strings.Contains(uaLow, strings.ToLower(app.ID))
		if !app.Enabled && !uaMatches {
			continue
		}
		expanded := strings.TrimSuffix(vars.Expand(link), "&outbound-dns=")
		appLinks = append(appLinks, subscription.HeaderValue{Name: app.Name, Value: expanded})
	}
	var routingProfile any
	var routingProfileFormat string
	for _, h := range headers {
		if strings.EqualFold(h.Name, "Routing") {
			if p, kind, ok := subscription.DecodeRoutingHeader(h.Value); ok {
				routingProfile, routingProfileFormat = p, kind
			}
		}
	}
	if headers == nil {
		headers = []subscription.HeaderValue{}
	}
	client := ""
	ownTemplate := false
	if rule != nil {
		client = rule.Note
		if client == "" {
			client = rule.Pattern
		}
		ownTemplate = rule.Template != "" && rule.Format == string(format)
	}
	return localize(r, map[string]any{
		"user": u.Username, "format": format, "headers": headers, "client": client,
		"ownTemplate": ownTemplate, "routingProfile": routingProfile, "routingProfileFormat": routingProfileFormat,
		"appLinks": appLinks, "selection": selection, "body": renderedBody, "decodedUris": decodedUris,
	}, "reason"), nil
}

// subTemplate reads a pasted client template: what is in it and the routing it carries.
func (s *Server) subTemplate(r *http.Request) (any, error) {
	var in struct {
		Format string `json:"format"`
		Text   string `json:"text"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	info, err := subscription.ReadTemplate(in.Format, in.Text)
	if err != nil {
		return nil, service.InField("«Свой шаблон»", err)
	}
	return info, nil
}

func isValidHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, c := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func demoDailyTraffic(now time.Time) []service.DayTraffic {
	downMiB := []int64{920, 1450, 2100, 1780, 3200, 2650, 4120, 1980, 2400, 3550, 2890, 4480, 3100, 2240}
	upMiB := []int64{140, 210, 320, 260, 490, 380, 610, 290, 340, 520, 410, 670, 430, 310}
	base := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	out := make([]service.DayTraffic, 0, len(downMiB))
	for i := range downMiB {
		day := base.AddDate(0, 0, -(len(downMiB) - 1 - i))
		out = append(out, service.DayTraffic{
			Day:  day.Unix(),
			Down: downMiB[i] << 20,
			Up:   upMiB[i] << 20,
		})
	}
	return out
}

func demoDevices(now time.Time) []*store.Device {
	return []*store.Device{
		{
			ID:        1,
			HWID:      "demo-a1b2c3d4e5",
			Platform:  "iOS",
			OSVersion: "18.2",
			Model:     "iPhone 16 Pro",
			UserAgent: "Happ/4.8.0",
			LastSeen:  now.Add(-12 * time.Minute).Unix(),
		},
		{
			ID:        2,
			HWID:      "demo-f6e7d8c9b0",
			Platform:  "Windows",
			OSVersion: "11",
			Model:     "Work Laptop",
			UserAgent: "KeqDroid/0.35.0",
			LastSeen:  now.Add(-3 * time.Hour).Unix(),
		},
	}
}

// subPreview renders the subscription page inside the panel (an iframe). A draft page config
// comes base64url-encoded in ?draft=, so changes are seen before saving.
func (s *Server) subPreview(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		http.Error(w, "not logged in", http.StatusUnauthorized)
		return
	}
	if _, ok := s.verify(r, c.Value); !ok {
		http.Error(w, "session expired", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	page, _ := s.svc.SubPage(ctx)
	b := s.svc.SubBasicsGet(ctx)
	if raw := r.URL.Query().Get("draft"); raw != "" {
		js, err := base64.RawURLEncoding.DecodeString(raw)
		var d subDraft
		if err != nil || json.Unmarshal(js, &d) != nil {
			http.Error(w, "bad draft", http.StatusBadRequest)
			return
		}
		if d.Page != nil {
			if d.Page.Accent != "" && !isValidHexColor(d.Page.Accent) {
				d.Page.Accent = "#39c5bb"
			}
			if err := service.CheckSubPage(d.Page); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			page = *d.Page
		}
		if d.Basics != nil {
			if err := service.CheckSubBasics(*d.Basics); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			b = *d.Basics
		}
	}
	id, _ := strconv.ParseInt(r.URL.Query().Get("user"), 10, 64)
	origUser := s.subUser(r, id)
	if r.URL.Query().Get("open") == "1" {
		http.Redirect(w, r, s.subURLFor(r, origUser), http.StatusFound)
		return
	}
	uCopy := *origUser
	u := &uCopy
	now := time.Now()

	lang := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang")))
	if lang != "ru" && lang != "en" {
		lang = i18n.FromRequest(r)
	}
	state := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("state")))
	switch state {
	case "active":
		u.Status = store.StatusActive
		if u.ExpireAt != nil && *u.ExpireAt < now.Unix() {
			exp := now.AddDate(0, 1, 0).Unix()
			u.ExpireAt = &exp
		}
	case "expired":
		u.Status = store.StatusExpired
		past := now.AddDate(0, 0, -3).Unix()
		u.ExpireAt = &past
	case "limited":
		u.Status = store.StatusLimited
		if u.TrafficLimitBytes == nil || *u.TrafficLimitBytes <= 0 {
			lim := int64(100 << 30)
			u.TrafficLimitBytes = &lim
		}
		u.TrafficUsedBytes = *u.TrafficLimitBytes
	case "disabled":
		u.Status = store.StatusDisabled
	case "hwid_full":
		u.Status = store.StatusActive
	}

	d, err := subscription.BuildPageLang(u, s.subURLFor(r, u), b, page, now, lang)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d.Preview = true

	var devs []*store.Device
	var daily []service.DayTraffic
	var hwidOff bool
	var limit int
	if u.ID > 0 {
		devs, _ = s.svc.Devices(ctx, u.ID)
		daily, _ = s.svc.TrafficByDay(ctx, u.ID, 14)
		hwidEnabled, _ := s.svc.Setting(ctx, service.SettingHWIDEnabled, "true")
		hwidOff = hwidEnabled != "true" || u.HWIDOff
		if u.HWIDLimit != nil {
			limit = int(*u.HWIDLimit)
		} else if v, _ := s.svc.Setting(ctx, service.SettingHWIDLimit, "0"); v != "" {
			limit, _ = strconv.Atoi(v)
		}
	} else {
		devs = demoDevices(now)
		daily = demoDailyTraffic(now)
		hwidOff = false
		limit = 3
	}
	if state == "hwid_full" {
		hwidOff = false
		if limit <= 0 {
			limit = max(2, len(devs))
		}
		if len(devs) < limit {
			extras := demoDevices(now)
			for len(devs) < limit {
				idx := len(devs)
				sample := *extras[idx%len(extras)]
				sample.ID = int64(idx + 1)
				sample.HWID = "demo-slot-" + strconv.Itoa(idx+1)
				devs = append(devs, &sample)
			}
		}
	}
	subscription.PopulatePageExtras(&d, devs, limit, hwidOff, daily, "", now)
	subscription.PopulatePagePolicy(&d, s.svc.HWIDInactiveDays(ctx), s.svc.IPLimitOf(ctx, u))
	if page.ShowLocationsEnabled() && d.Active {
		var locs []string
		if u.ID > 0 {
			if hosts, herr := s.svc.CurrentHosts(ctx, u); herr == nil {
				for _, host := range hosts {
					if host.Hidden {
						continue
					}
					if rmk := strings.TrimSpace(host.Remark); rmk != "" {
						locs = append(locs, rmk)
					}
				}
			}
		}
		if len(locs) == 0 {
			locs = []string{"🇳🇱 Amsterdam", "🇩🇪 Frankfurt", "🇫🇮 Helsinki"}
		}
		subscription.PopulatePageLocations(&d, locs)
	}
	subscription.ApplyPageLang(&d, lang)
	subscription.ApplyDetectedOS(&d, subscription.DetectClientOS(r))
	subscription.ApplyLangSwitchURLs(&d, r)
	d.ScriptURL = "preview.js"
	var buf bytes.Buffer
	if err := subscription.RenderPage(&buf, d); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// The page is shown in a frame of the panel; script-src 'self' intersects cleanly with nginx's CSP.
	imgSrc := "data:"
	if d.LogoURL != "" {
		imgSrc = "data: https:"
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", "default-src 'none'; img-src "+imgSrc+"; style-src 'unsafe-inline'; script-src 'self'; frame-ancestors 'self'")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) subPreviewScript(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		http.Error(w, "not logged in", http.StatusUnauthorized)
		return
	}
	if _, ok := s.verify(r, c.Value); !ok {
		http.Error(w, "session expired", http.StatusUnauthorized)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(subscription.PageScript)
}

// checkDraft validates every tab of a subscription draft, naming the tab of an error.
func checkDraft(in *subDraft) error {
	if in.Basics != nil {
		if err := service.CheckSubBasics(*in.Basics); err != nil {
			return service.InField("«Основное»", err)
		}
	}
	if in.Headers != nil {
		if err := service.CheckSubHeaders(*in.Headers); err != nil {
			return service.InField("«Заголовки»", err)
		}
	}
	if in.Page != nil {
		if err := service.CheckSubPage(in.Page); err != nil {
			return err // names «Страница» or «Приложения» itself
		}
	}
	if in.Rules != nil {
		if err := service.CheckSubRules(*in.Rules); err != nil {
			return service.InField("«Форматы»", err)
		}
	}
	if in.Routing != nil {
		if err := service.CheckClientRouting(in.Routing); err != nil {
			return service.InField("«Маршруты»", err)
		}
	}
	if in.Servers != nil {
		if err := service.CheckSubServers(*in.Servers); err != nil {
			return service.InField("«Серверы»", err)
		}
	}
	return nil
}
