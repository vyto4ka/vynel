package service

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// SettingSubServerOrder stores the global display order of subscription items as JSON []string
// of keys ("node_inbound:<id>", "balancer:<id>", "cascade:<id>", "external:<id>").
const SettingSubServerOrder = "sub.server_order"

// SubServerItem represents one configurable entry on the «Подписка → Серверы» tab.
type SubServerItem struct {
	Key           string `json:"key"`
	Kind          string `json:"kind"` // node_inbound | balancer | cascade | external
	RefID         int64  `json:"refId"`
	Label         string `json:"label"`
	DefaultRemark string `json:"defaultRemark"`
	Remark        string `json:"remark"`
	Hidden        bool   `json:"hidden"`
	Enabled       bool   `json:"enabled"`
	Protocol      string `json:"protocol,omitempty"`
	Network       string `json:"network,omitempty"`
	Count         int    `json:"count,omitempty"` // balancer members or external links
}

// SubServerEdit carries desired order, remark override, and visibility for one subscription item.
type SubServerEdit struct {
	Key           string `json:"key"`
	Remark        string `json:"remark"`
	DefaultRemark string `json:"defaultRemark,omitempty"`
	Hidden        bool   `json:"hidden"`
}

// SubServerOrder reads the saved global subscription item order.
func (s *Service) SubServerOrder(ctx context.Context) ([]string, error) {
	raw, err := s.Setting(ctx, SettingSubServerOrder, "")
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, err
	}
	var order []string
	if err := json.Unmarshal([]byte(raw), &order); err != nil {
		return nil, nil
	}
	return order, nil
}

// sortSubscriptionHosts orders hosts according to the saved global order, keeping unlisted items
// in their original relative order after the ordered ones.
func sortSubscriptionHosts(hosts []Host, order []string) []Host {
	if len(order) == 0 || len(hosts) <= 1 {
		return hosts
	}
	pos := make(map[string]int, len(order))
	for i, k := range order {
		if _, exists := pos[k]; !exists {
			pos[k] = i
		}
	}
	out := slices.Clone(hosts)
	sort.SliceStable(out, func(i, j int) bool {
		pi, oki := pos[out[i].SubKey]
		pj, okj := pos[out[j].SubKey]
		if oki && okj {
			return pi < pj
		}
		return oki
	})
	return out
}

func sortSubServerItems(items []SubServerItem, order []string) {
	if len(order) == 0 || len(items) <= 1 {
		return
	}
	pos := make(map[string]int, len(order))
	for i, k := range order {
		if _, exists := pos[k]; !exists {
			pos[k] = i
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		pi, oki := pos[items[i].Key]
		pj, okj := pos[items[j].Key]
		if oki && okj {
			return pi < pj
		}
		return oki
	})
}

func (s *Service) defaultNodeInboundRemark(ctx context.Context, ni *store.NodeInbound) (Host, string, error) {
	h, err := s.HostFor(ctx, ni)
	if err != nil {
		return Host{}, "", err
	}
	if ni.Host == nil {
		return h, h.Remark, nil
	}
	if _, hasCustom := ni.Host["remark"]; !hasCustom {
		return h, h.Remark, nil
	}
	cp := *ni
	cp.Host = copyMap(ni.Host)
	delete(cp.Host, "remark")
	base, err := s.HostFor(ctx, &cp)
	if err != nil {
		return h, h.Remark, nil
	}
	return h, base.Remark, nil
}

