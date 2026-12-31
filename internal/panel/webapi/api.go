package webapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/vyto4ka/vynel/internal/decoy"
	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/subscription"
	"github.com/vyto4ka/vynel/internal/panel/usertransfer"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

func (s *Server) routes() {
	s.api.HandleFunc("POST /api/login", s.login)
	s.api.HandleFunc("POST /api/logout", s.logout)
	s.api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, &httpError{http.StatusNotFound, "unknown API endpoint"})
	})

	s.handle("GET /api/session", s.session)
	s.handle("POST /api/session/ping", s.sessionPing)
	s.handle("POST /api/session/closing", s.sessionClosing)
	s.handle("POST /api/account", s.account)
	s.handle("GET /api/overview", s.overview)
	s.handle("GET /api/stats", s.stats)
	s.handle("GET /api/stats/load", s.serverLoad)
	s.handle("GET /api/stats/availability", s.serverAvailability)
	s.handle("GET /api/qr", s.qr)
	s.handle("GET /api/audit", s.audit)

	s.handle("GET /api/users", s.users)
	s.handle("POST /api/users", s.createUser)
	s.handle("GET /api/users/export", s.usersExport)
	s.handle("POST /api/users/import", s.usersImport)
	s.handle("POST /api/users/import-remnawave", s.usersImportRemnawave)
	s.handle("POST /api/users/bulk", s.usersBulk)
	s.handle("GET /api/users/{id}", s.user)
	s.handle("PATCH /api/users/{id}", s.updateUser)
	s.handle("PUT /api/users/{id}", s.updateUser)
	s.handle("POST /api/users/{id}/{action}", s.userAction)
	s.handle("DELETE /api/users/{id}", s.deleteUser)
	s.handle("DELETE /api/users/{id}/devices", s.deleteAllDevices)
	s.handle("DELETE /api/users/{id}/devices/{device}", s.deleteDevice)

	s.handle("GET /api/groups", s.groups)
	s.handle("POST /api/groups", s.createGroup)
	s.handle("PATCH /api/groups/{id}", s.updateGroup)
	s.handle("DELETE /api/groups/{id}", s.deleteGroup)
	s.handle("POST /api/groups/{id}/access", s.grant)
	s.handle("DELETE /api/groups/{id}/access", s.revoke)

	s.handle("GET /api/templates", s.templates)
	s.handle("POST /api/templates", s.saveTemplate)
	s.handle("PUT /api/templates/{id}", s.saveTemplate)
	s.handle("DELETE /api/templates/{id}", s.deleteTemplate)

	s.handle("GET /api/nodes", s.nodes)
	s.handle("GET /api/self-host", s.selfHost)
	s.handle("POST /api/self-host/certs/renew", s.renewSelfCerts)
	s.handle("POST /api/nodes", s.createNode)
	s.handle("PATCH /api/nodes/{id}", s.updateNode)
	s.handle("DELETE /api/nodes/{id}", s.deleteNode)
	s.handle("POST /api/nodes/{id}/token", s.nodeToken)
	s.handle("GET /api/nodes/{id}/checklist", s.nodeChecklist)
	s.handle("GET /api/nodes/{id}/wizard", s.nodeWizard)
	s.handle("POST /api/nodes/{id}/confirm-requirements", s.confirmRequirements)
	s.handle("POST /api/nodes/{id}/action", s.nodeAction)
	s.handle("POST /api/nodes/{id}/certs/renew", s.renewNodeCerts)
	s.handle("GET /api/nodes/{id}/inventory", s.nodeInventory)
	s.handle("GET /api/nodes/{id}/access", s.nodeAccess)
	s.handle("PUT /api/nodes/{id}/access/groups/{groupId}", s.setNodeGroupAccess)
	s.handle("GET /api/nodes/vycheck", s.nodesVycheck)
	s.handle("POST /api/nodes/vycheck", s.startNodesVycheck)
	s.handle("POST /api/nodes/vycheck/cancel", s.cancelNodesVycheck)
	s.handle("GET /api/updates", s.getUpdates)
	s.handle("POST /api/updates/check", s.checkUpdates)
	s.handle("POST /api/updates/channel", s.setUpdateChannel)
	s.handle("POST /api/updates/run", s.runUpdates)
	s.handle("GET /api/updates/log", s.updateLog)
	s.handle("POST /api/updates/dismiss", s.dismissUpdate)

	s.handle("GET /api/profiles", s.profiles)
	s.handle("GET /api/profile-templates", s.profileTemplates)
	s.handle("POST /api/profiles", s.createProfile)
	s.handle("PATCH /api/profiles/{id}", s.updateProfile)
	s.handle("DELETE /api/profiles/{id}", s.deleteProfile)

	s.handle("POST /api/inbounds", s.attachInbound)
	s.handle("PATCH /api/inbounds/{id}", s.updateInbound)
	s.handle("DELETE /api/inbounds/{id}", s.detachInbound)
	s.handle("GET /api/inbounds/{id}/config", s.inboundConfig)
	s.handle("POST /api/setup/auto-access", s.setupAutoAccess)
	s.editorRoutes()
	s.xrayRoutes()
	s.warpRoutes()
	s.geoRoutes()

	s.subscriptionRoutes()
	s.extraRoutes()
	s.insightRoutes()
	s.billingRoutes()
	s.botRoutes()
	s.v1Routes()
	s.integrationRoutes()

	s.handle("GET /api/settings", s.settings)
	s.handle("PUT /api/settings", s.setSetting)
	s.handle("GET /api/settings/check-port", s.checkSettingPort)
	s.handle("POST /api/settings/stealth", s.stealth)
	s.handle("GET /api/network", s.network)
}

// ---- DTOs ----

// User is a user as the UI sees it.
type User struct {
	ID            int64   `json:"id"`
	Username      string  `json:"username"`
	Status        string  `json:"status"`
	Enabled       bool    `json:"enabled"`
	ExpireAt      *int64  `json:"expireAt"`
	TrafficLimit  *int64  `json:"trafficLimit"`
	TrafficUsed   int64   `json:"trafficUsed"`
	LifetimeUsed  int64   `json:"lifetimeUsed"`
	ResetStrategy string  `json:"resetStrategy"`
	HWIDLimit     *int64  `json:"hwidLimit"`
	HWIDOff       bool    `json:"hwidOff"`
	IPLimit       *int64  `json:"ipLimit"`
	ClientType    string  `json:"clientType"`
	Note          string  `json:"note"`
	TelegramID    *int64  `json:"telegramId"`
	OnlineAt      *int64  `json:"onlineAt"`
	CreatedAt     int64   `json:"createdAt"`
	SubLastAt     *int64  `json:"subLastAt"`
	SubLastUA     string  `json:"subLastUA"`
	GroupIDs      []int64 `json:"groupIds"`
	TemplateID    *int64  `json:"templateId"`
}

func userDTO(u *store.User, groups []int64) User {
	if groups == nil {
		groups = []int64{}
	}
	return User{ID: u.ID, Username: u.Username, Status: u.Status, Enabled: !u.Disabled, ExpireAt: u.ExpireAt,
		TrafficLimit: u.TrafficLimitBytes, TrafficUsed: u.TrafficUsedBytes, LifetimeUsed: u.LifetimeUsedBytes,
		ResetStrategy: u.ResetStrategy, HWIDLimit: u.HWIDLimit, HWIDOff: u.HWIDOff, IPLimit: u.IPLimit, ClientType: u.ClientType, Note: u.Note, TelegramID: u.TelegramID, OnlineAt: u.OnlineAt,
		CreatedAt: u.CreatedAt, SubLastAt: u.SubLastAt, SubLastUA: u.SubLastUA, GroupIDs: groups, TemplateID: u.TemplateID}
}

// Node is a node with live numbers.
type Node struct {
	ID           int64     `json:"id"`
	Code         string    `json:"code"`
	Name         string    `json:"name"`
	Country      string    `json:"country"`
	Flag         string    `json:"flag"`
	Domain       string    `json:"domain"`
	PrimaryIP    string    `json:"primaryIp,omitempty"`
	DecoyPath    string    `json:"decoyPath"`
	Local        bool      `json:"local"`
	Manual       bool      `json:"manual"`
	Enabled      bool      `json:"enabled"`
	State        string    `json:"state"`
	LastSeenAt   *int64    `json:"lastSeenAt"`
	XrayVersion  string    `json:"xrayVersion"`
	AgentVersion string    `json:"agentVersion"`
	CaddyVersion string    `json:"caddyVersion"`
	NginxVersion string    `json:"nginxVersion"`
	Problems     []string  `json:"problems"`
	TodayBytes   int64     `json:"todayBytes"`
	Metrics      *Metrics  `json:"metrics"`
	Inbounds     []Inbound `json:"inbounds"`
	Addresses    []Address `json:"addresses"`
	// SetupStep is the node's place in the setup wizard: 0 = finished, 2 = choose profiles,
	// 3 = node variables, 4 = requirements. -1 = unknown (the step could not be computed).
	SetupStep        int                      `json:"setupStep"`
	HasConfig        bool                     `json:"hasConfig"`
	TemplateID       string                   `json:"templateId,omitempty"`
	TemplateTitle    string                   `json:"templateTitle,omitempty"`
	TemplateIDs      []string                 `json:"templateIds,omitempty"`
	TemplateTitles   []string                 `json:"templateTitles,omitempty"`
	TemplateOutdated bool                     `json:"templateOutdated,omitempty"`
	ConfigModified   bool                     `json:"configModified,omitempty"`
	Provider         *Provider                `json:"provider"` // where the node is rented, nil = not set
	Certs            []service.SelfCert       `json:"certs,omitempty"`
	CertsSupported   bool                     `json:"certsSupported,omitempty"`
	Warp             *service.NodeWarpSummary `json:"warp,omitempty"`
}

