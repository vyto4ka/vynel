package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// CapIPLimit is the capability of agents that report who is online from where (OnlineIPs)
// and apply IPBlocks (docs/USER_GUIDE.md §6.1).
const CapIPLimit = "iplimit"

var errIPBlocksUnsupported = fmt.Errorf("the config has no %s outbound (the panel is older than this node)", xrayconf.IPBlockTag)

// onlineIPs reads who is connected now and from which addresses (nil when Xray is not up).
func (a *Agent) onlineIPs(ctx context.Context) *nodev1.OnlineIPs {
	a.mu.Lock()
	api := a.api
	running := a.proc.Running()
	a.mu.Unlock()
	if api == nil || !running {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	online, err := api.OnlineUsers(cctx)
	if err != nil {
		a.log.Debug("cannot read online users", "err", err)
		return nil
	}
	msg := &nodev1.OnlineIPs{}
	for _, o := range online {
		ips := append([]string(nil), o.IPList...)
		sort.Strings(ips)
		msg.Users = append(msg.Users, &nodev1.OnlineUser{Email: o.Email, Ips: int32(len(ips)), IpList: ips})
	}
	sort.Slice(msg.Users, func(i, j int) bool { return msg.Users[i].Email < msg.Users[j].Email })
	return msg
}

// onlineLoop reads who is online every OnlineInterval, outside the agent lock (with many users
// online it takes a while), and keeps the result for the panel, the stats and the firewall.
func (a *Agent) onlineLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.OnlineInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		msg := a.onlineIPs(ctx)
		a.mu.Lock()
		a.online, a.onlineAt = msg, time.Now()
		if msg != nil {
			var ips []string
			for _, u := range msg.Users {
				ips = append(ips, u.IpList...)
			}
			a.vpnIPs = ips
		}
		a.mu.Unlock()
	}
}

// SetIPBlocks takes the panel's full list of blocked addresses and applies it.
func (a *Agent) SetIPBlocks(ctx context.Context, blocks []*nodev1.IPBlock) {
	a.queueIPBlocks(blocks)
	a.routesMu.Lock()
	defer a.routesMu.Unlock()
	if err := a.applyBlocksLocked(ctx); err != nil {
		a.log.Error("cannot apply address blocks", "err", err)
	}
}

func (a *Agent) queueIPBlocks(blocks []*nodev1.IPBlock) {
	rules := blockRules(blocks)
	a.ipBlocks.Store(&rules)
	a.wakeIPBlocks()
}

func (a *Agent) wakeIPBlocks() {
	select {
	case a.ipWake <- struct{}{}:
	default:
	}
}

func (a *Agent) ipBlockLoop(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-a.ipWake:
		}
		a.routesMu.Lock()
		err := a.applyBlocksLocked(ctx)
		a.routesMu.Unlock()
		if err != nil && ctx.Err() == nil {
			a.log.Error("cannot apply address blocks", "err", err)
			if errors.Is(err, errIPBlocksUnsupported) {
				continue
			}
			// Retry the latest list without repeatedly rebuilding the failed replacement.
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
			a.wakeIPBlocks()
		}
	}
}

// blockRules are the routing rules of the blocks: a user's emails ("<id>", "<id>.…") from the
// listed addresses go to the blackhole.
//
// Accounts can share an IP and may connect before the next online report.
func blockRules(blocks []*nodev1.IPBlock) []any {
	blocked := map[int64][]string{}
	for _, b := range blocks {
		if len(b.Ips) == 0 {
			continue
		}
		blocked[b.UserId] = append(blocked[b.UserId], b.Ips...)
	}
	type rule struct {
		users, ips []string
	}
	byAddresses := map[string]*rule{}
	keys := make([]string, 0)
	for id, ips := range blocked {
		slices.Sort(ips)
		ips = slices.Compact(ips)
		key := strings.Join(ips, ",")
		r := byAddresses[key]
		if r == nil {
			r = &rule{ips: ips}
			byAddresses[key] = r
			keys = append(keys, key)
		}
		r.users = append(r.users, strconv.FormatInt(id, 10))
	}
	slices.Sort(keys)
	var rules []any
	for _, k := range keys {
		r := byAddresses[k]
		slices.Sort(r.users)
		rules = append(rules, map[string]any{
			// No tag is needed for full replacement. Xray checks each tag against all earlier rules.
			"user":   []string{"regexp:^(" + strings.Join(r.users, "|") + `)(\..*)?$`},
			"source": r.ips, "outboundTag": xrayconf.IPBlockTag,
		})
	}
	return rules
}

// applyBlocksLocked puts the block rules in front of the config's own routing rules in the
// running Xray. Rules added through the API can only go last, behind the config's catch-all
// rule, so the whole list is replaced: blocks first, then the config's rules as they are.
func (a *Agent) applyBlocksLocked(ctx context.Context) error {
	var rules []any
	if wanted := a.ipBlocks.Load(); wanted != nil {
		rules = *wanted
	}
	if !a.routesDirty && reflect.DeepEqual(rules, a.appliedBlocks) {
		return nil
	}
	st := a.routeState
	if st == nil || !a.proc.Running() {
		return nil // applied after the next start
	}
	var cfg map[string]any
	if err := json.Unmarshal(st.Config, &cfg); err != nil {
		return err
	}
	outbounds, _ := cfg["outbounds"].([]any)
	hasBlock := slices.ContainsFunc(outbounds, func(o any) bool {
		m, _ := o.(map[string]any)
		return m["tag"] == xrayconf.IPBlockTag
	})
	if !hasBlock && len(rules) > 0 {
		return errIPBlocksUnsupported
	}
	routing := map[string]any{}
	if r, ok := cfg["routing"].(map[string]any); ok {
		for k, v := range r {
			routing[k] = v
		}
	}
	own, _ := routing["rules"].([]any)
	routing["rules"] = append(slices.Clone(rules), own...)
	bin := a.cfg.Xray
	bin.AssetDir = a.geoDir(st)
	a.routesDirty = true
	if err := bin.SetRules(ctx, a.routeAddr, routing); err != nil {
		return err
	}
	a.appliedBlocks, a.routesDirty = rules, false
	return nil
}