// SubServers returns all subscription items (node inbounds, balancers, cascades, external subs)
// in their current subscription order for editing names, visibility, and ordering.
func (s *Service) SubServers(ctx context.Context) ([]SubServerItem, error) {
	q := s.st.DB
	nodes, err := store.ListNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	nodeByID := make(map[int64]*store.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}
	inbounds, err := store.ListNodeInbounds(ctx, q, 0, 0)
	if err != nil {
		return nil, err
	}
	balancers, err := store.ListBalancers(ctx, q)
	if err != nil {
		return nil, err
	}
	cascades, err := store.ListCascades(ctx, q)
	if err != nil {
		return nil, err
	}
	externals, err := store.ListExternalSubs(ctx, q)
	if err != nil {
		return nil, err
	}
	order, err := s.SubServerOrder(ctx)
	if err != nil {
		return nil, err
	}

	items := make([]SubServerItem, 0, len(inbounds)+len(balancers)+len(cascades)+len(externals))
	for _, ni := range inbounds {
		n := nodeByID[ni.NodeID]
		if n == nil {
			continue
		}
		h, defRemark, hostErr := s.defaultNodeInboundRemark(ctx, ni)
		if hostErr != nil && strings.Contains(hostErr.Error(), "is internal") {
			continue
		}
		label := strings.TrimSpace(xrayconf.CountryFlag(n.Country)+" "+n.Name) + " · " + ni.Tag
		if defRemark == "" {
			defRemark = strings.TrimSpace(xrayconf.CountryFlag(n.Country) + " " + n.Name)
		}
		customRemark := ""
		hidden := false
		if ni.Host != nil {
			customRemark = str(ni.Host["remark"])
			hidden = ni.Host["hidden"] == true
		}
		items = append(items, SubServerItem{
			Key:           SubKeyNodeInbound(ni.ID),
			Kind:          "node_inbound",
			RefID:         ni.ID,
			Label:         label,
			DefaultRemark: defRemark,
			Remark:        customRemark,
			Hidden:        hidden,
			Enabled:       ni.Enabled && n.Enabled,
			Protocol:      h.Protocol,
			Network:       h.Network,
		})
	}
	for _, b := range balancers {
		items = append(items, SubServerItem{
			Key:           SubKeyBalancer(b.ID),
			Kind:          "balancer",
			RefID:         b.ID,
			Label:         b.Name,
			DefaultRemark: b.Name,
			Remark:        b.Remark,
			Enabled:       b.Enabled,
			Protocol:      "balancer",
			Network:       b.Strategy,
			Count:         len(b.Members),
		})
	}
	for _, c := range cascades {
		auto := s.CascadeRemark(ctx, q, &store.Cascade{EntryInboundID: c.EntryInboundID, ExitInboundID: c.ExitInboundID})
		items = append(items, SubServerItem{
			Key:           SubKeyCascade(c.ID),
			Kind:          "cascade",
			RefID:         c.ID,
			Label:         c.Name,
			DefaultRemark: auto,
			Remark:        c.Remark,
			Enabled:       c.Enabled,
			Protocol:      "cascade",
		})
	}
	for _, e := range externals {
		items = append(items, SubServerItem{
			Key:           SubKeyExternal(e.ID),
			Kind:          "external",
			RefID:         e.ID,
			Label:         e.Name,
			DefaultRemark: e.Name,
			Enabled:       e.Enabled,
			Protocol:      "external",
			Count:         len(ParseLinks(e.Links)),
		})
	}
	sortSubServerItems(items, order)
	return items, nil
}