// Metrics are the latest host numbers of a node.
type Metrics struct {
	TS       int64   `json:"ts"`
	CPU      float64 `json:"cpu"`
	MemUsed  int64   `json:"memUsed"`
	MemTotal int64   `json:"memTotal"`
	Load1    float64 `json:"load1"`
	RxBps    int64   `json:"rxBps"`
	TxBps    int64   `json:"txBps"`
	Uptime   int64   `json:"uptime"`
	Online   int64   `json:"online"`
}

// Address is an IP of a node.
type Address struct {
	ID          int64  `json:"id"`
	IP          string `json:"ip"`
	Interface   string `json:"interface"`
	OnInterface bool   `json:"onInterface"`
	Primary     bool   `json:"primary"`
}

// Inbound is a proxy inbound on a node.
type Inbound struct {
	ID           int64          `json:"id"`
	NodeID       int64          `json:"nodeId"`
	ProfileID    int64          `json:"profileId"`
	TemplateID   string         `json:"templateId,omitempty"`
	ProfileName  string         `json:"profileName"`
	Tag          string         `json:"tag"`
	Listen       string         `json:"listen"`
	Port         int            `json:"port"`
	Enabled      bool           `json:"enabled"`
	Values       map[string]any `json:"values"`
	Host         *Host          `json:"host"`
	HostOverride map[string]any `json:"hostOverride"`
	Error        string         `json:"error,omitempty"`
}

// Host is a connection point.
type Host struct {
	Remark      string `json:"remark"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Network     string `json:"network"`
	Security    string `json:"security"`
	SNI         string `json:"sni"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"publicKey"`
	ShortID     string `json:"shortId"`
	Hidden      bool   `json:"hidden"`
}

func hostDTO(h service.Host) *Host {
	return &Host{Remark: h.Remark, Address: h.Address, Port: h.Port, Network: h.Network, Security: h.Security, SNI: h.SNI,
		Fingerprint: h.Fingerprint, PublicKey: h.PublicKey, ShortID: h.ShortID, Hidden: h.Hidden}
}

// ---- session, overview ----

func (s *Server) session(r *http.Request) (any, error) {
	ctx := r.Context()
	login, _ := s.svc.Setting(ctx, service.SettingWebLogin, "")
	url, _ := s.svc.WebURL(ctx)
	subBase, _ := s.svc.SubBase(ctx)
	hwid, _ := s.svc.Setting(ctx, service.SettingHWIDLimit, "0")
	hwidDefault, _ := strconv.Atoi(hwid)
	miniAppFS, _ := s.svc.Setting(ctx, service.SettingBotMiniAppFullscreen, "false")
	showWelcome, _ := s.svc.ShowWelcome(ctx)
	return map[string]any{"login": login, "method": s.svc.WebSessionMethod(ctx, current(r).ID), "loginMode": s.svc.LoginMode(ctx), "version": s.cfg.Version, "commit": s.panelCommit(), "webUrl": url, "passwordLogin": s.svc.PasswordLoginEnabled(ctx), "subBase": subBase,
		"ipDefault": s.svc.IPLimitOf(ctx, &store.User{}), "hwidDefault": hwidDefault, "miniAppFullscreen": miniAppFS == "true", "showWelcome": showWelcome}, nil
}

// sessionPing: the open page says it is alive every half a minute, and whether the admin did
// anything since the last ping (that resets the inactivity timer).
func (s *Server) sessionPing(r *http.Request) (any, error) {
	var in struct {
		Active bool `json:"active"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Active {
		s.svc.WebSessionCheck(r.Context(), current(r).ID, clientIP(r), true)
	}
	return map[string]int{"idleMinutes": s.svc.WebIdleMinutes(r.Context())}, nil
}

// sessionClosing: the page is being closed (or reloaded: then its next request keeps the session).
func (s *Server) sessionClosing(r *http.Request) (any, error) {
	return nil, s.svc.WebSessionClosing(r.Context(), current(r).ID)
}

