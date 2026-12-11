package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
)

// Client-side load balancer strategies (Xray-core routing.balancers.strategy.type).
const (
	BalancerLeastPing  = "leastPing"
	BalancerLeastLoad  = "leastLoad"
	BalancerRoundRobin = "roundRobin"
	BalancerRandom     = "random"

	DefaultBalancerProbeURL      = "https://connectivitycheck.gstatic.com/generate_204"
	DefaultBalancerProbeInterval = "20s"
	DefaultBalancerProbeSampling = 3
	DefaultBalancerProbeTimeout  = "5s"
)

// SubKey helpers build stable keys for global subscription ordering and draft overrides.
func SubKeyNodeInbound(id int64) string { return "node_inbound:" + strconv.FormatInt(id, 10) }
func SubKeyBalancer(id int64) string    { return "balancer:" + strconv.FormatInt(id, 10) }
func SubKeyCascade(id int64) string     { return "cascade:" + strconv.FormatInt(id, 10) }
func SubKeyExternal(id int64) string    { return "external:" + strconv.FormatInt(id, 10) }

// BalancerMemberHost is one resolved endpoint inside a client-side balancer Host.
type BalancerMemberHost struct {
	Host   Host
	Weight float64
}

// BalancerSpec carries client-core load balancer settings on a subscription Host.
type BalancerSpec struct {
	ID            int64
	Strategy      string // leastPing | leastLoad | roundRobin | random
	Expected      int
	ProbeURL      string
	ProbeInterval string
	ProbeSampling int
	Members       []BalancerMemberHost
}

// EffectiveProbeURL returns the configured health-check URL or the default.
func (b *BalancerSpec) EffectiveProbeURL() string {
	if b != nil && strings.TrimSpace(b.ProbeURL) != "" {
		return strings.TrimSpace(b.ProbeURL)
	}
	return DefaultBalancerProbeURL
}

// EffectiveProbeInterval returns the configured health-check interval or the default.
func (b *BalancerSpec) EffectiveProbeInterval() string {
	if b != nil && strings.TrimSpace(b.ProbeInterval) != "" {
		return strings.TrimSpace(b.ProbeInterval)
	}
	return DefaultBalancerProbeInterval
}

// EffectiveProbeSampling returns the configured burstObservatory sampling count or the default.
func (b *BalancerSpec) EffectiveProbeSampling() int {
	if b != nil && b.ProbeSampling > 0 {
		return b.ProbeSampling
	}
	return DefaultBalancerProbeSampling
}

// EffectiveExpected returns the configured leastLoad expected node count (>= 1).
func (b *BalancerSpec) EffectiveExpected() int {
	if b != nil && b.Expected > 0 {
		return b.Expected
	}
	return 1
}

// BalancerMemberInput selects one node inbound or cascade to include in a balancer.
type BalancerMemberInput struct {
	Kind   string  `json:"kind"` // node_inbound | cascade
	RefID  int64   `json:"refId"`
	Weight float64 `json:"weight"` // leastLoad cost multiplier; <=0 defaults to 1
}

// BalancerInput creates or edits a client-side balancer.
type BalancerInput struct {
	Name          string                `json:"name"`
	Remark        string                `json:"remark"`
	Strategy      string                `json:"strategy"` // leastPing | leastLoad | roundRobin | random
	Expected      int                   `json:"expected"`
	ProbeURL      string                `json:"probeUrl"`
	ProbeInterval string                `json:"probeInterval"`
	ProbeSampling int                   `json:"probeSampling"`
	Enabled       bool                  `json:"enabled"`
	Members       []BalancerMemberInput `json:"members"`
}

