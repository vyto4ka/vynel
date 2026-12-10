package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/vyto4ka/vynel/internal/node/inventory"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

const (
	// startupOutageGrace avoids logging false outages while nodes are reconnecting right after a panel restart.
	startupOutageGrace = 45 * time.Second
	// minRetroactiveOutageSec is the shortest agent-reported disconnect recorded retroactively when the panel missed the drop.
	minRetroactiveOutageSec = 10
	// maxAvailabilityEvents caps the incident list returned to the UI.
	maxAvailabilityEvents = 200
)

// AvailabilityRanges defines the periods and timeline buckets for the node availability dashboard.
var AvailabilityRanges = map[string]StatsRange{
	"24h": {"24h", 24 * time.Hour, 3600},
	"7d":  {"7d", 7 * 24 * time.Hour, 86400},
	"30d": {"30d", 30 * 24 * time.Hour, 86400},
	"90d": {"90d", 90 * 24 * time.Hour, 86400},
}

// RecordNodeDisconnect opens an ongoing outage for a watched node when its live stream ends.
func (s *Service) RecordNodeDisconnect(ctx context.Context, nodeID int64) error {
	n, err := store.GetNode(ctx, s.st.DB, nodeID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !n.Enabled || (!n.Local && n.CertSerial == "") {
		return nil
	}
	_, created, err := store.OpenNodeOutage(ctx, s.st.DB, nodeID, s.now().Unix())
	if err != nil {
		return err
	}
	if created {
		s.notify(Notice{Kind: "node-state"})
	}
	return nil
}

// RecordNodeReconnect closes an ongoing outage (or records a missed disconnect retroactively)
// and classifies it as either a network outage (agent stayed alive while disconnected from panel)
// or a full outage (agent/server restarted or no alive-during-outage confirmation was reported).
// Must be called BEFORE SaveNodeInventory overwrites the previously cached instanceId.
func (s *Service) RecordNodeReconnect(ctx context.Context, nodeID int64, info *inventory.AgentRuntimeInfo) error {
	n, err := store.GetNode(ctx, s.st.DB, nodeID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	var prevInstanceID string
	if raw, ok, err := store.GetSetting(ctx, s.st.DB, nodeInventoryKey(nodeID)); err == nil && ok && raw != "" {
		var prevSnap inventory.Snapshot
		if json.Unmarshal([]byte(raw), &prevSnap) == nil && prevSnap.Agent != nil {
			prevInstanceID = prevSnap.Agent.InstanceID
		}
	}

	instanceChanged := prevInstanceID != "" && info != nil && info.InstanceID != "" && info.InstanceID != prevInstanceID
	kind := store.OutageFull
	if info != nil && info.AliveDuringOutage && (info.PanelLostSec > 0 || info.PanelLostAt > 0) && !instanceChanged {
		kind = store.OutageNetwork
	}

	var agentLostAt, agentUptime *int64
	if info != nil {
		if info.PanelLostAt > 0 {
			v := info.PanelLostAt
			agentLostAt = &v
		}
		if info.UptimeSec > 0 {
			v := info.UptimeSec
			agentUptime = &v
		}
	}

	now := s.now().Unix()
	open, err := store.GetOpenNodeOutage(ctx, s.st.DB, nodeID)
	if err == nil {
		ended := now
		if ended < open.StartedAt {
			ended = open.StartedAt
		}
		if _, err := store.CloseAllOpenNodeOutages(ctx, s.st.DB, nodeID, ended, kind, agentLostAt, agentUptime); err != nil {
			return err
		}
		s.notify(Notice{Kind: "node-state"})
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	// No open outage in DB: handle a silent/half-open drop where the new stream replaced the old one
	// before panel keepalive closed it.
	watched := n.Enabled && (n.Local || n.CertSerial != "")
	pastGrace := s.now().Sub(s.startedAt) >= startupOutageGrace
	if watched && pastGrace {
		var startedAt int64
		var retroKind string
		switch {
		case kind == store.OutageNetwork && info != nil && info.PanelLostSec >= minRetroactiveOutageSec:
			startedAt = now - info.PanelLostSec
			if info.PanelLostAt > 0 && info.PanelLostAt <= now && now-info.PanelLostAt < 7*86400 {
				startedAt = info.PanelLostAt
			}
			retroKind = store.OutageNetwork
		case instanceChanged && n.LastSeenAt != nil && now-*n.LastSeenAt >= minRetroactiveOutageSec && now-*n.LastSeenAt < 7*86400:
			startedAt = *n.LastSeenAt
			retroKind = store.OutageFull
		}
		if retroKind != "" {
			if latest, lerr := store.LatestNodeOutage(ctx, s.st.DB, nodeID); lerr == nil && latest.EndedAt != nil && *latest.EndedAt > startedAt {
				startedAt = *latest.EndedAt
			}
			if now-startedAt >= minRetroactiveOutageSec {
				ended := now
				if err := store.InsertClosedNodeOutage(ctx, s.st.DB, &store.NodeOutage{
					NodeID:      nodeID,
					StartedAt:   startedAt,
					EndedAt:     &ended,
					Kind:        retroKind,
					AgentLostAt: agentLostAt,
					AgentUptime: agentUptime,
				}); err != nil {
					return err
				}
			}
		}
	}

	s.notify(Notice{Kind: "node-state"})
	return nil
}

// LatestNodeOutage returns the most recent outage recorded for nodeID, or ErrNotFound.
func (s *Service) LatestNodeOutage(ctx context.Context, nodeID int64) (*store.NodeOutage, error) {
	return store.LatestNodeOutage(ctx, s.st.DB, nodeID)
}

// reconcileOfflineNodes opens outages for watched nodes that have been offline since startup
// (after the startup grace period) without an open outage row yet.
func (s *Service) reconcileOfflineNodes(ctx context.Context) error {
	if s.NodeConnected == nil || s.now().Sub(s.startedAt) < startupOutageGrace {
		return nil
	}
	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return err
	}
	now := s.now().Unix()
	panelStart := s.startedAt.Unix()
	for _, n := range nodes {
		if !n.Enabled || (!n.Local && n.CertSerial == "") {
			continue
		}
		if s.NodeConnected(n.ID) {
			continue
		}
		if _, err := store.GetOpenNodeOutage(ctx, s.st.DB, n.ID); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		startedAt := now
		if n.LastSeenAt != nil && *n.LastSeenAt >= panelStart && *n.LastSeenAt <= now {
			startedAt = *n.LastSeenAt
		}
		if _, _, err := store.OpenNodeOutage(ctx, s.st.DB, n.ID, startedAt); err != nil {
			return err
		}
	}
	return nil
}

// AvailabilityReport aggregates outage and uptime statistics across nodes for a time period.
type AvailabilityReport struct {
	Range    string               `json:"range"`
	Bucket   int64                `json:"bucket"`
	From     int64                `json:"from"`
	To       int64                `json:"to"`
	Summary  AvailabilitySummary  `json:"summary"`
	Timeline []AvailabilityBucket `json:"timeline"`
	Nodes    []NodeAvailability   `json:"nodes"`
	Events   []AvailabilityEvent  `json:"events"`
}

// AvailabilitySummary holds overall outage counts, downtime totals and fleet uptime.
type AvailabilitySummary struct {
	UptimePct             float64 `json:"uptimePct"`
	TotalOutages          int     `json:"totalOutages"`
	NetworkOutages        int     `json:"networkOutages"`
	FullOutages           int     `json:"fullOutages"`
	OngoingOutages        int     `json:"ongoingOutages"`
	TotalDowntimeSec      int64   `json:"totalDowntimeSec"`
	NetworkDowntimeSec    int64   `json:"networkDowntimeSec"`
	FullDowntimeSec       int64   `json:"fullDowntimeSec"`
	OngoingDowntimeSec    int64   `json:"ongoingDowntimeSec"`
	AvgDurationSec        int64   `json:"avgDurationSec"`
	MaxDurationSec        int64   `json:"maxDurationSec"`
	AffectedNodes         int     `json:"affectedNodes"`
	WatchedNodes          int     `json:"watchedNodes"`
	WatchedDowntimeSec    int64   `json:"watchedDowntimeSec"`
	WatchedOngoingOutages int     `json:"watchedOngoingOutages"`
}

// AvailabilityBucket is one time bucket on the outages timeline chart.
type AvailabilityBucket struct {
	T           int64 `json:"t"`
	Network     int   `json:"network"`
	Full        int   `json:"full"`
	Ongoing     int   `json:"ongoing"`
	DowntimeSec int64 `json:"downtimeSec"`
}

// NodeAvailability summarizes outages and uptime for a single node.
type NodeAvailability struct {
	ID                 int64   `json:"id"`
	Code               string  `json:"code"`
	Name               string  `json:"name"`
	Flag               string  `json:"flag"`
	Enabled            bool    `json:"enabled"`
	Online             bool    `json:"online"`
	UptimePct          float64 `json:"uptimePct"`
	TotalOutages       int     `json:"totalOutages"`
	NetworkOutages     int     `json:"networkOutages"`
	FullOutages        int     `json:"fullOutages"`
	Ongoing            bool    `json:"ongoing"`
	OngoingSince       *int64  `json:"ongoingSince,omitempty"`
	TotalDowntimeSec   int64   `json:"totalDowntimeSec"`
	NetworkDowntimeSec int64   `json:"networkDowntimeSec"`
	FullDowntimeSec    int64   `json:"fullDowntimeSec"`
	AvgDurationSec     int64   `json:"avgDurationSec"`
	MaxDurationSec     int64   `json:"maxDurationSec"`
	LastOutageAt       *int64  `json:"lastOutageAt,omitempty"`
	LastOutageKind     string  `json:"lastOutageKind,omitempty"`
}

// AvailabilityEvent is one outage episode shown in the incident log.
type AvailabilityEvent struct {
	ID          int64  `json:"id"`
	NodeID      int64  `json:"nodeId"`
	NodeCode    string `json:"nodeCode"`
	NodeName    string `json:"nodeName"`
	NodeFlag    string `json:"nodeFlag"`
	StartedAt   int64  `json:"startedAt"`
	EndedAt     *int64 `json:"endedAt"`
	DurationSec int64  `json:"durationSec"`
	Kind        string `json:"kind"` // network | full | unknown
	Ongoing     bool   `json:"ongoing"`
	AgentLostAt *int64 `json:"agentLostAt,omitempty"`
	AgentUptime *int64 `json:"agentUptime,omitempty"`
}

// ServerAvailability computes fleet and per-node outage statistics for key (24h, 7d, 30d, 90d).
// When nodeID > 0, the report is scoped to that node only.
func (s *Service) ServerAvailability(ctx context.Context, key string, nodeID int64) (*AvailabilityReport, error) {
	rg, ok := AvailabilityRanges[key]
	if !ok {
		return nil, invalid("unknown period %q (24h, 7d, 30d, 90d)", key)
	}
	now := s.now().Unix()
	toGrid := now - now%rg.Bucket + rg.Bucket
	fromGrid := toGrid - int64(rg.Span/time.Second)

	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	if nodeID > 0 {
		var filtered []*store.Node
		for _, n := range nodes {
			if n.ID == nodeID {
				filtered = append(filtered, n)
				break
			}
		}
		if len(filtered) == 0 {
			return nil, ErrNotFound
		}
		nodes = filtered
	}

	outages, err := store.ListNodeOutages(ctx, s.st.DB, fromGrid, now+1, nodeID)
	if err != nil {
		return nil, err
	}

	bucketCount := int((toGrid - fromGrid) / rg.Bucket)
	timeline := make([]AvailabilityBucket, bucketCount)
	for i := range timeline {
		timeline[i].T = fromGrid + int64(i)*rg.Bucket
	}

	nodeMap := make(map[int64]*store.Node, len(nodes))
	nodeIdx := make(map[int64]int, len(nodes))
	nodeStats := make([]NodeAvailability, len(nodes))
	nodeSpans := make([]int64, len(nodes))
	nodeEpDurSum := make([]int64, len(nodes))

	for i, n := range nodes {
		nodeMap[n.ID] = n
		nodeIdx[n.ID] = i
		online := false
		if s.NodeConnected != nil {
			online = s.NodeConnected(n.ID)
		} else if n.LastSeenAt != nil && now-*n.LastSeenAt < 90 {
			online = true
		}
		nodeStats[i] = NodeAvailability{
			ID:        n.ID,
			Code:      n.Code,
			Name:      n.Name,
			Flag:      xrayconf.CountryFlag(n.Country),
			Enabled:   n.Enabled,
			Online:    online,
			UptimePct: 100,
		}
		monStart := fromGrid
		if n.CreatedAt > monStart && n.CreatedAt < now {
			monStart = n.CreatedAt
		}
		span := now - monStart
		if span < 1 {
			span = 1
		}
		nodeSpans[i] = span
	}

	var sum AvailabilitySummary
	var sumEpDur int64
	events := make([]AvailabilityEvent, 0, min(len(outages), maxAvailabilityEvents))

	for _, o := range outages {
		n, exists := nodeMap[o.NodeID]
		if !exists {
			continue
		}
		idx := nodeIdx[o.NodeID]
		ns := &nodeStats[idx]

		ongoing := o.EndedAt == nil
		end := now
		if o.EndedAt != nil {
			end = *o.EndedAt
		}
		if end < o.StartedAt {
			end = o.StartedAt
		}
		epDur := end - o.StartedAt

		monStart := fromGrid
		if n.CreatedAt > monStart && n.CreatedAt < now {
			monStart = n.CreatedAt
		}
		cs := max(o.StartedAt, monStart)
		ce := min(end, now)
		clipped := max(int64(0), ce-cs)

		ns.TotalOutages++
		ns.TotalDowntimeSec += clipped
		nodeEpDurSum[idx] += epDur
		if epDur > ns.MaxDurationSec {
			ns.MaxDurationSec = epDur
		}
		if ns.LastOutageAt == nil {
			v := o.StartedAt
			ns.LastOutageAt = &v
			ns.LastOutageKind = o.Kind
		}

		sum.TotalOutages++
		sum.TotalDowntimeSec += clipped
		sumEpDur += epDur
		if epDur > sum.MaxDurationSec {
			sum.MaxDurationSec = epDur
		}

		switch {
		case ongoing:
			ns.Ongoing = true
			v := o.StartedAt
			ns.OngoingSince = &v
			sum.OngoingOutages++
			sum.OngoingDowntimeSec += clipped
		case o.Kind == store.OutageNetwork:
			ns.NetworkOutages++
			ns.NetworkDowntimeSec += clipped
			sum.NetworkOutages++
			sum.NetworkDowntimeSec += clipped
		default:
			ns.FullOutages++
			ns.FullDowntimeSec += clipped
			sum.FullOutages++
			sum.FullDowntimeSec += clipped
		}

		// Timeline bucket counts (anchor incident start clamped into window).
		startBucket := int((max(o.StartedAt, fromGrid) - fromGrid) / rg.Bucket)
		if startBucket >= 0 && startBucket < len(timeline) {
			switch {
			case ongoing:
				timeline[startBucket].Ongoing++
			case o.Kind == store.OutageNetwork:
				timeline[startBucket].Network++
			default:
				timeline[startBucket].Full++
			}
		}

		// Distribute clipped downtime across overlapping timeline buckets.
		if clipped > 0 && len(timeline) > 0 {
			b0 := max(0, int((cs-fromGrid)/rg.Bucket))
			b1 := min(len(timeline)-1, int((ce-1-fromGrid)/rg.Bucket))
			for bi := b0; bi <= b1; bi++ {
				bs := timeline[bi].T
				be := bs + rg.Bucket
				ov := min(ce, be) - max(cs, bs)
				if ov > 0 {
					timeline[bi].DowntimeSec += ov
				}
			}
		}

		if len(events) < maxAvailabilityEvents {
			events = append(events, AvailabilityEvent{
				ID:          o.ID,
				NodeID:      o.NodeID,
				NodeCode:    n.Code,
				NodeName:    n.Name,
				NodeFlag:    xrayconf.CountryFlag(n.Country),
				StartedAt:   o.StartedAt,
				EndedAt:     o.EndedAt,
				DurationSec: epDur,
				Kind:        o.Kind,
				Ongoing:     ongoing,
				AgentLostAt: o.AgentLostAt,
				AgentUptime: o.AgentUptime,
			})
		}
	}

	var totalMonSpan int64
	for i := range nodeStats {
		ns := &nodeStats[i]
		n := nodes[i]
		if ns.TotalOutages > 0 {
			sum.AffectedNodes++
			ns.AvgDurationSec = nodeEpDurSum[i] / int64(ns.TotalOutages)
		}
		down := min(ns.TotalDowntimeSec, nodeSpans[i])
		ns.UptimePct = round2(100 * float64(nodeSpans[i]-down) / float64(nodeSpans[i]))
		if n.Enabled && (n.Local || n.CertSerial != "") {
			sum.WatchedNodes++
			totalMonSpan += nodeSpans[i]
			sum.WatchedDowntimeSec += down
			if ns.Ongoing {
				sum.WatchedOngoingOutages++
			}
		}
	}

	if sum.TotalOutages > 0 {
		sum.AvgDurationSec = sumEpDur / int64(sum.TotalOutages)
	}
	if totalMonSpan > 0 {
		sum.UptimePct = round2(100 * float64(totalMonSpan-sum.WatchedDowntimeSec) / float64(totalMonSpan))
	} else {
		sum.UptimePct = 100
	}

	return &AvailabilityReport{
		Range:    rg.Key,
		Bucket:   rg.Bucket,
		From:     fromGrid,
		To:       toGrid,
		Summary:  sum,
		Timeline: timeline,
		Nodes:    nodeStats,
		Events:   events,
	}, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