func (s *Server) account(r *http.Request) (any, error) {
	var in struct {
		Current  string `json:"current"`
		Login    string `json:"login"`
		Password string `json:"password"`
		Generate bool   `json:"generate"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	done, err := s.guard.begin(clientIP(r))
	if err != nil {
		return nil, err
	}
	cur, _ := s.svc.Setting(ctx, service.SettingWebLogin, "")
	if err := s.svc.CheckAdmin(ctx, cur, in.Current); err != nil {
		done(false)
		return nil, badRequest("текущий пароль неверный")
	}
	done(true)
	pw := in.Password
	if in.Generate || pw == "" {
		var err error
		if pw, err = s.svc.SetAdminCredentials(ctx, actor(r), in.Login); err != nil {
			return nil, err
		}
	} else if err := s.svc.SetAdminPassword(ctx, actor(r), in.Login, pw); err != nil {
		return nil, err
	}
	login, _ := s.svc.Setting(ctx, service.SettingWebLogin, "")
	// The session key depends on the password: re-sign this browser's session so it stays in,
	// and explicitly revoke all other server-side web_sessions (firewall allowlist, session paths).
	w := r.Context().Value(writerKey{}).(http.ResponseWriter)
	sess := current(r)
	if sess.ID != "" {
		_, _ = s.svc.EndWebSessions(ctx, actor(r), "", sess.ID)
	}
	sess.Login = login
	if err := s.writeCookie(w, r, sess); err != nil {
		return nil, err
	}
	return map[string]string{"login": login, "password": pw}, nil
}

type writerKey struct{}

func (s *Server) overview(r *http.Request) (any, error) {
	ctx := r.Context()
	o, err := s.svc.Overview(ctx)
	if err != nil {
		return nil, err
	}
	daily, err := s.svc.TrafficByDay(ctx, 0, 30)
	if err != nil {
		return nil, err
	}
	nodes, err := s.nodeList(r, false)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, n := range o.UsersByStatus {
		total += n
	}
	top := make([]map[string]any, 0, len(o.TopUsers))
	for _, t := range o.TopUsers {
		top = append(top, map[string]any{"id": t.UserID, "username": t.Username, "bytes": t.Bytes})
	}
	url, _ := s.svc.WebURL(ctx)
	showWelcome, _ := s.svc.ShowWelcome(ctx)
	return map[string]any{
		"users": map[string]int{"total": total, "active": o.UsersByStatus[store.StatusActive], "limited": o.UsersByStatus[store.StatusLimited],
			"expired": o.UsersByStatus[store.StatusExpired], "disabled": o.UsersByStatus[store.StatusDisabled]},
		"onlineNow": o.OnlineNow, "todayBytes": o.TodayBytes, "monthBytes": o.MonthBytes, "topUsers": top,
		"daily": dailyDTO(daily), "nodes": nodes, "webUrl": url, "version": s.cfg.Version, "showWelcome": showWelcome,
	}, nil
}

func dailyDTO(d []service.DayTraffic) []map[string]int64 {
	out := make([]map[string]int64, 0, len(d))
	for _, x := range d {
		out = append(out, map[string]int64{"day": x.Day, "up": x.Up, "down": x.Down})
	}
	return out
}

func (s *Server) qr(r *http.Request) (any, error) {
	text := r.URL.Query().Get("text")
	if text == "" || len(text) > 2000 {
		return nil, badRequest("text is required")
	}
	png, err := qrcode.Encode(text, qrcode.Medium, 384)
	if err != nil {
		return nil, err
	}
	return rawResponse{"image/png", png}, nil
}

func (s *Server) audit(r *http.Request) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	f := store.AuditFilter{
		Query:  q.Get("q"),
		Actor:  q.Get("actor"),
		Action: q.Get("action"),
		Entity: q.Get("entity"),
		Limit:  limit,
		Offset: offset,
	}
	es, total, err := s.svc.AuditFiltered(ctx, f)
	if err != nil {
		return nil, err
	}
	labels := s.svc.BotAdminLabels(ctx)
	out := make([]map[string]any, 0, len(es))
	for _, e := range es {
		actorLabel := e.ActorID
		switch {
		case e.Actor == "bot":
			actorLabel = service.ResolveBotActorLabel(e.ActorID, labels)
		case e.Actor == "web" && strings.HasPrefix(e.ActorID, "bot:"):
			actorLabel = service.ResolveBotActorLabel(e.ActorID, labels)
		case actorLabel == "":
			actorLabel = e.Actor
		}
		out = append(out, map[string]any{"id": e.ID, "ts": e.TS, "actor": e.Actor, "actorId": e.ActorID, "actorLabel": actorLabel,
			"action": e.Action, "entity": e.Entity, "entityId": e.EntityID, "diff": e.Diff})
	}
	if w, ok := ctx.Value(writerKey{}).(http.ResponseWriter); ok && w != nil {
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
	}
	if p := q.Get("paged"); p == "1" || p == "true" {
		return map[string]any{"items": out, "total": total, "hasMore": offset+len(out) < total}, nil
	}
	return out, nil
}

// ---- users ----

// users lists users. With ?limit= it answers a page: {"users": […], "total": N} (the panel asks
// for pages: tens of thousands of users at once were seconds of work every 20 s).
func (s *Server) users(r *http.Request) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	f := store.UserFilter{Status: q.Get("status"), Search: q.Get("search"), Sort: q.Get("sort"), Desc: q.Get("dir") == "desc"}
	if g, err := strconv.ParseInt(q.Get("group"), 10, 64); err == nil && g > 0 {
		f.GroupID = &g
	}
	if on := q.Get("online"); on == "1" || on == "true" {
		since := s.svc.Now().Add(-service.OnlineWindow).Unix()
		f.OnlineSince = &since
	}
	if days, err := strconv.Atoi(q.Get("expiring")); err == nil && days > 0 {
		now := s.svc.Now()
		from := now.Unix()
		to := now.AddDate(0, 0, days).Unix()
		f.ExpiringFrom = &from
		f.ExpiringTo = &to
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit > 0 {
		f.Limit = min(limit, 1000)
		f.Offset, _ = strconv.Atoi(q.Get("offset"))
	}
	us, err := s.svc.Users(ctx, f)
	if err != nil {
		return nil, err
	}
	groups, err := s.svc.UsersGroups(ctx, us)
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(us))
	for _, u := range us {
		out = append(out, userDTO(u, groups[u.ID]))
	}
	if limit <= 0 {
		return out, nil
	}
	total, err := s.svc.CountUsers(ctx, f)
	if err != nil {
		return nil, err
	}
	return map[string]any{"users": out, "total": total}, nil
}

func (s *Server) createUser(r *http.Request) (any, error) {
	var in struct {
		Username     string  `json:"username"`
		TemplateID   int64   `json:"templateId"`
		GroupIDs     []int64 `json:"groupIds"`
		Note         string  `json:"note"`
		TelegramID   *int64  `json:"telegramId"`
		ExpireAt     *int64  `json:"expireAt"`
		NeverExpires bool    `json:"neverExpires"`
		TrafficLimit *int64  `json:"trafficLimit"`
		Reset        string  `json:"resetStrategy"`
		HWIDLimit    *int64  `json:"hwidLimit"`
		IPLimit      *int64  `json:"ipLimit"`
		SubToken     string  `json:"subToken"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	var tgID *int64
	if in.TelegramID != nil && *in.TelegramID != 0 {
		tgID = in.TelegramID
	}
	ci := service.CreateUserInput{Username: in.Username, TemplateID: in.TemplateID, GroupIDs: in.GroupIDs, Note: in.Note, TelegramID: tgID,
		NeverExpires: in.NeverExpires, TrafficLimitBytes: in.TrafficLimit, ResetStrategy: in.Reset, HWIDLimit: in.HWIDLimit, IPLimit: in.IPLimit,
		SubToken: in.SubToken}
	if in.ExpireAt != nil {
		t := time.Unix(*in.ExpireAt, 0)
		ci.ExpireAt = &t
	}
	u, err := s.svc.CreateUser(r.Context(), actor(r), ci)
	if err != nil {
		return nil, subTokenTaken(err, in.SubToken)
	}
	g, _ := s.svc.UserGroupIDs(r.Context(), u.ID)
	return userDTO(u, g), nil
}

// subTokenTaken explains a conflict on an own link end (the username is checked first).
func subTokenTaken(err error, token string) error {
	if token != "" && errors.Is(err, service.ErrConflict) {
		return badRequest("такое имя или такая ссылка уже заняты")
	}
	return err
}

func (s *Server) user(r *http.Request) (any, error) {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	u, err := s.svc.User(ctx, id)
	if err != nil {
		return nil, err
	}
	groups, err := s.svc.UserGroupIDs(ctx, id)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"user": userDTO(u, groups), "uuid": u.UUID}
	if url, err := s.svc.SubscriptionURL(ctx, u); err == nil {
		out["subUrl"] = url
	} else {
		out["subError"] = err.Error()
	}
	devs, err := s.svc.Devices(ctx, id)
	if err != nil {
		return nil, err
	}
	dl := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		dl = append(dl, map[string]any{"id": d.ID, "hwid": d.HWID, "platform": d.Platform, "osVersion": d.OSVersion, "model": d.Model,
			"userAgent": d.UserAgent, "firstSeen": d.FirstSeen, "lastSeen": d.LastSeen, "lastIp": d.LastIP})
	}
	out["devices"] = dl
	limit, _ := s.svc.Setting(ctx, service.SettingHWIDLimit, "0")
	out["hwidDefault"], _ = strconv.Atoi(limit)
	out["ipDefault"] = s.svc.IPLimitOf(ctx, &store.User{})
	ips := s.svc.IPs().Online(id)
	if ips == nil {
		ips = []service.OnlineAddr{}
	}
	out["ips"] = ips
	byNode, err := s.svc.UserTrafficByNode(ctx, id, 30)
	if err != nil {
		return nil, err
	}
	bn := make([]map[string]any, 0, len(byNode))
	for _, t := range byNode {
		bn = append(bn, map[string]any{"code": t.Code, "bytes": t.Bytes})
	}
	out["trafficByNode"] = bn
	daily, err := s.svc.TrafficByDay(ctx, id, 30)
	if err != nil {
		return nil, err
	}
	out["daily"] = dailyDTO(daily)
	hosts, err := s.svc.CurrentHosts(ctx, u)
	if err != nil {
		return nil, err
	}
	grants, err := s.svc.UserGrants(ctx, id)
	if err != nil {
		return nil, err
	}
	out["grants"] = grants
	links := make([]map[string]any, 0, len(hosts))
	for _, h := range hosts {
		if h.Balancer != nil {
			continue
		}
		links = append(links, map[string]any{"tag": h.Tag, "node": h.NodeCode, "remark": h.Remark, "hidden": h.Hidden, "link": subscription.Link(h, u.UUID)})
	}
	out["links"] = links
	return localize(r, out, "problem"), nil
}

func (s *Server) updateUser(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Note          *string         `json:"note"`
		TelegramID    json.RawMessage `json:"telegramId"`
		HWIDLimit     *int64          `json:"hwidLimit"`
		HWIDOff       *bool           `json:"hwidOff"`
		IPLimit       *int64          `json:"ipLimit"`
		ClientType    *string         `json:"clientType"`
		ResetStrategy *string         `json:"resetStrategy"`
		Enabled       *bool           `json:"enabled"`
		GroupIDs      []int64         `json:"groupIds"`
		// Expiry: set expireAt, or neverExpires.
		ExpireAt     *int64 `json:"expireAt"`
		NeverExpires bool   `json:"neverExpires"`
		// Traffic limit: set trafficLimit (<=0 = unlimited) together with setTrafficLimit.
		TrafficLimit    *int64 `json:"trafficLimit"`
		SetTrafficLimit bool   `json:"setTrafficLimit"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	var u *store.User
	if in.Note != nil || in.HWIDLimit != nil || in.HWIDOff != nil || in.IPLimit != nil || in.ClientType != nil || in.ResetStrategy != nil {
		if u, err = s.svc.SetUserDetails(ctx, a, id, service.UserDetailsInput{Note: in.Note, HWIDLimit: in.HWIDLimit, HWIDOff: in.HWIDOff, IPLimit: in.IPLimit,
			ClientType: in.ClientType, ResetStrategy: in.ResetStrategy}); err != nil {
			return nil, err
		}
	}
	if rawTG := bytes.TrimSpace(in.TelegramID); len(rawTG) > 0 {
		var tgPtr *int64
		if string(rawTG) != "null" {
			var v int64
			if err := json.Unmarshal(rawTG, &v); err != nil {
				return nil, badRequest("telegramId: ожидается целое число или null")
			}
			if v != 0 {
				tgPtr = &v
			}
		}
		if u, err = s.svc.SetUserIdentity(ctx, a, id, service.UserIdentityInput{SetTelegramID: true, TelegramID: tgPtr}); err != nil {
			return nil, err
		}
	}
	if in.Enabled != nil {
		if u, err = s.svc.SetUserEnabled(ctx, a, id, *in.Enabled); err != nil {
			return nil, err
		}
	}
	if in.GroupIDs != nil {
		if u, err = s.svc.SetUserGroups(ctx, a, id, in.GroupIDs); err != nil {
			return nil, err
		}
	}
	if in.NeverExpires {
		if u, err = s.svc.SetUserExpiry(ctx, a, id, nil); err != nil {
			return nil, err
		}
	} else if in.ExpireAt != nil {
		t := time.Unix(*in.ExpireAt, 0)
		if u, err = s.svc.SetUserExpiry(ctx, a, id, &t); err != nil {
			return nil, err
		}
	}
	if in.SetTrafficLimit {
		if u, err = s.svc.SetUserTrafficLimit(ctx, a, id, in.TrafficLimit); err != nil {
			return nil, err
		}
	}
	if u == nil {
		if u, err = s.svc.User(ctx, id); err != nil {
			return nil, err
		}
	}
	g, _ := s.svc.UserGroupIDs(ctx, id)
	return userDTO(u, g), nil
}

func (s *Server) userAction(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	var u *store.User
	switch r.PathValue("action") {
	case "extend":
		var in struct{ Months, Days int }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		u, err = s.svc.ExtendUser(ctx, a, id, in.Months, in.Days)
	case "reset":
		u, err = s.svc.ResetUserTraffic(ctx, a, id)
	case "reissue":
		var in struct{ Token, UUID bool }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if !in.Token && !in.UUID {
			in.Token = true
		}
		u, err = s.svc.ReissueUser(ctx, a, id, in.Token, in.UUID)
	case "link":
		var in struct {
			Token string `json:"token"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		u, err = s.svc.SetSubToken(ctx, a, id, in.Token)
		err = subTokenTaken(err, in.Token)
	default:
		return nil, &httpError{http.StatusNotFound, "unknown action"}
	}
	if err != nil {
		return nil, err
	}
	g, _ := s.svc.UserGroupIDs(ctx, id)
	return userDTO(u, g), nil
}