func (s *Service) checkBalancer(ctx context.Context, q store.DBTX, in *BalancerInput) ([]store.BalancerMember, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Remark = strings.TrimSpace(in.Remark)
	in.Strategy = strings.TrimSpace(in.Strategy)
	in.ProbeURL = strings.TrimSpace(in.ProbeURL)
	in.ProbeInterval = strings.TrimSpace(in.ProbeInterval)
	if in.Name == "" {
		return nil, invalid("укажите название балансировщика")
	}
	switch in.Strategy {
	case "":
		in.Strategy = BalancerLeastPing
	case BalancerLeastPing, BalancerLeastLoad, BalancerRoundRobin, BalancerRandom:
	default:
		return nil, invalid("неизвестный режим балансировки %q", in.Strategy)
	}
	if in.Expected <= 0 {
		in.Expected = 1
	}
	if in.Expected > 32 {
		return nil, invalid("«Активных серверов (expected)»: от 1 до 32")
	}
	if in.ProbeURL != "" {
		u, err := url.Parse(in.ProbeURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("«URL проверки»: укажите корректную ссылку http:// или https://")
		}
	}
	if in.ProbeInterval != "" {
		d, err := time.ParseDuration(in.ProbeInterval)
		if err != nil || d < 10*time.Second || d > time.Hour {
			return nil, invalid("«Интервал проверки»: укажите длительность от 10s до 1h, например 20s или 1m")
		}
	}
	if in.ProbeSampling < 0 || in.ProbeSampling > 20 {
		return nil, invalid("«Количество замеров»: от 1 до 20 (или 0 — по умолчанию)")
	}
	if len(in.Members) < 2 {
		return nil, invalid("выберите хотя бы 2 профиля для балансировки")
	}
	type mkey struct {
		kind string
		ref  int64
	}
	seen := map[mkey]bool{}
	members := make([]store.BalancerMember, 0, len(in.Members))
	for i, m := range in.Members {
		kind := strings.TrimSpace(m.Kind)
		if m.RefID <= 0 {
			return nil, invalid("участник %d: выберите сервер или каскад", i+1)
		}
		k := mkey{kind, m.RefID}
		if seen[k] {
			return nil, invalid("участник %d указан дважды", i+1)
		}
		seen[k] = true
		w := m.Weight
		if w <= 0 {
			w = 1
		}
		if w > 100 {
			return nil, invalid("участник %d: вес должен быть от 0.1 до 100", i+1)
		}
		switch kind {
		case "node_inbound":
			ni, err := store.GetNodeInbound(ctx, q, m.RefID)
			if err != nil {
				return nil, fmt.Errorf("inbound %d: %w", m.RefID, err)
			}
			r, err := s.renderNodeInbound(ctx, q, ni)
			if err != nil {
				return nil, invalid("инбаунд %s: %v", ni.Tag, err)
			}
			if r.Protocol != "vless" && r.Protocol != "hysteria" {
				return nil, invalid("инбаунд %s: протокол %s не поддерживается балансировщиком", ni.Tag, r.Protocol)
			}
			if nc, ncErr := store.GetNodeConfig(ctx, q, ni.NodeID); ncErr == nil {
				if _, hostErr := s.hostFromNodeConfig(ctx, q, ni, nc); hostErr != nil && strings.Contains(hostErr.Error(), "is internal") {
					return nil, invalid("инбаунд %s внутренний и не может участвовать в балансировщике", ni.Tag)
				}
			} else if !errors.Is(ncErr, store.ErrNotFound) {
				return nil, ncErr
			}
			id := ni.ID
			members = append(members, store.BalancerMember{NodeInboundID: &id, Sort: i, Weight: w})
		case "cascade":
			c, err := store.GetCascade(ctx, q, m.RefID)
			if err != nil {
				return nil, fmt.Errorf("cascade %d: %w", m.RefID, err)
			}
			id := c.ID
			members = append(members, store.BalancerMember{CascadeID: &id, Sort: i, Weight: w})
		default:
			return nil, invalid("участник %d: неизвестный тип %q", i+1, kind)
		}
	}
	return members, nil
}

// CreateBalancer adds a client-side balancer.
func (s *Service) CreateBalancer(ctx context.Context, actor Actor, in BalancerInput) (*store.Balancer, error) {
	b := &store.Balancer{}
	err := s.mutate(ctx, change{actor: actor, action: "balancer.create", entity: "balancer", entityID: idOf(&b.ID), event: EvInboundChanged, diff: in},
		func(q store.DBTX) error {
			members, err := s.checkBalancer(ctx, q, &in)
			if err != nil {
				return err
			}
			b.Name = in.Name
			b.Remark = in.Remark
			b.Strategy = in.Strategy
			b.Expected = in.Expected
			b.ProbeURL = in.ProbeURL
			b.ProbeInterval = in.ProbeInterval
			b.ProbeSampling = in.ProbeSampling
			b.Enabled = in.Enabled
			b.Members = members
			return store.CreateBalancer(ctx, q, b)
		})
	return b, err
}

// UpdateBalancer edits an existing client-side balancer.
func (s *Service) UpdateBalancer(ctx context.Context, actor Actor, id int64, in BalancerInput) (*store.Balancer, error) {
	var b *store.Balancer
	err := s.mutate(ctx, change{actor: actor, action: "balancer.update", entity: "balancer", entityID: func() int64 { return id }, event: EvInboundChanged, diff: in},
		func(q store.DBTX) error {
			var err error
			if b, err = store.GetBalancer(ctx, q, id); err != nil {
				return err
			}
			members, err := s.checkBalancer(ctx, q, &in)
			if err != nil {
				return err
			}
			b.Name = in.Name
			b.Remark = in.Remark
			b.Strategy = in.Strategy
			b.Expected = in.Expected
			b.ProbeURL = in.ProbeURL
			b.ProbeInterval = in.ProbeInterval
			b.ProbeSampling = in.ProbeSampling
			b.Enabled = in.Enabled
			b.Members = members
			return store.UpdateBalancer(ctx, q, b)
		})
	return b, err
}

// DeleteBalancer removes a client-side balancer and its grants.
func (s *Service) DeleteBalancer(ctx context.Context, actor Actor, id int64) error {
	return s.mutate(ctx, change{actor: actor, action: "balancer.delete", entity: "balancer", entityID: func() int64 { return id }, event: EvInboundChanged},
		func(q store.DBTX) error { return store.DeleteBalancer(ctx, q, id) })
}

// Balancers lists all configured client-side balancers.
func (s *Service) Balancers(ctx context.Context) ([]*store.Balancer, error) {
	return store.ListBalancers(ctx, s.st.DB)
}

// BalancerRemark returns a balancer's display name in client apps.
func BalancerRemark(b *store.Balancer) string {
	if b == nil {
		return ""
	}
	if strings.TrimSpace(b.Remark) != "" {
		return strings.TrimSpace(b.Remark)
	}
	return b.Name
}

// BalancerTitle is a balancer's display name in apps (wrapper for transports).
func (s *Service) BalancerTitle(_ context.Context, b *store.Balancer) string {
	return BalancerRemark(b)
}

// BalancerProblem explains why a balancer is degraded or excluded from subscriptions ("" = healthy).
func (s *Service) BalancerProblem(ctx context.Context, id int64) string {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return ""
	}
	if bs := snap.balancers[id]; bs != nil {
		return bs.problem
	}
	return ""
}