func parseSubServerKey(key string) (kind string, id int64, ok bool) {
	k, raw, found := strings.Cut(strings.TrimSpace(key), ":")
	if !found {
		return "", 0, false
	}
	switch k {
	case "node_inbound", "balancer", "cascade", "external":
	default:
		return "", 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return k, n, true
}

// CheckSubServers validates a submitted subscription server list.
func CheckSubServers(items []SubServerEdit) error {
	seen := map[string]bool{}
	for i := range items {
		k := strings.TrimSpace(items[i].Key)
		if _, _, ok := parseSubServerKey(k); !ok {
			return invalid("строка %d: неверный идентификатор сервера %q", i+1, k)
		}
		if seen[k] {
			return invalid("строка %d: сервер %q указан дважды", i+1, k)
		}
		seen[k] = true
		items[i].Key = k
		items[i].Remark = strings.TrimSpace(items[i].Remark)
		if len([]rune(items[i].Remark)) > 120 {
			return invalid("строка %d: название слишком длинное (максимум 120 символов)", i+1)
		}
	}
	return nil
}

// SetSubServers saves the subscription server order and any changed remark/visibility overrides.
// Passing nil resets the saved order to default without removing custom server names.
func (s *Service) SetSubServers(ctx context.Context, actor Actor, items []SubServerEdit) error {
	if items == nil {
		return s.SetSetting(ctx, actor, SettingSubServerOrder, "")
	}
	if err := CheckSubServers(items); err != nil {
		return err
	}
	order := make([]string, 0, len(items))
	for _, it := range items {
		order = append(order, it.Key)
	}
	curOrder, err := s.SubServerOrder(ctx)
	if err != nil {
		return err
	}
	if !slices.Equal(curOrder, order) {
		b, _ := json.Marshal(order)
		if err := s.SetSetting(ctx, actor, SettingSubServerOrder, string(b)); err != nil {
			return err
		}
	}
	q := s.st.DB
	for _, it := range items {
		kind, id, ok := parseSubServerKey(it.Key)
		if !ok {
			continue
		}
		switch kind {
		case "node_inbound":
			ni, err := store.GetNodeInbound(ctx, q, id)
			if err != nil {
				continue
			}
			curRemark := ""
			curHidden := false
			if ni.Host != nil {
				curRemark = str(ni.Host["remark"])
				curHidden = ni.Host["hidden"] == true
			}
			patch := map[string]any{}
			if curRemark != it.Remark {
				if it.Remark == "" {
					patch["remark"] = nil
				} else {
					patch["remark"] = it.Remark
				}
			}
			if curHidden != it.Hidden {
				if !it.Hidden {
					patch["hidden"] = nil
				} else {
					patch["hidden"] = true
				}
			}
			if len(patch) > 0 {
				if err := s.SetHostOverride(ctx, actor, id, patch); err != nil {
					return err
				}
			}
		case "balancer":
			b, err := store.GetBalancer(ctx, q, id)
			if err != nil || b.Remark == it.Remark {
				continue
			}
			if err := s.mutate(ctx, change{actor: actor, action: "balancer.update", entity: "balancer", entityID: func() int64 { return id }, event: EvInboundChanged, diff: map[string]string{"remark": it.Remark}},
				func(tx store.DBTX) error { return store.UpdateBalancerRemark(ctx, tx, id, it.Remark) }); err != nil {
				return err
			}
		case "cascade":
			c, err := store.GetCascade(ctx, q, id)
			if err != nil || c.Remark == it.Remark {
				continue
			}
			if err := s.mutate(ctx, change{actor: actor, action: "cascade.update", entity: "cascade", entityID: func() int64 { return id }, event: EvInboundChanged, diff: map[string]string{"remark": it.Remark}},
				func(tx store.DBTX) error { return store.UpdateCascadeRemark(ctx, tx, id, it.Remark) }); err != nil {
				return err
			}
		}
	}
	return nil
}

// ApplySubServerDraft applies unsaved «Серверы» tab edits (order, remarks, visibility) to a
// host slice for live preview in «Проверка». Member hosts inside balancers keep Hidden=false.
func ApplySubServerDraft(hosts []Host, draft []SubServerEdit) []Host {
	if len(draft) == 0 || len(hosts) == 0 {
		return hosts
	}
	byKey := make(map[string]SubServerEdit, len(draft))
	order := make([]string, 0, len(draft))
	for _, it := range draft {
		k := strings.TrimSpace(it.Key)
		if k == "" {
			continue
		}
		byKey[k] = it
		order = append(order, k)
	}
	out := slices.Clone(hosts)
	for i := range out {
		e, ok := byKey[out[i].SubKey]
		if !ok {
			continue
		}
		kind, _, _ := parseSubServerKey(e.Key)
		if kind == "node_inbound" {
			out[i].Hidden = e.Hidden
		}
		if kind != "external" {
			if r := strings.TrimSpace(e.Remark); r != "" {
				out[i].Remark = r
			} else if d := strings.TrimSpace(e.DefaultRemark); d != "" {
				out[i].Remark = d
			}
		}
	}
	return sortSubscriptionHosts(out, order)
}
