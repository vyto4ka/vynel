package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/caddyconf"
	"github.com/vyto4ka/vynel/internal/nginxconf"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// DefaultXrayAPIPort is the Xray API port on nodes (127.0.0.1 only).
const DefaultXrayAPIPort = 10085

// DesiredInbound describes one inbound in the desired state.
type DesiredInbound struct {
	Tag      string `json:"tag"`
	Protocol string `json:"protocol"`
	Flow     string `json:"flow,omitempty"`
}

// DesiredState is what a node should run (docs/ARCHITECTURE.md §6.2 "desired state").
// Config holds the structure without clients; users are listed separately so that user
// changes become hot API operations while structural changes restart Xray.
type DesiredState struct {
	NodeID    int64
	Config    []byte
	Caddy     []byte // Caddy JSON config for agents without nginx; nil = Caddy not needed
	Nginx     string // nginx config for agents with the "nginx" capability; "" = no web server
	Inbounds  []DesiredInbound
	Users     map[string][]xrayconf.Client // by inbound tag, sorted by email
	GeoAssets []DesiredGeoAsset            // panel-managed .dat files required by this node
	OpenPorts []string                     // extra nftables ports from RuleOpenPort ("5000/udp")
	Hash      string
	Problems  []string // inbounds skipped because they failed to render
}

// UserEmail is the stable Xray "email" of a user: its id. Stats are keyed by it.
func UserEmail(userID int64) string { return strconv.FormatInt(userID, 10) }

// InboundEmail is a user's Xray email on one of its inbounds: the id with the inbound, so the
// traffic of each profile is told apart (the «Аналитика» page).
func InboundEmail(userID, nodeInboundID int64) string {
	return UserEmail(userID) + ".i" + strconv.FormatInt(nodeInboundID, 10)
}

// EmailRef is where an Xray email's traffic went: "i<inbound>", "c<cascade>" or "" (a plain id).
func EmailRef(email string) string {
	_, ref, _ := strings.Cut(email, ".")
	return ref
}

func (s *Service) nodeXrayAPIAddr(ctx context.Context, code string) (string, error) {
	defaultPort := strconv.Itoa(DefaultXrayAPIPort)
	port, err := s.nodeSetting(ctx, SettingXrayAPIPort, code, defaultPort)
	port = firstNonEmpty(strings.TrimSpace(port), defaultPort)
	return "127.0.0.1:" + port, err
}

// DesiredStates computes the desired state of every node in one pass.
func (s *Service) DesiredStates(ctx context.Context) (map[int64]*DesiredState, error) {
	return s.desiredStates(ctx, nil)
}

// LiveDesiredStates opens the upstreams needed by the local node's proxy before publishing it.
func (s *Service) LiveDesiredStates(ctx context.Context) (map[int64]*DesiredState, error) {
	if !s.ProxyOnLocalNode {
		return s.DesiredStates(ctx)
	}
	ctx, err := s.liveProxyContext(ctx)
	if err != nil {
		return nil, err
	}
	return s.DesiredStates(ctx)
}

// desiredStates is DesiredStates with the base config replaced by baseJSON for every node (nil =
// the stored ones): what nodes would get if the edited base config were saved.
func (s *Service) desiredStates(ctx context.Context, baseJSON *string) (map[int64]*DesiredState, error) {
	return s.desiredStatesWithOverrides(ctx, baseJSON, nil)
}

