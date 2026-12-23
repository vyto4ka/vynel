package service

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// NodeAccessRuleRef describes an indirect access rule that covers a node.
type NodeAccessRuleRef struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

// NodeAccessGroup describes one group's access to a specific node.
type NodeAccessGroup struct {
	ID         int64               `json:"id"`
	Name       string              `json:"name"`
	UsersCount int                 `json:"usersCount"`
	Direct     bool                `json:"direct"`             // explicit AccessNode rule for this node
	ViaAll     bool                `json:"viaAll"`             // AccessAll or AccessEverything rule
	Excluded   bool                `json:"excluded,omitempty"` // explicit AccessNodeExclude rule for this node
	Inherited  []NodeAccessRuleRef `json:"inherited,omitempty"`
	HasAccess  bool                `json:"hasAccess"`
}

// NodeDirectUser is a direct personal grant (kind="node") attached to a node.
type NodeDirectUser struct {
	GrantID  int64  `json:"grantId"`
	UserID   int64  `json:"userId"`
	Username string `json:"username"`
	Status   string `json:"status"`
	ExpireAt *int64 `json:"expireAt"`
	Active   bool   `json:"active"`
}

// NodeAccessUser is an effective user who has access to the node (via groups or direct grant).
type NodeAccessUser struct {
	ID             int64               `json:"id"`
	Username       string              `json:"username"`
	Status         string              `json:"status"`
	OnlineAt       *int64              `json:"onlineAt"`
	Groups         []int64             `json:"groups"`         // accessing groups this user belongs to
	DirectGrantID  int64               `json:"directGrantId"`  // 0 if no direct grant
	DirectExpireAt *int64              `json:"directExpireAt"` // nil if permanent or no direct grant
	DirectActive   bool                `json:"directActive"`
	Via            []NodeAccessRuleRef `json:"via,omitempty"`
}

// NodeAccessView aggregates group access, direct user grants and effective users for a node.
type NodeAccessView struct {
	NodeID        int64             `json:"nodeId"`
	Groups        []NodeAccessGroup `json:"groups"`
	DirectUsers   []NodeDirectUser  `json:"directUsers"`
	Users         []NodeAccessUser  `json:"users"`
	TotalUsers    int               `json:"totalUsers"`
	FilteredUsers int               `json:"filteredUsers"`
	ActiveUsers   int               `json:"activeUsers"`
}