func (s *Server) deleteUser(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteUser(r.Context(), actor(r), id)
}

func (s *Server) deleteAllDevices(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	n, err := s.svc.DeleteUserDevices(r.Context(), actor(r), id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "deleted": n}, nil
}

func (s *Server) deleteDevice(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	did, err := pathID(r, "device")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteDevice(r.Context(), actor(r), id, did)
}

// ---- groups ----

func (s *Server) groups(r *http.Request) (any, error) {
	ctx := r.Context()
	gs, err := s.svc.Groups(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.svc.GroupMemberCounts(ctx)
	if err != nil {
		return nil, err
	}
	labels, err := s.refLabels(r)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(gs))
	for _, g := range gs {
		rules, err := s.svc.AccessRules(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		rl := make([]map[string]any, 0, len(rules))
		for _, ru := range rules {
			lookupKey := ru.Kind + ":" + strconv.FormatInt(ru.RefID, 10)
			if ru.RefKey != "" {
				lookupKey = ru.Kind + ":" + ru.RefKey
			}
			label, ok := labels[lookupKey]
			if !ok {
				if ru.RefKey != "" {
					label = ru.RefKey
				} else {
					label = fmt.Sprintf("удалено (#%d)", ru.RefID)
				}
			}
			rl = append(rl, map[string]any{"kind": ru.Kind, "refId": ru.RefID, "refKey": ru.RefKey, "label": label})
		}
		out = append(out, map[string]any{"id": g.ID, "name": g.Name, "description": g.Description, "users": counts[g.ID], "rules": rl})
	}
	return localize(r, out, "label"), nil
}

// refLabels names access rule targets: templates, template inbounds, profile names, node codes, inbound tags.
func (s *Server) refLabels(r *http.Request) (map[string]string, error) {
	ctx := r.Context()
	lang := i18n.FromRequest(r)
	out := map[string]string{
		store.AccessAll + ":0":        "все серверы, каскады и балансировщики, и новые тоже",
		store.AccessEverything + ":0": "все серверы, каскады, балансировщики и внешние подписки, и новые тоже",
	}
	if xtpls, err := s.svc.XrayTemplates(ctx); err == nil {
		for _, xt := range xtpls {
			title := i18n.T(lang, xt.Title)
			out[store.AccessXrayTemplate+":"+xt.ID] = title
			for _, inb := range xt.Inbounds {
				out[store.AccessTemplateInbound+":"+xt.ID+":"+inb.Tag] = title + " · " + inb.Tag
			}
		}
	}
	ps, err := s.svc.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		out[store.AccessProfile+":"+strconv.FormatInt(p.ID, 10)] = p.Name
	}
	ns, err := s.svc.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	nodeCode := map[int64]string{}
	for _, n := range ns {
		nodeCode[n.ID] = n.Code
		lbl := xrayconf.CountryFlag(n.Country) + " " + n.Name + " (" + n.Code + ")"
		out[store.AccessNode+":"+strconv.FormatInt(n.ID, 10)] = lbl
		out[store.AccessNodeExclude+":"+strconv.FormatInt(n.ID, 10)] = lbl
	}
	is, err := s.svc.NodeInbounds(ctx, 0)
	if err != nil {
		return nil, err
	}
	for _, i := range is {
		lbl := i.Tag
		if code := nodeCode[i.NodeID]; code != "" && !strings.Contains(i.Tag, code) {
			lbl = code + "/" + i.Tag
		}
		out[store.AccessNodeInbound+":"+strconv.FormatInt(i.ID, 10)] = lbl
	}
	return out, nil
}

func (s *Server) createGroup(r *http.Request) (any, error) {
	var in struct{ Name, Description string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	g, err := s.svc.CreateGroup(r.Context(), actor(r), in.Name, in.Description)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"id": g.ID}, nil
}

func (s *Server) updateGroup(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct{ Name, Description string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	_, err = s.svc.UpdateGroup(r.Context(), actor(r), id, in.Name, in.Description)
	return nil, err
}

func (s *Server) deleteGroup(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteGroup(r.Context(), actor(r), id)
}

type accessIn struct {
	Kind   string `json:"kind"`
	RefID  int64  `json:"refId"`
	RefKey string `json:"refKey"`
}

func (s *Server) grant(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in accessIn
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return nil, s.svc.GrantAccessFull(r.Context(), actor(r), id, in.Kind, in.RefID, in.RefKey)
}

func (s *Server) revoke(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	refKey := strings.TrimSpace(r.URL.Query().Get("refKey"))
	var ref int64
	if rawRef := r.URL.Query().Get("refId"); rawRef != "" {
		ref, err = strconv.ParseInt(rawRef, 10, 64)
		if err != nil {
			return nil, badRequest("bad refId")
		}
	}
	return nil, s.svc.RevokeAccessFull(r.Context(), actor(r), id, r.URL.Query().Get("kind"), ref, refKey)
}

// ---- user templates ----

func (s *Server) templates(r *http.Request) (any, error) {
	ts, err := s.svc.UserTemplates(r.Context())
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(ts))
	for _, t := range ts {
		g := t.GroupIDs
		if g == nil {
			g = []int64{}
		}
		out = append(out, map[string]any{"id": t.ID, "name": t.Name, "isDefault": t.IsDefault, "expireMonths": t.ExpireMonths,
			"expireDays": t.ExpireDays, "trafficLimit": t.TrafficLimitBytes, "resetStrategy": t.ResetStrategy, "hwidLimit": t.HWIDLimit,
			"clientType": t.ClientType, "groupIds": g, "note": t.Note, "grants": t.Grants})
	}
	return out, nil
}