// desiredStatesWithOverrides computes desired states with an optional global base override or
// per-node base config overrides (nodeID -> raw JSON).
func (s *Service) desiredStatesWithOverrides(ctx context.Context, baseJSON *string, nodeOverrides map[int64]string) (map[int64]*DesiredState, error) {
	if err := s.syncTemplates(ctx); err != nil {
		return nil, err
	}
	q := s.st.DB
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	inbounds, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return nil, err
	}
	nodeConfigs, err := store.ListNodeConfigs(ctx, q)
	if err != nil {
		return nil, err
	}
	cfgByNode := make(map[int64]*store.NodeXrayConfig, len(nodeConfigs))
	for _, nc := range nodeConfigs {
		cfgByNode[nc.NodeID] = nc
	}
	allAddrs, err := store.ListAddresses(ctx, q, 0)
	if err != nil {
		return nil, err
	}
	addrsByNode := make(map[int64][]*store.Address, len(nodes))
	for _, a := range allAddrs {
		addrsByNode[a.NodeID] = append(addrsByNode[a.NodeID], a)
	}
	nisByNode := make(map[int64][]*store.NodeInbound, len(nodes))
	for _, ni := range inbounds {
		nisByNode[ni.NodeID] = append(nisByNode[ni.NodeID], ni)
	}

	rules, err := store.ListAccessRules(ctx, q, 0)
	if err != nil {
		return nil, err
	}
	members, err := store.ListActiveMembers(ctx, q)
	if err != nil {
		return nil, err
	}
	access := ResolveAccess(rules, inbounds)
	// inbound id -> set of users (dedup when a user is in several groups granting the same inbound)
	usersByInbound := map[int64]map[int64]string{}
	for _, m := range members {
		for niID := range access[m.GroupID] {
			set := usersByInbound[niID]
			if set == nil {
				set = map[int64]string{}
				usersByInbound[niID] = set
			}
			set[m.UserID] = m.UUID
		}
	}
	groupsOf := map[int64][]int64{}
	for _, m := range members {
		groupsOf[m.UserID] = append(groupsOf[m.UserID], m.GroupID)
	}
	byID := make(map[int64]*store.NodeInbound, len(inbounds))
	for _, ni := range inbounds {
		byID[ni.ID] = ni
	}
	nodeOn := make(map[int64]bool, len(nodes))
	for _, n := range nodes {
		nodeOn[n.ID] = n.Enabled
	}

	// Direct per-user node grants (kind = "node") and balancer member access (kind = "balancer").
	extraCascades := map[int64]map[int64]bool{}
	grants, err := store.ListGrants(ctx, q)
	if err != nil {
		return nil, err
	}
	balancers, err := store.ListBalancers(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(grants) > 0 || len(balancers) > 0 {
		activeUUIDs, err := store.ActiveUUIDs(ctx, q)
		if err != nil {
			return nil, err
		}
		now := s.now().Unix()
		for _, g := range grants {
			if g.Kind != store.GrantNode || g.UserID == nil {
				continue
			}
			if g.ExpireAt != nil && *g.ExpireAt <= now {
				continue
			}
			uuid, ok := activeUUIDs[*g.UserID]
			if !ok {
				continue
			}
			for _, ni := range nisByNode[g.RefID] {
				if !ni.Enabled {
					continue
				}
				set := usersByInbound[ni.ID]
				if set == nil {
					set = map[int64]string{}
					usersByInbound[ni.ID] = set
				}
				set[*g.UserID] = uuid
			}
		}
		if len(balancers) > 0 {
			cascades, err := store.ListCascades(ctx, q)
			if err != nil {
				return nil, err
			}
			allGrants := withAllGrants(grants, rules, byID, cascades, balancers, nil)
			users := make([]int64, 0, len(activeUUIDs))
			for u := range activeUUIDs {
				users = append(users, u)
			}
			sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
			has := userGrants(allGrants, users, groupsOf, now)
			type targets struct{ inbounds, cascades []int64 }
			balByID := make(map[int64]targets, len(balancers))
			for _, b := range balancers {
				inbounds, cascades := balancerTargets(b, byID, nodeOn)
				balByID[b.ID] = targets{inbounds, cascades}
			}
			for _, u := range users {
				uuid := activeUUIDs[u]
				for _, g := range has[u] {
					if g.Kind != store.GrantBalancer || !g.Active {
						continue
					}
					b := balByID[g.RefID]
					for _, id := range b.inbounds {
						set := usersByInbound[id]
						if set == nil {
							set = map[int64]string{}
							usersByInbound[id] = set
						}
						set[u] = uuid
					}
					for _, id := range b.cascades {
						set := extraCascades[id]
						if set == nil {
							set = map[int64]bool{}
							extraCascades[id] = set
						}
						set[u] = true
					}
				}
			}
		}
	}

	// Cascades: their users on entry inbounds, outbounds and rules on entry nodes, the entry
	// nodes' own users on exit inbounds.
	casc, err := s.planCascades(ctx, q, groupsOf, byID, nodeOn, extraCascades)
	if err != nil {
		return nil, err
	}
	wp, err := s.planWarp(ctx, q, nodes)
	if err != nil {
		return nil, err
	}

	out := make(map[int64]*DesiredState, len(nodes))
	for _, n := range nodes {
		ds := &DesiredState{NodeID: n.ID, Users: map[string][]xrayconf.Client{}, GeoAssets: wp.assets[n.ID]}
		apiAddr, err := s.nodeXrayAPIAddr(ctx, n.Code)
		if err != nil {
			return nil, err
		}

		var baseMap map[string]any
		var rendered []*xrayconf.RenderedInbound
		var activeRules []xrayconf.PortRule
		hasNodeConfig := cfgByNode[n.ID] != nil

		if hasNodeConfig {
			nc := cfgByNode[n.ID]
			var fallbackMap map[string]any
			if raw, ok := nodeOverrides[n.ID]; ok {
				if fallbackMap, err = xrayconf.ParseBase(raw); err != nil {
					return nil, fmt.Errorf("node %s: %w", n.Code, err)
				}
			} else if baseJSON != nil {
				if fallbackMap, err = xrayconf.ParseBase(*baseJSON); err != nil {
					return nil, fmt.Errorf("node %s: %w", n.Code, err)
				}
			} else {
				if fallbackMap, err = s.defaultBaseMap(ctx, q); err != nil {
					return nil, fmt.Errorf("node %s: %w", n.Code, err)
				}
			}

			addrs := addrsByNode[n.ID]
			addrByID := map[int64]string{}
			var primaryIP string
			for _, a := range addrs {
				addrByID[a.ID] = a.IP
				if primaryIP == "" && a.IsPrimary && a.OnInterface {
					primaryIP = a.IP
				}
			}
			if primaryIP == "" && len(addrs) > 0 {
				primaryIP = addrs[0].IP
			}
			niByTag := map[string]*store.NodeInbound{}
			bindings := map[string]xrayconf.InboundNodeBinding{}
			for _, ni := range nisByNode[n.ID] {
				niByTag[ni.Tag] = ni
				b := xrayconf.InboundNodeBinding{
					Enabled:      ni.Enabled,
					PortOverride: ni.PortOverride,
					Values:       ni.Values,
				}
				if ni.ListenAddressID != nil {
					b.ListenIP = addrByID[*ni.ListenAddressID]
				}
				if ni.EgressAddressID != nil {
					b.EgressIP = addrByID[*ni.EgressAddressID]
				}
				if ni.Host != nil {
					if f, ok := ni.Host["flow"]; ok && f != nil {
						fs := str(f)
						b.FlowOverride = &fs
					}
				}
				bindings[ni.Tag] = b
			}
			nctx := xrayconf.NodeContext{
				Code:     n.Code,
				Name:     n.Name,
				Country:  n.Country,
				Domain:   n.Domain,
				ListenIP: primaryIP,
			}
			compiled, cErr := xrayconf.RenderNodeDocument(nc.ConfigJSON, nc.Ports, fallbackMap, nctx, bindings)
			if cErr != nil {
				ds.Problems = append(ds.Problems, cErr.Error())
				baseMap = fallbackMap
			} else {
				baseMap = compiled.Base
				if raw, ok := nodeOverrides[n.ID]; ok {
					if ov, pErr := xrayconf.ParseBase(raw); pErr == nil {
						for k, v := range ov {
							baseMap[k] = v
						}
					}
				} else if baseJSON != nil {
					if ov, pErr := xrayconf.ParseBase(*baseJSON); pErr == nil {
						for k, v := range ov {
							baseMap[k] = v
						}
					}
				}
				if n.Enabled {
					rendered = compiled.Inbounds
					activeRules = compiled.Ports
					for _, r := range rendered {
						if !xrayconf.AcceptsClients(r.Protocol) {
							continue
						}
						ni := niByTag[r.Tag]
						if ni == nil {
							continue
						}
						clients := make([]xrayconf.Client, 0, len(usersByInbound[ni.ID])+len(casc.clients[ni.ID]))
						for uid, uuid := range usersByInbound[ni.ID] {
							clients = append(clients, xrayconf.Client{Email: InboundEmail(uid, ni.ID), ID: uuid})
						}
						clients = append(clients, casc.clients[ni.ID]...)
						sort.Slice(clients, func(i, j int) bool { return clients[i].Email < clients[j].Email })
						ds.Users[r.Tag] = clients
					}
				}
			}
		} else {
			var base *store.BaseConfig
			if raw, ok := nodeOverrides[n.ID]; ok {
				base = &store.BaseConfig{JSON: raw}
			} else if baseJSON != nil {
				base = &store.BaseConfig{JSON: *baseJSON}
			} else if base, err = store.GetBaseConfig(ctx, q, n.BaseConfigID); errors.Is(err, store.ErrNotFound) {
				base = &store.BaseConfig{JSON: xrayconf.DefaultBaseJSON}
			} else if err != nil {
				return nil, err
			}
			baseMap, err = xrayconf.ParseBase(base.JSON)
			if err != nil {
				return nil, fmt.Errorf("node %s: %w", n.Code, err)
			}
			if n.Enabled {
				for _, ni := range nisByNode[n.ID] {
					if !ni.Enabled {
						continue
					}
					r, err := s.renderNodeInbound(ctx, q, ni)
					if err != nil {
						ds.Problems = append(ds.Problems, fmt.Sprintf("%s: %v", ni.Tag, err))
						continue
					}
					rendered = append(rendered, r)
					clients := make([]xrayconf.Client, 0, len(usersByInbound[ni.ID])+len(casc.clients[ni.ID]))
					for uid, uuid := range usersByInbound[ni.ID] {
						clients = append(clients, xrayconf.Client{Email: InboundEmail(uid, ni.ID), ID: uuid})
					}
					clients = append(clients, casc.clients[ni.ID]...)
					sort.Slice(clients, func(i, j int) bool { return clients[i].Email < clients[j].Email })
					ds.Users[r.Tag] = clients
				}
			}
		}

		if baseMap == nil {
			baseMap = map[string]any{}
		}
		if !hasNonEmptyLog(baseMap) {
			logLevel, err := s.nodeSetting(ctx, SettingXrayLog, n.Code, DefaultXrayLog)
			if err != nil {
				return nil, err
			}
			baseMap["log"] = XrayLog(logLevel)
		}

		// The web server first: it changes Reality inbounds that front it or sit behind its SNI
		// router. Agents that can run nginx get nginx; older ones keep getting Caddy. A manual
		// node gets neither: its nginx and certificates are the admin's.
		var caddySpec caddyconf.Spec
		var nginxSpec nginxconf.Spec
		var problems []string
		useNginx := !n.Manual && NodeUsesNginx(n)
		useCaddy := !n.Manual && !useNginx
		prepareInbounds := func(inbounds []*xrayconf.RenderedInbound, rules []xrayconf.PortRule) ([]*xrayconf.RenderedInbound, error) {
			if !useNginx && !useCaddy {
				return inbounds, nil
			}
			// Sidecar setup rewrites listeners in place. Each retry starts with the original listeners.
			prepared := make([]*xrayconf.RenderedInbound, len(inbounds))
			for i, r := range inbounds {
				clone := *r
				clone.Inbound = deepCopyMap(r.Inbound)
				prepared[i] = &clone
			}
			var err error
			if useNginx {
				if hasNodeConfig {
					nginxSpec, problems, err = s.nginxSpecWithRules(ctx, n, prepared, rules)
				} else {
					nginxSpec, problems, err = s.nginxSpec(ctx, n, prepared)
				}
			} else {
				if hasNodeConfig {
					caddySpec, problems, err = s.caddySpecWithRules(ctx, n, prepared, rules)
				} else {
					caddySpec, problems, err = s.caddySpec(ctx, n, prepared)
				}
			}
			return prepared, err
		}
		prepared, err := prepareInbounds(rendered, activeRules)
		if err != nil {
			return nil, err
		}
		ds.Problems = append(ds.Problems, casc.problems[n.ID]...)
		ds.Problems = append(ds.Problems, wp.problems[n.ID]...)
		build := xrayconf.NodeConfig{Base: baseMap, Inbounds: prepared, APIAddr: apiAddr,
			Outbounds: casc.outbounds[n.ID], FrontRules: casc.rules[n.ID], Warp: wp.configs[n.ID]}
		cfg, err := xrayconf.BuildConfig(build)
		if err != nil && build.Warp != nil {
			warpOnly := xrayconf.NodeConfig{Base: baseMap, APIAddr: apiAddr, Warp: build.Warp}
			if _, warpErr := xrayconf.BuildConfig(warpOnly); warpErr != nil {
				warpOnly.Warp = nil
				if _, baseErr := xrayconf.BuildConfig(warpOnly); baseErr != nil {
					return nil, baseErr
				}
				ds.Problems = append(ds.Problems, "warp: "+strings.TrimPrefix(warpErr.Error(), "warp: "))
				build.Warp = nil
				cfg, err = xrayconf.BuildConfig(build)
			}
		}
		if err != nil {
			var kept []*xrayconf.RenderedInbound
			for _, r := range rendered {
				candidate := append(kept, r)
				build.Inbounds, err = prepareInbounds(candidate, rulesForInbounds(activeRules, candidate))
				if err != nil {
					return nil, err
				}
				next, buildErr := xrayconf.BuildConfig(build)
				if buildErr != nil {
					ds.Problems = append(ds.Problems, fmt.Sprintf("%s: %v", r.Tag, buildErr))
					continue
				}
				kept, cfg = candidate, next
			}
			activeRules = rulesForInbounds(activeRules, kept)
			build.Inbounds, err = prepareInbounds(kept, activeRules)
			if err != nil {
				return nil, err
			}
			if len(kept) == 0 {
				cfg, err = xrayconf.BuildConfig(build)
				if err != nil {
					return nil, err
				}
			}
			keptTags := make(map[string]bool, len(kept))
			for _, r := range kept {
				keptTags[r.Tag] = true
			}
			for tag := range ds.Users {
				if !keptTags[tag] {
					delete(ds.Users, tag)
				}
			}
			rendered = kept
		}
		for _, pr := range activeRules {
			if pr.Kind == xrayconf.RuleOpenPort && pr.Port > 0 {
				proto := strings.ToLower(strings.TrimSpace(pr.Proto))
				ds.OpenPorts = append(ds.OpenPorts, strconv.Itoa(pr.Port)+"/"+firstNonEmpty(proto, "tcp"))
			}
		}
		sort.Strings(ds.OpenPorts)
		for _, r := range rendered {
			if !hasNodeConfig || xrayconf.AcceptsClients(r.Protocol) {
				ds.Inbounds = append(ds.Inbounds, DesiredInbound{Tag: r.Tag, Protocol: r.Protocol, Flow: r.Flow})
			}
		}
		if ds.Config, err = json.Marshal(cfg); err != nil {
			return nil, err
		}
		ds.Problems = append(ds.Problems, problems...)
		if useNginx {
			if ds.Nginx, err = nginxconf.Build(nginxSpec); err != nil {
				ds.Problems = append(ds.Problems, "nginx: "+err.Error())
				ds.Nginx = ""
			}
		} else if useCaddy {
			if ds.Caddy, err = caddyconf.Build(caddySpec); err != nil {
				ds.Problems = append(ds.Problems, "caddy: "+err.Error())
				ds.Caddy = nil
			}
		}
		ds.Hash = hashState(ds)
		out[n.ID] = ds
	}
	return out, nil
}