// NodeAccess returns who has access to nodeID (groups, direct user grants, and effective users).
func (s *Service) NodeAccess(ctx context.Context, nodeID int64, search string, limit, offset int) (*NodeAccessView, error) {
	q := s.st.DB
	if _, err := store.GetNode(ctx, q, nodeID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	nis, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
	if err != nil {
		return nil, err
	}
	groups, err := store.ListGroups(ctx, q)
	if err != nil {
		return nil, err
	}
	rules, err := store.ListAccessRules(ctx, q, 0)
	if err != nil {
		return nil, err
	}
	memberCounts, err := store.GroupMemberCounts(ctx, q)
	if err != nil {
		return nil, err
	}
	profiles, err := store.ListProfiles(ctx, q)
	if err != nil {
		return nil, err
	}
	cfgSummaries, err := s.NodeConfigSummaries(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := store.ListGrants(ctx, q)
	if err != nil {
		return nil, err
	}
	sources, err := s.nodeExtraAccess(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	now := s.now().Unix()
	extraUsers := map[int64][]NodeAccessRuleRef{}
	extraGroups := map[int64][]NodeAccessRuleRef{}
	for _, g := range grants {
		ref, ok := sources[grantKey{g.Kind, g.RefID}]
		if !ok || (g.ExpireAt != nil && *g.ExpireAt <= now) {
			continue
		}
		if g.UserID != nil {
			extraUsers[*g.UserID] = append(extraUsers[*g.UserID], ref)
		} else if g.GroupID != nil {
			extraGroups[*g.GroupID] = append(extraGroups[*g.GroupID], ref)
		}
	}

	profileName := make(map[int64]string, len(profiles))
	for _, p := range profiles {
		profileName[p.ID] = p.Name
	}
	niByID := make(map[int64]*store.NodeInbound, len(nis))
	nodeProfiles := map[int64]bool{}
	nodeTemplates := map[string]bool{}
	nodeTplInbounds := map[string]string{} // "tplID:tag" -> tag
	for _, ni := range nis {
		niByID[ni.ID] = ni
		if ni.ProfileID > 0 {
			nodeProfiles[ni.ProfileID] = true
		}
		if ni.TemplateID != "" {
			nodeTemplates[ni.TemplateID] = true
			tTag := ni.TemplateTag
			if tTag == "" {
				tTag = ni.Tag
			}
			nodeTplInbounds[ni.TemplateID+":"+tTag] = ni.Tag
			nodeTplInbounds[ni.TemplateID+":"+ni.Tag] = ni.Tag
		}
	}
	cs := cfgSummaries[nodeID]
	tplTitleByID := map[string]string{}
	if cs.TemplateID != "" {
		nodeTemplates[cs.TemplateID] = true
		if cs.TemplateTitle != "" {
			tplTitleByID[cs.TemplateID] = cs.TemplateTitle
		}
	}
	for i, id := range cs.TemplateIDs {
		nodeTemplates[id] = true
		if i < len(cs.TemplateTitles) && cs.TemplateTitles[i] != "" {
			tplTitleByID[id] = cs.TemplateTitles[i]
		}
	}

	rulesByGroup := map[int64][]*store.AccessRule{}
	for _, r := range rules {
		rulesByGroup[r.GroupID] = append(rulesByGroup[r.GroupID], r)
	}

	accessGroupSet := map[int64]bool{}
	var accessGroupIDs []int64
	groupViews := make([]NodeAccessGroup, 0, len(groups))

	for _, g := range groups {
		gv := NodeAccessGroup{
			ID:         g.ID,
			Name:       g.Name,
			UsersCount: memberCounts[g.ID],
		}
		seenInh := map[string]bool{}
		addInh := func(kind, label string) {
			k := kind + "|" + label
			if seenInh[k] {
				return
			}
			seenInh[k] = true
			gv.Inherited = append(gv.Inherited, NodeAccessRuleRef{Kind: kind, Label: label})
		}
		hasRuleInh := false
		for _, r := range rulesByGroup[g.ID] {
			switch r.Kind {
			case store.AccessAll, store.AccessEverything:
				gv.ViaAll = true
			case store.AccessNode:
				if r.RefID == nodeID {
					gv.Direct = true
				}
			case store.AccessNodeExclude:
				if r.RefID == nodeID {
					gv.Excluded = true
				}
			case store.AccessNodeInbound:
				if ni := niByID[r.RefID]; ni != nil {
					hasRuleInh = true
					addInh(store.AccessNodeInbound, ni.Tag)
				}
			case store.AccessProfile:
				if nodeProfiles[r.RefID] {
					hasRuleInh = true
					lbl := profileName[r.RefID]
					if lbl == "" {
						lbl = "profile"
					}
					addInh(store.AccessProfile, lbl)
				}
			case store.AccessXrayTemplate:
				if nodeTemplates[r.RefKey] {
					hasRuleInh = true
					lbl := r.RefKey
					if title := tplTitleByID[r.RefKey]; title != "" {
						lbl = title
					}
					addInh(store.AccessXrayTemplate, lbl)
				}
			case store.AccessTemplateInbound:
				if tag, ok := nodeTplInbounds[r.RefKey]; ok {
					hasRuleInh = true
					addInh(store.AccessTemplateInbound, tag)
				}
			}
		}
		for _, ref := range extraGroups[g.ID] {
			addInh(ref.Kind, ref.Label)
		}
		ruleAccess := gv.Direct || gv.ViaAll || hasRuleInh
		gv.HasAccess = (!gv.Excluded && ruleAccess) || len(extraGroups[g.ID]) > 0
		if gv.HasAccess {
			accessGroupSet[g.ID] = true
			accessGroupIDs = append(accessGroupIDs, g.ID)
		}
		groupViews = append(groupViews, gv)
	}

	directByUser := map[int64]*store.Grant{}
	var allNeededUIDs []int64
	seenUID := map[int64]bool{}
	addUID := func(uid int64) {
		if !seenUID[uid] {
			seenUID[uid] = true
			allNeededUIDs = append(allNeededUIDs, uid)
		}
	}

	for _, g := range grants {
		if g.Kind == store.GrantNode && g.RefID == nodeID && g.UserID != nil {
			directByUser[*g.UserID] = g
			addUID(*g.UserID)
		}
	}
	for uid := range extraUsers {
		addUID(uid)
	}

	groupUIDs, err := store.GroupMemberUserIDs(ctx, q, accessGroupIDs)
	if err != nil {
		return nil, err
	}
	groupUIDSet := make(map[int64]bool, len(groupUIDs))
	for _, uid := range groupUIDs {
		groupUIDSet[uid] = true
		addUID(uid)
	}

	users, err := store.ListUsersByIDs(ctx, q, allNeededUIDs)
	if err != nil {
		return nil, err
	}
	userByID := make(map[int64]*store.User, len(users))
	for _, u := range users {
		userByID[u.ID] = u
	}
	userGroups, err := store.UsersGroups(ctx, q, allNeededUIDs)
	if err != nil {
		return nil, err
	}

	directUsers := make([]NodeDirectUser, 0, len(directByUser))
	for uid, g := range directByUser {
		u := userByID[uid]
		if u == nil {
			continue
		}
		active := g.ExpireAt == nil || *g.ExpireAt > now
		directUsers = append(directUsers, NodeDirectUser{
			GrantID:  g.ID,
			UserID:   uid,
			Username: u.Username,
			Status:   u.Status,
			ExpireAt: g.ExpireAt,
			Active:   active,
		})
	}
	sort.Slice(directUsers, func(i, j int) bool {
		if directUsers[i].Active != directUsers[j].Active {
			return directUsers[i].Active
		}
		return strings.ToLower(directUsers[i].Username) < strings.ToLower(directUsers[j].Username)
	})

	effective := make([]NodeAccessUser, 0, len(users))
	activeUsers := 0
	for _, u := range users {
		g := directByUser[u.ID]
		directActive := g != nil && (g.ExpireAt == nil || *g.ExpireAt > now)
		var effGroups []int64
		if groupUIDSet[u.ID] {
			for _, gid := range userGroups[u.ID] {
				if accessGroupSet[gid] {
					effGroups = append(effGroups, gid)
				}
			}
		}
		via := slices.Clone(extraUsers[u.ID])
		for _, gid := range effGroups {
			for _, ref := range extraGroups[gid] {
				if !slices.Contains(via, ref) {
					via = append(via, ref)
				}
			}
		}
		if len(effGroups) == 0 && !directActive && len(via) == 0 {
			continue
		}
		if effGroups == nil {
			effGroups = []int64{}
		}
		if u.Status == store.StatusActive {
			activeUsers++
		}
		eu := NodeAccessUser{
			ID:       u.ID,
			Username: u.Username,
			Status:   u.Status,
			OnlineAt: u.OnlineAt,
			Groups:   effGroups,
			Via:      via,
		}
		if g != nil {
			eu.DirectGrantID = g.ID
			eu.DirectExpireAt = g.ExpireAt
			eu.DirectActive = directActive
		}
		effective = append(effective, eu)
	}

	onlineCutoff := now - int64(OnlineWindow/1e9)
	sort.Slice(effective, func(i, j int) bool {
		a, b := effective[i], effective[j]
		aOn := a.OnlineAt != nil && *a.OnlineAt >= onlineCutoff
		bOn := b.OnlineAt != nil && *b.OnlineAt >= onlineCutoff
		if aOn != bOn {
			return aOn
		}
		aAct := a.Status == store.StatusActive
		bAct := b.Status == store.StatusActive
		if aAct != bAct {
			return aAct
		}
		return strings.ToLower(a.Username) < strings.ToLower(b.Username)
	})

	totalUsers := len(effective)
	qLower := strings.ToLower(strings.TrimSpace(search))
	if qLower != "" {
		filtered := effective[:0]
		for _, u := range effective {
			if strings.Contains(strings.ToLower(u.Username), qLower) {
				filtered = append(filtered, u)
			}
		}
		effective = filtered
	}
	filteredUsers := len(effective)
	if offset >= len(effective) {
		effective = []NodeAccessUser{}
	} else {
		end := min(offset+limit, len(effective))
		effective = slices.Clone(effective[offset:end])
	}

	return &NodeAccessView{
		NodeID:        nodeID,
		Groups:        groupViews,
		DirectUsers:   directUsers,
		Users:         effective,
		TotalUsers:    totalUsers,
		FilteredUsers: filteredUsers,
		ActiveUsers:   activeUsers,
	}, nil
}

func (s *Service) nodeExtraAccess(ctx context.Context, nodeID int64) (map[grantKey]NodeAccessRuleRef, error) {
	q := s.st.DB
	cascades, err := store.ListCascades(ctx, q)
	if err != nil {
		return nil, err
	}
	balancers, err := store.ListBalancers(ctx, q)
	if err != nil || len(cascades)+len(balancers) == 0 {
		return nil, err
	}
	inbounds, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return nil, err
	}
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	nodeOn := make(map[int64]bool, len(nodes))
	for _, n := range nodes {
		nodeOn[n.ID] = n.Enabled
	}
	byID := make(map[int64]*store.NodeInbound, len(inbounds))
	for _, ni := range inbounds {
		byID[ni.ID] = ni
	}
	out := map[grantKey]NodeAccessRuleRef{}
	for _, c := range cascades {
		entry, exit := cascadeEnds(c, byID, nodeOn)
		if entry == nil || entry.NodeID != nodeID {
			continue
		}
		if _, err := s.HostFor(ctx, exit); err == nil {
			out[grantKey{store.GrantCascade, c.ID}] = NodeAccessRuleRef{Kind: store.GrantCascade, Label: c.Name}
		}
	}
	for _, b := range balancers {
		inboundIDs, cascadeIDs := balancerTargets(b, byID, nodeOn)
		if slices.ContainsFunc(inboundIDs, func(id int64) bool { return byID[id].NodeID == nodeID }) ||
			slices.ContainsFunc(cascadeIDs, func(id int64) bool { return out[grantKey{store.GrantCascade, id}].Kind != "" }) {
			out[grantKey{store.GrantBalancer, b.ID}] = NodeAccessRuleRef{Kind: store.GrantBalancer, Label: b.Name}
		}
	}
	return out, nil
}

// SetNodeGroupAccess enables or disables groupID's rule-based access to nodeID.
// When disabling a group that covers nodeID through a broad rule (all, all_everything,
// xray_template, template_inbound, profile), it adds a node_exclude rule instead of
// stripping the broad rule. When re-enabling, it removes node_exclude and only adds a
// direct node rule if no other rule already covers the node.
func (s *Service) SetNodeGroupAccess(ctx context.Context, actor Actor, nodeID, groupID int64, allow bool) error {
	return s.mutate(ctx, change{
		actor:    actor,
		action:   "group.node_access",
		entity:   "group",
		entityID: func() int64 { return groupID },
		event:    EvGroupChanged,
		diff:     map[string]any{"nodeId": nodeID, "allow": allow},
	}, func(q store.DBTX) error {
		if _, err := store.GetNode(ctx, q, nodeID); err != nil {
			return err
		}
		if _, err := store.GetGroup(ctx, q, groupID); err != nil {
			return err
		}
		rules, err := store.ListAccessRules(ctx, q, groupID)
		if err != nil {
			return err
		}
		nis, err := store.ListNodeInbounds(ctx, q, nodeID, 0)
		if err != nil {
			return err
		}
		niIDs := make(map[int64]bool, len(nis))
		nodeProfiles := map[int64]bool{}
		nodeTemplates := map[string]bool{}
		nodeTplInbounds := map[string]bool{}
		for _, ni := range nis {
			niIDs[ni.ID] = true
			if ni.ProfileID > 0 {
				nodeProfiles[ni.ProfileID] = true
			}
			if ni.TemplateID != "" {
				nodeTemplates[ni.TemplateID] = true
				tTag := ni.TemplateTag
				if tTag == "" {
					tTag = ni.Tag
				}
				nodeTplInbounds[ni.TemplateID+":"+tTag] = true
				nodeTplInbounds[ni.TemplateID+":"+ni.Tag] = true
			}
		}
		if nc, err := store.GetNodeConfig(ctx, q, nodeID); err == nil {
			storedTpls, err := store.ListXrayTemplates(ctx, q)
			if err != nil {
				return err
			}
			effective := allEffectiveXrayTemplates(storedTpls)
			tplMeta := xrayTemplateMetaMap(effective)
			resolvedTpls := resolveInboundTemplateIDs(effective, []*store.NodeXrayConfig{nc}, nis)
			tplIDs, _ := resolveNodeTemplateList(nc, nis, resolvedTpls, tplMeta)
			if nc.TemplateID != "" {
				nodeTemplates[nc.TemplateID] = true
			}
			for _, id := range tplIDs {
				nodeTemplates[id] = true
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}

		hasBroad := false
		hasDirectNode := false
		hasExclude := false
		var directInboundIDs []int64
		for _, r := range rules {
			switch r.Kind {
			case store.AccessAll, store.AccessEverything:
				hasBroad = true
			case store.AccessNode:
				if r.RefID == nodeID {
					hasDirectNode = true
				}
			case store.AccessNodeExclude:
				if r.RefID == nodeID {
					hasExclude = true
				}
			case store.AccessNodeInbound:
				if niIDs[r.RefID] {
					directInboundIDs = append(directInboundIDs, r.RefID)
				}
			case store.AccessProfile:
				if nodeProfiles[r.RefID] {
					hasBroad = true
				}
			case store.AccessXrayTemplate:
				if nodeTemplates[r.RefKey] {
					hasBroad = true
				}
			case store.AccessTemplateInbound:
				if nodeTplInbounds[r.RefKey] {
					hasBroad = true
				}
			}
		}

		if allow {
			if hasExclude {
				if err := store.RemoveAccessRule(ctx, q, groupID, store.AccessNodeExclude, nodeID); err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
			}
			if !hasBroad && !hasDirectNode && len(directInboundIDs) == 0 {
				return store.AddAccessRule(ctx, q, &store.AccessRule{
					GroupID: groupID,
					Kind:    store.AccessNode,
					RefID:   nodeID,
				})
			}
			return nil
		}

		if hasDirectNode {
			if err := store.RemoveAccessRule(ctx, q, groupID, store.AccessNode, nodeID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		for _, niID := range directInboundIDs {
			if err := store.RemoveAccessRule(ctx, q, groupID, store.AccessNodeInbound, niID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if hasBroad {
			return store.AddAccessRule(ctx, q, &store.AccessRule{
				GroupID: groupID,
				Kind:    store.AccessNodeExclude,
				RefID:   nodeID,
			})
		}
		return nil
	})
}