func (s *Server) saveTemplate(r *http.Request) (any, error) {
	var in struct {
		Name          string                `json:"name"`
		IsDefault     bool                  `json:"isDefault"`
		ExpireMonths  int                   `json:"expireMonths"`
		ExpireDays    int                   `json:"expireDays"`
		TrafficLimit  *int64                `json:"trafficLimit"`
		ResetStrategy string                `json:"resetStrategy"`
		HWIDLimit     *int64                `json:"hwidLimit"`
		ClientType    string                `json:"clientType"`
		GroupIDs      []int64               `json:"groupIds"`
		Note          string                `json:"note"`
		Grants        []store.TemplateGrant `json:"grants"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ti := service.UserTemplateInput{Grants: in.Grants, Name: in.Name, IsDefault: in.IsDefault, ExpireMonths: in.ExpireMonths, ExpireDays: in.ExpireDays,
		TrafficLimitBytes: in.TrafficLimit, ResetStrategy: in.ResetStrategy, HWIDLimit: in.HWIDLimit, ClientType: in.ClientType,
		GroupIDs: in.GroupIDs, Note: in.Note}
	if r.PathValue("id") == "" {
		_, err := s.svc.CreateUserTemplate(r.Context(), actor(r), ti)
		return nil, err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	_, err = s.svc.UpdateUserTemplate(r.Context(), actor(r), id, ti)
	return nil, err
}

func (s *Server) deleteTemplate(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteUserTemplate(r.Context(), actor(r), id)
}

// ---- nodes ----

func (s *Server) nodes(r *http.Request) (any, error) { return s.nodeList(r, true) }

// selfHost is the panel's own server for the card above the node list.
func (s *Server) selfHost(r *http.Request) (any, error) {
	return s.svc.SelfHost(r.Context())
}

// renewSelfCerts is POST /api/self-host/certs/renew {"domain": "..."} (empty = all panel domains).
func (s *Server) renewSelfCerts(r *http.Request) (any, error) {
	var in struct {
		Domain string `json:"domain"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if w, ok := r.Context().Value(writerKey{}).(http.ResponseWriter); ok {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	}
	renewed, err := s.svc.RenewSelfCerts(r.Context(), actor(r), in.Domain)
	if err != nil {
		return nil, err
	}
	host, _ := s.svc.SelfHost(r.Context())
	return map[string]any{"renewed": renewed, "selfHost": host}, nil
}

// renewNodeCerts is POST /api/nodes/{id}/certs/renew {"domain": "..."} (empty = all node domains).
func (s *Server) renewNodeCerts(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	n, err := s.svc.Node(ctx, id)
	if err != nil {
		return nil, err
	}
	if n.Manual {
		return nil, badRequest("на ноде с ручной настройкой сертификатами управляет администратор")
	}
	if w, ok := ctx.Value(writerKey{}).(http.ResponseWriter); ok {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	}
	var detail string
	if n.Local && s.svc.SelfCertRenew != nil {
		renewed, rerr := s.svc.SelfCertRenew(ctx, strings.ToLower(strings.TrimSpace(in.Domain)))
		if rerr != nil {
			_ = s.svc.LogNodeAction(ctx, actor(r), id, "certs", rerr.Error())
			return nil, rerr
		}
		detail = strings.Join(renewed, ", ")
		_ = s.svc.LogNodeAction(ctx, actor(r), id, "certs", detail)
	} else {
		if s.cfg.RenewCerts == nil {
			return nil, badRequest("управление сертификатами на нодах недоступно")
		}
		detail, err = s.cfg.RenewCerts(ctx, id, strings.ToLower(strings.TrimSpace(in.Domain)))
		res := "ok"
		if err != nil {
			res = err.Error()
		} else if detail != "" {
			res = detail
		}
		_ = s.svc.LogNodeAction(ctx, actor(r), id, "certs", res)
		if err != nil {
			return nil, badRequest(err.Error())
		}
	}
	var reported []*nodev1.CertInfo
	if s.cfg.CertStatus != nil {
		reported = s.cfg.CertStatus(id)
	}
	return map[string]any{"detail": detail, "certs": s.svc.NodeCerts(ctx, n, reported)}, nil
}

func (s *Server) nodeInventory(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	live := r.URL.Query().Get("live") == "1"
	return s.svc.NodeInventory(r.Context(), id, live)
}

func (s *Server) nodeAccess(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	q := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	view, err := s.svc.NodeAccess(r.Context(), id, q, limit, offset)
	if err != nil {
		return nil, err
	}
	lang := i18n.FromRequest(r)
	for i := range view.Groups {
		for j := range view.Groups[i].Inherited {
			if view.Groups[i].Inherited[j].Kind == store.AccessXrayTemplate {
				view.Groups[i].Inherited[j].Label = i18n.T(lang, view.Groups[i].Inherited[j].Label)
			}
		}
	}
	return view, nil
}

func (s *Server) setNodeGroupAccess(r *http.Request) (any, error) {
	nodeID, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	groupID, err := pathID(r, "groupId")
	if err != nil {
		return nil, err
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return nil, s.svc.SetNodeGroupAccess(r.Context(), actor(r), nodeID, groupID, in.Enabled)
}

func pickPrimaryIP(addrs []*store.Address, peers []string) string {
	for _, a := range addrs {
		if a.IsPrimary && a.OnInterface && a.Family == "v4" {
			return a.IP
		}
	}
	for _, a := range addrs {
		if a.IsPrimary && a.OnInterface {
			return a.IP
		}
	}
	for _, a := range addrs {
		if a.OnInterface && a.Family == "v4" {
			return a.IP
		}
	}
	for _, a := range addrs {
		if a.OnInterface {
			return a.IP
		}
	}
	if len(addrs) > 0 {
		return addrs[0].IP
	}
	if len(peers) > 0 {
		return peers[0]
	}
	return ""
}

func (s *Server) nodeList(r *http.Request, details bool) ([]Node, error) {
	ctx := r.Context()
	sts, err := s.svc.NodeStatuses(ctx, s.cfg.Connected)
	if err != nil {
		return nil, err
	}
	var profiles map[int64]string
	if details {
		ps, err := s.svc.Profiles(ctx)
		if err != nil {
			return nil, err
		}
		profiles = map[int64]string{}
		for _, p := range ps {
			profiles[p.ID] = p.Name
		}
	}
	var profSecrets map[int64]map[string]bool
	if details {
		profSecrets = map[int64]map[string]bool{}
		ps, _ := s.svc.Profiles(ctx)
		for _, p := range ps {
			profSecrets[p.ID] = secretNames(s.templateOf(ctx, p.TemplateID))
		}
	}
	cfgSummaries, err := s.svc.NodeConfigSummaries(ctx)
	if err != nil {
		return nil, err
	}
	lang := i18n.FromRequest(r)
	var providers map[int64]*store.Provider
	var warps map[int64]*service.NodeWarpSummary
	if details {
		if providers, err = s.svc.NodeProviders(ctx); err != nil {
			return nil, err
		}
		if warps, err = s.svc.NodeWarpSummaries(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]Node, 0, len(sts))
	for _, ns := range sts {
		n := ns.Node
		cs := cfgSummaries[n.ID]
		tplTitle := cs.TemplateTitle
		if tplTitle != "" {
			tplTitle = i18n.T(lang, tplTitle)
		}
		var tplTitles []string
		var nodeTplTitles map[string]string
		if len(cs.TemplateTitles) > 0 {
			tplTitles = make([]string, len(cs.TemplateTitles))
			nodeTplTitles = make(map[string]string, len(cs.TemplateIDs))
			for i, t := range cs.TemplateTitles {
				loc := i18n.T(lang, t)
				tplTitles[i] = loc
				if i < len(cs.TemplateIDs) {
					nodeTplTitles[cs.TemplateIDs[i]] = loc
				}
			}
		}
		d := Node{ID: n.ID, Code: n.Code, Name: n.Name, Country: n.Country, Flag: xrayconf.CountryFlag(n.Country), Domain: n.Domain, DecoyPath: n.DecoyPath,
			Local: n.Local, Manual: n.Manual, Enabled: n.Enabled, State: ns.State(), LastSeenAt: n.LastSeenAt, XrayVersion: n.XrayVersion,
			AgentVersion: n.AgentVersion, CaddyVersion: n.CaddyVersion, NginxVersion: n.NginxVersion, TodayBytes: ns.TodayBytes, Problems: []string{},
			Inbounds: []Inbound{}, Addresses: []Address{}, SetupStep: -1, Warp: warps[n.ID],
			HasConfig: cs.HasConfig, TemplateID: cs.TemplateID, TemplateTitle: tplTitle,
			TemplateIDs: cs.TemplateIDs, TemplateTitles: tplTitles,
			TemplateOutdated: cs.TemplateOutdated, ConfigModified: cs.ConfigModified}
		if details {
			if step, err := s.svc.NodeSetupStep(ctx, n.ID); err == nil {
				d.SetupStep = step
			}
		}
		if n.LastError != "" {
			d.Problems = append(d.Problems, n.LastError)
		}
		d.Problems = append(d.Problems, n.Warnings...)
		if m := ns.Metrics; m != nil {
			d.Metrics = &Metrics{TS: m.TS, CPU: m.CPU, MemUsed: m.MemUsed, MemTotal: m.MemTotal, Load1: m.Load1, RxBps: m.RxBps,
				TxBps: m.TxBps, Uptime: m.Uptime, Online: m.Online}
		}
		if p := providers[n.ID]; p != nil {
			pd := providerDTO(p)
			d.Provider = &pd
		}
		if details {
			nis, err := s.svc.NodeInbounds(ctx, n.ID)
			if err != nil {
				return nil, err
			}
			for _, ni := range nis {
				d.Inbounds = append(d.Inbounds, s.inboundDTO(r, ni, profiles, profSecrets[ni.ProfileID], tplTitle, nodeTplTitles))
			}
			addrs, err := s.svc.Addresses(ctx, n.ID)
			if err != nil {
				return nil, err
			}
			for _, a := range addrs {
				d.Addresses = append(d.Addresses, Address{ID: a.ID, IP: a.IP, Interface: a.Interface, OnInterface: a.OnInterface, Primary: a.IsPrimary})
			}
			d.PrimaryIP = pickPrimaryIP(addrs, n.PeerIPs)
			if !n.Manual {
				var reported []*nodev1.CertInfo
				if s.cfg.CertStatus != nil {
					reported = s.cfg.CertStatus(n.ID)
				}
				d.Certs = s.svc.NodeCerts(ctx, n, reported)
				d.CertsSupported = (n.Local && s.svc.SelfCertRenew != nil) || (n.NginxVersion != "" && slices.Contains(n.Capabilities, "certs"))
			}
		} else if len(n.PeerIPs) > 0 {
			d.PrimaryIP = n.PeerIPs[0]
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Server) inboundDTO(r *http.Request, ni *store.NodeInbound, profiles map[int64]string, secret map[string]bool, tplTitle string, tplTitles map[string]string) Inbound {
	pname := profiles[ni.ProfileID]
	if pname == "" {
		if tplTitle != "" {
			pname = tplTitle
		} else if ni.TemplateID != "" {
			if t := tplTitles[ni.TemplateID]; t != "" {
				pname = t
			} else if p, ok := xrayconf.GetBuiltinPreset(ni.TemplateID); ok {
				pname = i18n.T(i18n.FromRequest(r), p.Title)
			} else {
				pname = ni.TemplateID
			}
		} else {
			pname = ni.Tag
		}
	}
	d := Inbound{ID: ni.ID, NodeID: ni.NodeID, ProfileID: ni.ProfileID, TemplateID: ni.TemplateID, ProfileName: pname, Tag: ni.Tag,
		Enabled: ni.Enabled, Values: publicValues(ni.Values, secret), HostOverride: ni.Host}
	if d.HostOverride == nil {
		d.HostOverride = map[string]any{}
	}
	rendered, err := s.svc.RenderNodeInbound(r.Context(), ni.ID)
	if err != nil {
		d.Error = err.Error()
		return d
	}
	d.Listen, _ = rendered.Inbound["listen"].(string)
	if d.Listen == "" {
		d.Listen = "0.0.0.0"
	}
	d.Port, _ = rendered.Inbound["port"].(int)
	if h, err := s.svc.HostFor(r.Context(), ni); err == nil {
		d.Host = hostDTO(h)
	} else {
		d.Error = err.Error()
	}
	return d
}

// publicValues hides private keys and secret template variables from the UI.
func publicValues(v map[string]any, secret map[string]bool) map[string]any {
	out := map[string]any{}
	for k, x := range v {
		if secret[k] || strings.Contains(k, "PRIVATE") || strings.Contains(k, "SECRET") {
			out[k] = "•••"
			continue
		}
		out[k] = x
	}
	return out
}

type nodeIn struct {
	Name      string  `json:"name"`
	Country   string  `json:"country"`
	Domain    string  `json:"domain"`
	DecoyPath *string `json:"decoyPath"`
	Code      string  `json:"code"`
	// Manual: the panel manages only the Xray config; nginx and the network are the admin's.
	Manual bool `json:"manual"`
	// TemplateID applies an Xray template directly onto the new node.
	TemplateID string `json:"templateId"`
	// Attach these legacy profiles to a new node right away (compatibility).
	ProfileIDs []int64 `json:"profileIds"`
}

func (s *Server) createNode(r *http.Request) (any, error) {
	var in nodeIn
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	n, secret, err := s.svc.CreateNode(ctx, a, service.NodeInput{Name: in.Name, Country: in.Country, Domain: in.Domain, DecoyPath: in.DecoyPath, Code: in.Code, Manual: in.Manual})
	if err != nil {
		return nil, err
	}
	var warnings []string
	if strings.TrimSpace(in.TemplateID) != "" {
		if _, err := s.svc.ApplyNodeConfig(ctx, a, n.ID, service.NodeConfigApplyInput{
			TemplateID:        strings.TrimSpace(in.TemplateID),
			GrantDefaultGroup: true,
		}); err != nil {
			warnings = append(warnings, err.Error())
		}
	}
	for _, pid := range in.ProfileIDs {
		if _, err := s.svc.AttachProfile(ctx, a, service.AttachInput{NodeID: n.ID, ProfileID: pid}); err != nil {
			warnings = append(warnings, err.Error())
		}
	}
	return s.joinInfo(r, n, secret, warnings)
}

func (s *Server) joinInfo(r *http.Request, n *store.Node, secret string, warnings []string) (any, error) {
	out := map[string]any{"code": n.Code, "id": n.ID, "warnings": warnings, "ttl": fmt.Sprintf("%.0f ч", service.InstallTokenTTL.Hours())}
	if s.cfg.CAFingerprint == nil {
		out["error"] = "CA is not available"
		return out, nil
	}
	tok, err := s.svc.JoinToken(r.Context(), s.cfg.CAFingerprint(), secret)
	if err != nil {
		out["error"] = err.Error()
		return out, nil
	}
	out["token"] = tok
	out["command"] = s.svc.NodeInstallCommand(r.Context(), tok)
	return out, nil
}

func (s *Server) updateNode(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Name      string  `json:"name"`
		Country   string  `json:"country"`
		Domain    *string `json:"domain"`
		DecoyPath *string `json:"decoyPath"`
		Enabled   *bool   `json:"enabled"`
		Manual    *bool   `json:"manual"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	n, err := s.svc.Node(r.Context(), id)
	if err != nil {
		return nil, err
	}
	enabled, domain, manual := n.Enabled, n.Domain, n.Manual
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.Domain != nil {
		domain = *in.Domain
	}
	if in.Manual != nil {
		manual = *in.Manual
	}
	_, err = s.svc.UpdateNode(r.Context(), actor(r), id, service.NodeInput{Name: in.Name, Country: in.Country, Domain: domain, DecoyPath: in.DecoyPath, Manual: manual}, enabled)
	return nil, err
}

func (s *Server) deleteNode(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	n, err := s.svc.Node(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if n.Local {
		return nil, badRequest("локальную ноду (на сервере панели) удалить нельзя, её можно только выключить")
	}
	return nil, s.svc.DeleteNode(r.Context(), actor(r), id)
}

func (s *Server) nodeChecklist(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	steps, err := s.svc.NodeChecklist(r.Context(), id, s.cfg.Connected)
	if err != nil {
		return nil, err
	}
	return localize(r, steps, "title", "detail"), nil
}

// nodeWizard is the setup wizard of a node: the derived step and the requirement checks.
func (s *Server) nodeWizard(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	step, steps, err := s.svc.NodeWizard(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"step": step, "steps": localize(r, steps, "title", "detail")}, nil
}

// confirmRequirements marks the node's wizard requirements confirmed (confirm=false unconfirms).
func (s *Server) confirmRequirements(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Confirm *bool `json:"confirm"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ts := s.svc.Now().Unix()
	if in.Confirm != nil && !*in.Confirm {
		ts = 0
	}
	if err := s.svc.ConfirmNodeRequirements(r.Context(), actor(r), id, ts); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *Server) nodeAction(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Action string `json:"action"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if _, ok := service.NodeActions[in.Action]; !ok {
		return nil, badRequest("неизвестное действие")
	}
	if _, err := s.svc.Node(r.Context(), id); err != nil {
		return nil, err
	}
	if s.cfg.NodeAction == nil {
		return nil, badRequest("действия с нодами недоступны")
	}
	detail, actErr := s.cfg.NodeAction(r.Context(), id, in.Action)
	result := "ok"
	if actErr != nil {
		result = actErr.Error()
	}
	if err := s.svc.LogNodeAction(r.Context(), actor(r), id, in.Action, result); err != nil {
		return nil, err
	}
	if actErr != nil {
		return nil, badRequest(actErr.Error())
	}
	return map[string]string{"detail": detail}, nil
}

func (s *Server) nodeToken(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	n, err := s.svc.Node(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if n.Local {
		return nil, badRequest("локальной ноде токен не нужен")
	}
	secret, err := s.svc.ReissueInstallToken(r.Context(), actor(r), id)
	if err != nil {
		return nil, err
	}
	return s.joinInfo(r, n, secret, nil)
}

// ---- profiles and inbounds ----

func (s *Server) profiles(r *http.Request) (any, error) {
	ctx := r.Context()
	ps, err := s.svc.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	nis, err := s.svc.NodeInbounds(ctx, 0)
	if err != nil {
		return nil, err
	}
	tpls, err := s.svc.ProfileTemplates(ctx)
	if err != nil {
		return nil, err
	}
	titles := map[string]string{}
	secrets := map[string]map[string]bool{}
	for _, t := range tpls {
		titles[t.ID] = t.Title
		secrets[t.ID] = secretNames(s.templateOf(ctx, t.ID))
	}
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		var tags []string
		for _, ni := range nis {
			if ni.ProfileID == p.ID {
				tags = append(tags, ni.Tag)
			}
		}
		if tags == nil {
			tags = []string{}
		}
		over := p.Override
		if over == nil {
			over = map[string]any{}
		}
		out = append(out, map[string]any{"id": p.ID, "name": p.Name, "templateId": p.TemplateID, "templateTitle": titles[p.TemplateID],
			"values": publicValues(p.Values, secrets[p.TemplateID]), "override": over, "tagPattern": p.TagPattern, "remarkPattern": p.RemarkPattern, "inbounds": tags,
			"clientCustom": service.ClientOf(p).Custom})
	}
	return localize(r, out, "templateTitle"), nil
}

type profileIn struct {
	Name       string         `json:"name"`
	TemplateID string         `json:"templateId"`
	Values     map[string]any `json:"values"`
	Override   map[string]any `json:"override"`
	GroupIDs   []int64        `json:"groupIds"`
}

func (s *Server) createProfile(r *http.Request) (any, error) {
	var in profileIn
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)
	p, err := s.svc.CreateProfile(ctx, a, service.ProfileInput{Name: in.Name, TemplateID: in.TemplateID, Values: cleanValues(in.Values), Override: in.Override})
	if err != nil {
		return nil, err
	}
	for _, g := range in.GroupIDs {
		if err := s.svc.GrantAccess(ctx, a, g, store.AccessProfile, p.ID); err != nil {
			return nil, err
		}
	}
	return map[string]int64{"id": p.ID}, nil
}

// cleanValues turns "" into nil (back to the default) and numeric strings into numbers.
func cleanValues(v map[string]any) map[string]any {
	if v == nil {
		return nil
	}
	out := map[string]any{}
	for k, x := range v {
		if str, ok := x.(string); ok {
			if str == "" {
				out[k] = nil
				continue
			}
			if n, err := strconv.Atoi(str); err == nil {
				out[k] = n
				continue
			}
		}
		if f, ok := x.(float64); ok && f == float64(int(f)) {
			out[k] = int(f)
			continue
		}
		out[k] = x
	}
	return out
}

func (s *Server) deleteProfile(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteProfile(r.Context(), actor(r), id)
}

func (s *Server) attachInbound(r *http.Request) (any, error) {
	var in struct {
		NodeID    int64          `json:"nodeId"`
		ProfileID int64          `json:"profileId"`
		Port      int            `json:"port"`
		Values    map[string]any `json:"values"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ni, err := s.svc.AttachProfile(r.Context(), actor(r), service.AttachInput{NodeID: in.NodeID, ProfileID: in.ProfileID, PortOverride: in.Port, Values: cleanValues(in.Values)})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": ni.ID, "tag": ni.Tag}, nil
}

func (s *Server) detachInbound(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DetachInbound(r.Context(), actor(r), id)
}

// setupAutoAccess is the one-button step of the dashboard checklist: make sure the node has
// a working access. It creates the default Reality profile when there is none, grants it to
// the default group, attaches it to the node and resends the config. Idempotent.
func (s *Server) setupAutoAccess(r *http.Request) (any, error) {
	var in struct {
		NodeID int64 `json:"nodeId"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx, a := r.Context(), actor(r)

	nodes, err := s.svc.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	var node *store.Node
	if in.NodeID != 0 {
		for _, n := range nodes {
			if n.ID == in.NodeID {
				node = n
				break
			}
		}
		if node == nil {
			return nil, badRequest("нода не найдена")
		}
	} else {
		// Без указания: единственная подходящая нода (включённая, с доменом).
		for _, n := range nodes {
			if n.Enabled && n.Domain != "" {
				if node != nil {
					return nil, badRequest("несколько нод подходят — укажите nodeId")
				}
				node = n
			}
		}
		if node == nil {
			return nil, badRequest("нет включённой ноды с доменом — сначала добавьте сервер")
		}
	}

	inbounds, err := s.svc.NodeInbounds(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	if len(inbounds) > 0 {
		return map[string]any{"nodeId": node.ID, "templateId": inbounds[0].TemplateID, "tag": inbounds[0].Tag, "created": false}, nil
	}

	det, err := s.svc.ApplyNodeConfig(ctx, a, node.ID, service.NodeConfigApplyInput{
		TemplateID:        "vless-reality-selfsteal",
		GrantDefaultGroup: true,
	})
	if err != nil {
		return nil, err
	}
	tag := "vless-reality"
	if len(det.Inbounds) > 0 {
		tag = det.Inbounds[0].Tag
	}
	resynced := false
	if s.cfg.NodeAction != nil {
		if _, err := s.cfg.NodeAction(ctx, node.ID, "resync"); err == nil {
			resynced = true
		}
	}
	return map[string]any{
		"nodeId":      node.ID,
		"templateId":  det.TemplateID,
		"profileName": det.TemplateTitle,
		"tag":         tag,
		"created":     true,
		"resynced":    resynced,
	}, nil
}

// ---- settings ----

func (s *Server) settings(r *http.Request) (any, error) {
	ctx := r.Context()
	stored, err := s.svc.Settings(ctx)
	if err != nil {
		return nil, err
	}
	localIPs := s.localIPs(r)
	lang := i18n.FromRequest(r)
	known := map[string]bool{}
	out := make([]map[string]any, 0, len(settingDefs)+len(stored))
	for _, d := range settingDefs {
		known[d.Key] = true
		v, set := stored[d.Key]
		opts := d.Options
		if ipSettings[d.Key] {
			opts = localIPs
			if v != "" && !slices.Contains(opts, v) {
				opts = append([]string{v}, opts...)
			}
		}
		out = append(out, map[string]any{"key": d.Key, "section": i18n.T(lang, d.Section), "title": i18n.T(lang, d.Title), "hint": i18n.T(lang, d.Hint), "help": i18n.T(lang, d.Help), "type": d.Type,
			"options": opts, "default": d.Default, "value": v, "set": set, "movesPanel": movesPanel[d.Key]})
	}
	var extra []string
	for k := range stored {
		if !known[k] && !hiddenSettings[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		out = append(out, map[string]any{"key": k, "section": i18n.T(lang, "Прочее"), "title": k, "type": "string", "value": stored[k], "set": true})
	}
	return out, nil
}

func validSettingDomain(s string) bool {
	if len(s) == 0 || len(s) > 253 || !strings.Contains(s, ".") || strings.Contains(s, "..") {
		return false
	}
	if s[0] == '.' || s[0] == '-' || s[len(s)-1] == '.' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}

func (s *Server) setSetting(r *http.Request) (any, error) {
	var in struct{ Key, Value string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	in.Key = strings.TrimSpace(in.Key)
	if in.Key == "" || service.IsSecretSetting(in.Key) || hiddenSettings[in.Key] {
		return nil, badRequest("эту настройку нельзя менять отсюда")
	}
	in.Value = strings.TrimSpace(in.Value)
	known := false
	for _, d := range settingDefs {
		if d.Key != in.Key {
			continue
		}
		known = true
		switch d.Type {
		case "bool":
			if in.Value != "" && in.Value != "true" && in.Value != "false" {
				return nil, badRequest("ожидается true или false")
			}
		case "int":
			if in.Value != "" {
				if _, err := strconv.Atoi(in.Value); err != nil {
					return nil, badRequest("ожидается число")
				}
			}
		case "select":
			if !ipSettings[d.Key] && len(d.Options) > 0 && in.Value != "" && !slices.Contains(d.Options, in.Value) {
				return nil, badRequest("недопустимое значение настройки")
			}
		}
	}
	if !known {
		stored, err := s.svc.Settings(r.Context())
		if err != nil {
			return nil, err
		}
		if _, exists := stored[in.Key]; !exists {
			return nil, badRequest("эту настройку нельзя менять отсюда")
		}
	}
	switch in.Key {
	case service.SettingWebDomain, service.SettingSubDomain:
		if in.Value != "" && !validSettingDomain(in.Value) {
			return nil, badRequest("ожидается корректное доменное имя без http://, порта и пути")
		}
		in.Value = strings.ToLower(in.Value)
	case service.SettingWebPort, service.SettingSubPort:
		chk := s.svc.CheckPublicPort(r.Context(), in.Key, in.Value, "")
		if !chk.Available {
			if chk.Owner != "" {
				return nil, badRequest(fmt.Sprintf("%s: %s", chk.Reason, chk.Owner))
			}
			return nil, badRequest(chk.Reason)
		}
	case service.SettingWebAddress, service.SettingSubAddress:
		if in.Value != "" && net.ParseIP(in.Value) == nil {
			return nil, badRequest("ожидается IP-адрес")
		}
	case service.SettingHWIDInactiveDays:
		if in.Value != "" {
			n, err := strconv.Atoi(in.Value)
			if err != nil || n < 0 || n > 3650 {
				return nil, badRequest("ожидается число дней от 0 до 3650")
			}
		}
	case service.SettingWebDecoyPath, service.SettingSubDecoyPath:
		if in.Value != "" {
			cleaned, _, err := decoy.CheckCustomPath(in.Value)
			if err != nil {
				return nil, badRequest("путь к заглушке должен быть абсолютным путём к существующему HTML-файлу или папке с index.html")
			}
			in.Value = cleaned
		}
	}
	if in.Key == service.SettingSubPrefix {
		p := strings.Trim(in.Value, "/ ")
		if strings.ContainsAny(p, "?#% ;'") {
			return nil, badRequest("путь подписок: например s или api/v1/client, без ? # % ; ' и пробелов; пусто — корень домена")
		}
		if p == "" {
			in.Value = "/"
		} else {
			in.Value = "/" + p + "/"
		}
	}
	if in.Key == service.SettingWebPath {
		p := strings.Trim(in.Value, "/ ")
		if len(p) < 6 || strings.ContainsAny(p, "/?#% ;'") {
			return nil, badRequest("секретный путь: минимум 6 символов, без / ? # % ; ' и пробелов")
		}
		in.Value = "/" + p + "/"
	}
	if err := s.svc.SetSetting(r.Context(), actor(r), in.Key, in.Value); err != nil {
		return nil, err
	}
	url, _ := s.svc.WebURL(r.Context())
	return map[string]string{"webUrl": url}, nil
}

// checkSettingPort checks whether a port is valid and free on the panel host for sub.port or web.port.
func (s *Server) checkSettingPort(r *http.Request) (any, error) {
	q := r.URL.Query()
	key := strings.TrimSpace(q.Get("key"))
	if key == "" {
		key = service.SettingSubPort
	}
	if key != service.SettingSubPort && key != service.SettingWebPort {
		return nil, badRequest("неизвестная настройка порта")
	}
	res := s.svc.CheckPublicPort(r.Context(), key, q.Get("port"), q.Get("bind"))
	return localize(r, res, "reason"), nil
}

// localIPs lists the addresses of the panel's own server.
func (s *Server) localIPs(r *http.Request) []string {
	ips, _ := s.svc.LocalIPs(r.Context())
	if ips == nil {
		ips = []string{}
	}
	return ips
}

// stealth moves the panel to a random high port and a new secret path (docs/STEALTH.md §1).
func (s *Server) stealth(r *http.Request) (any, error) {
	var in struct{ Port, Path bool }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	url, err := s.svc.Stealth(r.Context(), actor(r), in.Port, in.Path)
	if err != nil {
		return nil, err
	}
	return map[string]string{"webUrl": url}, nil
}

func (s *Server) network(r *http.Request) (any, error) {
	n, err := s.svc.Network(r.Context())
	if err != nil {
		return nil, err
	}
	return localize(r, n, "error"), nil
}

// usersExport answers the transfer file (the format `vynel admin user transfer import`
// reads): uuid and subscription tokens included, groups by name. The browser offers it as a
// download; the token inside makes the file as sensitive as the panel itself.
func (s *Server) usersExport(r *http.Request) (any, error) {
	q := r.URL.Query()
	filter := store.UserFilter{Status: q.Get("status"), Search: q.Get("search")}
	if g, err := strconv.ParseInt(q.Get("group"), 10, 64); err == nil && g > 0 {
		filter.GroupID = &g
	}
	f, err := usertransfer.Export(r.Context(), s.svc.Store(), usertransfer.ExportOptions{Filter: filter})
	if err != nil {
		return nil, err
	}
	return f, nil
}

// usersImport reads a transfer file (a whole JSON body; the UI reads the file client-side).
// The report says what landed: counts, problems, missing groups, created groups.
func (s *Server) usersImport(r *http.Request) (any, error) {
	var in struct {
		File          json.RawMessage `json:"file"`
		Mode          string          `json:"mode"`
		ReissueTokens bool            `json:"reissueTokens"`
		CreateGroups  bool            `json:"createGroups"`
		WithTraffic   *bool           `json:"withTraffic"`
		DryRun        bool            `json:"dryRun"`
	}
	if err := decodeImport(r, &in); err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(in.File)
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, badRequest(err.Error())
		}
		raw = []byte(text)
	}
	f, err := usertransfer.Unmarshal(raw)
	if err != nil {
		return nil, badRequest(err.Error())
	}
	withTraffic := in.WithTraffic == nil || *in.WithTraffic
	return s.runUsersImport(r, f, usertransfer.ImportOptions{
		Mode:          in.Mode,
		ReissueTokens: in.ReissueTokens,
		CreateGroups:  in.CreateGroups,
		WithTraffic:   withTraffic,
		DryRun:        in.DryRun,
		Actor:         "web",
	})
}

// usersImportRemnawave pulls users directly from a Remnawave panel over its API and imports them.
func (s *Server) usersImportRemnawave(r *http.Request) (any, error) {
	var in struct {
		URL           string `json:"url"`
		Token         string `json:"token"`
		Mode          string `json:"mode"`
		ReissueTokens bool   `json:"reissueTokens"`
		CreateGroups  *bool  `json:"createGroups"`
		WithTraffic   *bool  `json:"withTraffic"`
		DryRun        bool   `json:"dryRun"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	f, err := usertransfer.FetchRemnawave(r.Context(), usertransfer.RemnawavePanel{
		BaseURL: strings.TrimSpace(in.URL),
		Token:   strings.TrimSpace(in.Token),
	})
	if err != nil {
		return nil, badRequest(err.Error())
	}
	createGroups := in.CreateGroups == nil || *in.CreateGroups
	withTraffic := in.WithTraffic == nil || *in.WithTraffic
	return s.runUsersImport(r, f, usertransfer.ImportOptions{
		Mode:          in.Mode,
		ReissueTokens: in.ReissueTokens,
		CreateGroups:  createGroups,
		WithTraffic:   withTraffic,
		DryRun:        in.DryRun,
		Actor:         "web",
	})
}

func (s *Server) runUsersImport(r *http.Request, f *usertransfer.ExportFile, opt usertransfer.ImportOptions) (any, error) {
	im := usertransfer.NewImporter(s.svc.Store(), opt)
	im.NewTokenFn = service.NewSubToken
	im.LinkFn = func(u *store.User) (string, error) { return s.svc.SubscriptionURL(r.Context(), u) }
	rep, err := im.Import(r.Context(), f)
	if err != nil {
		return nil, err
	}
	if !opt.DryRun {
		s.svc.Invalidate()
		if s.svc.OnChange != nil {
			s.svc.OnChange()
		}
	}
	return map[string]any{
		"total":         f.Meta.Users,
		"created":       rep.Created,
		"updated":       rep.Updated,
		"skipped":       rep.Skipped,
		"renamed":       rep.Renamed,
		"failed":        rep.Failed,
		"problems":      rep.Problems,
		"missingGroups": rep.MissingGroups(),
		"createdGroups": rep.CreatedGroups(),
		"dryRun":        opt.DryRun,
	}, nil
}

// usersBulk applies a batch action to a list of user IDs.
func (s *Server) usersBulk(r *http.Request) (any, error) {
	var in struct {
		IDs         []int64 `json:"ids"`
		Action      string  `json:"action"` // extend, reset, enable, disable, addGroup, removeGroup, setGroups, applyTemplate, delete
		Months      int     `json:"months"`
		Days        int     `json:"days"`
		GroupID     int64   `json:"groupId"`
		GroupIDs    []int64 `json:"groupIds"`
		TemplateID  int64   `json:"templateId"`
		ApplyExpiry bool    `json:"applyExpiry"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Action == "applyTemplate" && in.TemplateID <= 0 {
		return nil, badRequest("укажите шаблон пользователя")
	}
	ctx, a := r.Context(), actor(r)
	done, failed := 0, 0
	for _, id := range in.IDs {
		var err error
		switch in.Action {
		case "extend":
			_, err = s.svc.ExtendUser(ctx, a, id, in.Months, in.Days)
		case "reset":
			_, err = s.svc.ResetUserTraffic(ctx, a, id)
		case "enable":
			_, err = s.svc.SetUserEnabled(ctx, a, id, true)
		case "disable":
			_, err = s.svc.SetUserEnabled(ctx, a, id, false)
		case "addGroup":
			cur, gerr := s.svc.UserGroupIDs(ctx, id)
			if gerr != nil {
				err = gerr
				break
			}
			if !slices.Contains(cur, in.GroupID) {
				cur = append(cur, in.GroupID)
			}
			_, err = s.svc.SetUserGroups(ctx, a, id, cur)
		case "removeGroup":
			cur, gerr := s.svc.UserGroupIDs(ctx, id)
			if gerr != nil {
				err = gerr
				break
			}
			next := make([]int64, 0, len(cur))
			for _, gid := range cur {
				if gid != in.GroupID {
					next = append(next, gid)
				}
			}
			_, err = s.svc.SetUserGroups(ctx, a, id, next)
		case "setGroups":
			_, err = s.svc.SetUserGroups(ctx, a, id, in.GroupIDs)
		case "applyTemplate":
			_, err = s.svc.ApplyUserTemplate(ctx, a, id, in.TemplateID, in.ApplyExpiry)
		case "delete":
			err = s.svc.DeleteUser(ctx, a, id)
		default:
			return nil, &httpError{http.StatusBadRequest, "unknown action"}
		}
		if err != nil {
			failed++
		} else {
			done++
		}
	}
	return map[string]any{"done": done, "failed": failed}, nil
}