func rulesForInbounds(rules []xrayconf.PortRule, inbounds []*xrayconf.RenderedInbound) []xrayconf.PortRule {
	if len(rules) == 0 {
		return nil
	}
	tags := make(map[string]bool, len(inbounds))
	for _, r := range inbounds {
		tags[r.Tag] = true
	}
	var kept []xrayconf.PortRule
	for _, rule := range rules {
		tag := strings.TrimSpace(rule.InboundTag)
		if tag == "" || tags[tag] {
			kept = append(kept, rule)
		}
	}
	return kept
}

// Xray log on nodes: the agent passes Xray's output to the journal (journalctl -u vynel-node).
const (
	SettingXrayLog = "node.xray_log" // none | warning | info | debug; per node: node.xray_log.CODE
	DefaultXrayLog = "warning"
)

// XrayLog is the "log" section for a level. Only debug adds the access log (one line per
// connection with the user's email): it is for troubleshooting, not for everyday use.
func XrayLog(level string) map[string]any {
	switch level {
	case "none", "warning", "info":
		return map[string]any{"loglevel": level, "access": "none", "dnsLog": false}
	case "debug":
		return map[string]any{"loglevel": "debug", "access": "", "dnsLog": false}
	}
	return map[string]any{"loglevel": DefaultXrayLog, "access": "none", "dnsLog": false}
}

// hasNonEmptyLog reports whether baseMap already carries an explicit non-empty "log" object.
func hasNonEmptyLog(baseMap map[string]any) bool {
	raw, ok := baseMap["log"]
	if !ok || raw == nil {
		return false
	}
	m, ok := raw.(map[string]any)
	return ok && len(m) > 0
}

// DesiredState computes one node's desired state.
func (s *Service) DesiredState(ctx context.Context, nodeID int64) (*DesiredState, error) {
	all, err := s.DesiredStates(ctx)
	if err != nil {
		return nil, err
	}
	ds, ok := all[nodeID]
	if !ok {
		return nil, ErrNotFound
	}
	return ds, nil
}

func hashState(ds *DesiredState) string {
	h := sha256.New()
	h.Write(ds.Config)
	h.Write([]byte("\x00caddy"))
	h.Write(ds.Caddy)
	if ds.Nginx != "" {
		h.Write([]byte("\x00nginx" + ds.Nginx))
	}
	if len(ds.GeoAssets) > 0 {
		h.Write([]byte("\x00geo"))
		for _, a := range ds.GeoAssets {
			h.Write([]byte("\x01" + a.Name + "\x02" + a.SHA256))
		}
	}
	if len(ds.OpenPorts) > 0 {
		h.Write([]byte("\x00ports"))
		for _, p := range ds.OpenPorts {
			h.Write([]byte("\x01" + p))
		}
	}
	// Xray's base config has no clients. Their flow is sent separately and a
	// binding can change it without changing either the config or the users.
	for _, in := range ds.Inbounds {
		fmt.Fprintf(h, "\x00inbound %q %q %q", in.Tag, in.Protocol, in.Flow)
	}
	tags := make([]string, 0, len(ds.Users))
	for t := range ds.Users {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	for _, t := range tags {
		h.Write([]byte("\x00" + t))
		for _, c := range ds.Users[t] {
			h.Write([]byte("\x01" + c.Email + "\x02" + c.ID))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// EnsureDefaults creates the default base config, group and user template on a fresh database,
// and performs the one-time lossless migration of legacy YAML profile inbounds to node_configs.
func (s *Service) EnsureDefaults(ctx context.Context) error {
	defer s.Invalidate()
	err := s.st.Tx(ctx, func(q store.DBTX) error {
		if _, err := store.GetBaseConfig(ctx, q, nil); errors.Is(err, store.ErrNotFound) {
			if err := store.UpsertBaseConfig(ctx, q, &store.BaseConfig{Name: "default", JSON: xrayconf.DefaultBaseJSON, IsDefault: true}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		groups, err := store.ListGroups(ctx, q)
		if err != nil {
			return err
		}
		var groupIDs []int64
		if len(groups) == 0 {
			g := &store.Group{Name: "Основная", Description: "Группа по умолчанию: всё, что есть на серверах"}
			if err := store.CreateGroup(ctx, q, g); err != nil {
				return err
			}
			if err := store.AddAccessRule(ctx, q, &store.AccessRule{GroupID: g.ID, Kind: store.AccessAll}); err != nil {
				return err
			}
			groupIDs = []int64{g.ID}
		}
		if err := adoptRetiredTemplates(ctx, q); err != nil {
			return err
		}
		if err := migrateKeqDroidRule(ctx, q); err != nil {
			return err
		}
		if err := migrateHappAndKeqwrtRules(ctx, q); err != nil {
			return err
		}
		if err := migrateKeqDroidMacOS(ctx, q); err != nil {
			return err
		}
		tpls, err := store.ListUserTemplates(ctx, q)
		if err != nil {
			return err
		}
		if len(tpls) == 0 {
			if err := store.CreateUserTemplate(ctx, q, &store.UserTemplate{
				Name: "Стандарт", IsDefault: true, ExpireMonths: 3, ResetStrategy: "month", ClientType: "auto", GroupIDs: groupIDs,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.MigrateLegacyToNodeConfigs(ctx)
}

// adoptRetiredTemplates stores a template that is no longer built in as a custom one when
// profiles still use it, so they keep rendering and it shows up (editable) in the panel.
func adoptRetiredTemplates(ctx context.Context, q store.DBTX) error {
	profiles, err := store.ListProfiles(ctx, q)
	if err != nil {
		return err
	}
	custom, err := store.ListProfileTemplates(ctx, q)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, t := range custom {
		have[t.ID] = true
	}
	for _, p := range profiles {
		if have[p.TemplateID] || xrayconf.IsBuiltin(p.TemplateID) {
			continue
		}
		if src, ok := xrayconf.RetiredTemplate(p.TemplateID); ok {
			if err := store.SaveProfileTemplate(ctx, q, p.TemplateID, src); err != nil {
				return err
			}
			have[p.TemplateID] = true
		}
	}
	return nil
}
