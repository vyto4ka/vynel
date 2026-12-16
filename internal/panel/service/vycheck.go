package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/vycheck"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

const (
	vycheckBatchSettingKey     = "vycheck.last_batch"
	vycheckReportSettingPrefix = "vycheck.report."
	vycheckWatchdogGrace       = 30 * time.Second
)

func vycheckReportKey(nodeID int64) string {
	return vycheckReportSettingPrefix + strconv.FormatInt(nodeID, 10)
}

type vycheckState struct {
	mu     sync.Mutex
	loaded bool
	batch  *vycheckBatch
}

type vycheckBatch struct {
	RunID      string                      `json:"runId"`
	Mode       string                      `json:"mode"`
	Family     string                      `json:"family"`
	Lang       string                      `json:"lang"`
	StartedAt  int64                       `json:"startedAt"`
	FinishedAt int64                       `json:"finishedAt,omitempty"`
	TimeoutSec int64                       `json:"timeoutSec"`
	Nodes      map[int64]*vycheckNodeState `json:"nodes"`
}

type vycheckNodeState struct {
	State          string          `json:"state"`
	Stage          string          `json:"stage,omitempty"`
	StartedAt      int64           `json:"startedAt,omitempty"`
	FinishedAt     int64           `json:"finishedAt,omitempty"`
	VycheckVersion string          `json:"vycheckVersion,omitempty"`
	Error          string          `json:"error,omitempty"`
	Report         json.RawMessage `json:"-"`
}

type persistedVycheckReport struct {
	RunID  string          `json:"runId"`
	Report json.RawMessage `json:"report"`
}

// VycheckStartInput defines parameters for starting a batch vycheck run across nodes.
type VycheckStartInput struct {
	Mode    string  `json:"mode"`
	Family  string  `json:"family"`
	Lang    string  `json:"lang"`
	NodeIDs []int64 `json:"nodeIds"`
}

// VycheckBatchView is the panel API snapshot of the current or last batch vycheck run.
type VycheckBatchView struct {
	RunID      string           `json:"runId"`
	Mode       string           `json:"mode"`
	Family     string           `json:"family"`
	Lang       string           `json:"lang"`
	Running    bool             `json:"running"`
	StartedAt  int64            `json:"startedAt,omitempty"`
	FinishedAt int64            `json:"finishedAt,omitempty"`
	TimeoutSec int64            `json:"timeoutSec"`
	Nodes      []VycheckNodeRow `json:"nodes"`
}

// VycheckNodeRow combines current node metadata with its status/report in the batch run.
type VycheckNodeRow struct {
	NodeID         int64           `json:"nodeId"`
	Code           string          `json:"code"`
	Name           string          `json:"name"`
	Flag           string          `json:"flag"`
	Country        string          `json:"country"`
	PrimaryIP      string          `json:"primaryIp,omitempty"`
	Local          bool            `json:"local"`
	Manual         bool            `json:"manual"`
	Enabled        bool            `json:"enabled"`
	Online         bool            `json:"online"`
	Supported      bool            `json:"supported"`
	Included       bool            `json:"included"`
	State          string          `json:"state,omitempty"`
	Stage          string          `json:"stage,omitempty"`
	StartedAt      int64           `json:"startedAt,omitempty"`
	FinishedAt     int64           `json:"finishedAt,omitempty"`
	VycheckVersion string          `json:"vycheckVersion,omitempty"`
	Error          string          `json:"error,omitempty"`
	Report         json.RawMessage `json:"report,omitempty"`
}

func (s *Service) ensureVycheckLoadedLocked(ctx context.Context) {
	if s.vycheck.loaded {
		return
	}
	s.vycheck.loaded = true
	raw, ok, err := store.GetSetting(ctx, s.st.DB, vycheckBatchSettingKey)
	if err != nil || !ok || raw == "" {
		return
	}
	var batch vycheckBatch
	if err := json.Unmarshal([]byte(raw), &batch); err != nil {
		return
	}
	if batch.Nodes == nil {
		batch.Nodes = map[int64]*vycheckNodeState{}
	}
	dirty := false
	now := s.now().Unix()
	for nodeID, ns := range batch.Nodes {
		if ns == nil {
			continue
		}
		// Any run left active across a panel restart cannot be recovered reliably.
		if vycheck.IsActive(ns.State) {
			ns.State = vycheck.StateError
			ns.FinishedAt = now
			ns.Error = "панель была перезапущена во время проверки"
			dirty = true
		}
		if rRaw, rok, rErr := store.GetSetting(ctx, s.st.DB, vycheckReportKey(nodeID)); rErr == nil && rok && rRaw != "" {
			var pr persistedVycheckReport
			if json.Unmarshal([]byte(rRaw), &pr) == nil && pr.RunID == batch.RunID && json.Valid(pr.Report) {
				ns.Report = pr.Report
			}
		}
	}
	if dirty && batch.FinishedAt == 0 {
		batch.FinishedAt = now
	}
	s.vycheck.batch = &batch
	if dirty {
		s.persistVycheckBatchLocked(context.WithoutCancel(ctx))
	}
}

func (s *Service) checkVycheckTimeoutsLocked(ctx context.Context) {
	b := s.vycheck.batch
	if b == nil {
		return
	}
	timeout := vycheck.TimeoutForMode(b.Mode)
	if b.TimeoutSec > 0 {
		timeout = time.Duration(b.TimeoutSec) * time.Second
	}
	deadlineSec := int64((timeout + vycheckWatchdogGrace).Seconds())
	now := s.now().Unix()
	changed := false
	anyActive := false
	for _, ns := range b.Nodes {
		if ns == nil {
			continue
		}
		if !vycheck.IsActive(ns.State) {
			continue
		}
		ref := ns.StartedAt
		if ref == 0 {
			ref = b.StartedAt
		}
		if ref > 0 && now-ref > deadlineSec {
			ns.State = vycheck.StateError
			ns.FinishedAt = now
			ns.Error = fmt.Sprintf("превышен таймаут проверки (%d мин)", int(timeout/time.Minute))
			changed = true
		} else {
			anyActive = true
		}
	}
	if !anyActive && b.FinishedAt == 0 && len(b.Nodes) > 0 {
		b.FinishedAt = now
		changed = true
	}
	if changed {
		s.persistVycheckBatchLocked(context.WithoutCancel(ctx))
	}
}

func (s *Service) persistVycheckBatchLocked(ctx context.Context) {
	if s.vycheck.batch == nil {
		return
	}
	raw, err := json.Marshal(s.vycheck.batch)
	if err != nil {
		return
	}
	_ = store.SetSetting(ctx, s.st.DB, vycheckBatchSettingKey, string(raw))
}

func (s *Service) persistVycheckReport(ctx context.Context, nodeID int64, runID string, report json.RawMessage) {
	if len(report) == 0 {
		return
	}
	raw, err := json.Marshal(persistedVycheckReport{RunID: runID, Report: report})
	if err != nil {
		return
	}
	_ = store.SetSetting(ctx, s.st.DB, vycheckReportKey(nodeID), string(raw))
}

func (s *Service) isBatchRunningLocked() bool {
	if s.vycheck.batch == nil {
		return false
	}
	for _, ns := range s.vycheck.batch.Nodes {
		if ns != nil && vycheck.IsActive(ns.State) {
			return true
		}
	}
	return false
}

// VycheckState returns the current or last batch vycheck run merged with the live node list.
func (s *Service) VycheckState(ctx context.Context) (*VycheckBatchView, error) {
	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	addrs, err := store.ListAddresses(ctx, s.st.DB, 0)
	if err != nil {
		return nil, err
	}
	primaryByNode := make(map[int64]string, len(nodes))
	for _, a := range addrs {
		if a.IsPrimary {
			primaryByNode[a.NodeID] = a.IP
		} else if _, ok := primaryByNode[a.NodeID]; !ok {
			primaryByNode[a.NodeID] = a.IP
		}
	}

	s.vycheck.mu.Lock()
	defer s.vycheck.mu.Unlock()
	s.ensureVycheckLoadedLocked(ctx)
	s.checkVycheckTimeoutsLocked(ctx)

	return s.buildVycheckViewLocked(nodes, primaryByNode), nil
}

func (s *Service) buildVycheckViewLocked(nodes []*store.Node, primaryByNode map[int64]string) *VycheckBatchView {
	view := &VycheckBatchView{
		Mode:       vycheck.ModeMin,
		Family:     vycheck.FamilyBoth,
		Lang:       "ru",
		TimeoutSec: int64(vycheck.TimeoutForMode(vycheck.ModeMin).Seconds()),
		Nodes:      make([]VycheckNodeRow, 0, len(nodes)),
	}
	b := s.vycheck.batch
	if b != nil {
		view.RunID = b.RunID
		view.Mode = b.Mode
		view.Family = b.Family
		view.Lang = b.Lang
		view.Running = s.isBatchRunningLocked()
		view.StartedAt = b.StartedAt
		view.FinishedAt = b.FinishedAt
		view.TimeoutSec = b.TimeoutSec
		if view.TimeoutSec <= 0 {
			view.TimeoutSec = int64(vycheck.TimeoutForMode(b.Mode).Seconds())
		}
	}

	for _, n := range nodes {
		connected := s.NodeConnected != nil && s.NodeConnected(n.ID)
		online := connected || n.Local
		supported := n.Local || n.Can(vycheck.CapVycheck)
		ip := primaryByNode[n.ID]
		if ip == "" && len(n.PeerIPs) > 0 {
			ip = n.PeerIPs[0]
		}
		row := VycheckNodeRow{
			NodeID:    n.ID,
			Code:      n.Code,
			Name:      n.Name,
			Flag:      xrayconf.CountryFlag(n.Country),
			Country:   n.Country,
			PrimaryIP: ip,
			Local:     n.Local,
			Manual:    n.Manual,
			Enabled:   n.Enabled,
			Online:    online,
			Supported: supported,
		}
		if b != nil {
			if ns := b.Nodes[n.ID]; ns != nil {
				row.Included = true
				row.State = ns.State
				row.Stage = ns.Stage
				row.StartedAt = ns.StartedAt
				row.FinishedAt = ns.FinishedAt
				row.VycheckVersion = ns.VycheckVersion
				row.Error = ns.Error
				if len(ns.Report) > 0 {
					row.Report = append(json.RawMessage(nil), ns.Report...)
				}
			}
		}
		view.Nodes = append(view.Nodes, row)
	}
	return view
}

// StartVycheck starts a one-shot vycheck batch run on the selected nodes (or all enabled nodes).
func (s *Service) StartVycheck(ctx context.Context, actor Actor, in VycheckStartInput) (*VycheckBatchView, error) {
	var randBuf [8]byte
	_, _ = rand.Read(randBuf[:])
	runID := hex.EncodeToString(randBuf[:])

	normReq, err := vycheck.NormalizeRequest(vycheck.Request{
		RunID:  runID,
		Mode:   in.Mode,
		Lang:   in.Lang,
		Family: in.Family,
	})
	if err != nil {
		return nil, invalid("%s", err.Error())
	}

	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, invalid("нет добавленных нод для проверки")
	}

	selected := make(map[int64]bool, len(nodes))
	if len(in.NodeIDs) > 0 {
		for _, id := range in.NodeIDs {
			selected[id] = true
		}
	} else {
		for _, n := range nodes {
			if n.Enabled {
				selected[n.ID] = true
			}
		}
		if len(selected) == 0 {
			for _, n := range nodes {
				selected[n.ID] = true
			}
		}
	}

	var targets []*store.Node
	for _, n := range nodes {
		if selected[n.ID] {
			targets = append(targets, n)
		}
	}
	if len(targets) == 0 {
		return nil, invalid("не выбрано ни одной ноды для проверки")
	}

	addrs, err := store.ListAddresses(ctx, s.st.DB, 0)
	if err != nil {
		return nil, err
	}
	primaryByNode := make(map[int64]string, len(nodes))
	for _, a := range addrs {
		if a.IsPrimary {
			primaryByNode[a.NodeID] = a.IP
		} else if _, ok := primaryByNode[a.NodeID]; !ok {
			primaryByNode[a.NodeID] = a.IP
		}
	}

	now := s.now().Unix()
	timeout := vycheck.TimeoutForMode(normReq.Mode)
	batch := &vycheckBatch{
		RunID:      runID,
		Mode:       normReq.Mode,
		Family:     normReq.Family,
		Lang:       normReq.Lang,
		StartedAt:  now,
		TimeoutSec: int64(timeout.Seconds()),
		Nodes:      make(map[int64]*vycheckNodeState, len(targets)),
	}

	type dispatchJob struct {
		node     *store.Node
		useLocal bool
		req      vycheck.Request
	}
	var jobs []dispatchJob

	s.vycheck.mu.Lock()
	s.ensureVycheckLoadedLocked(ctx)
	s.checkVycheckTimeoutsLocked(ctx)
	if s.isBatchRunningLocked() {
		s.vycheck.mu.Unlock()
		return nil, invalid("общая проверка уже выполняется")
	}

	for _, n := range targets {
		connected := s.NodeConnected != nil && s.NodeConnected(n.ID)
		reqForNode := normReq
		reqForNode.ExpectCountry = strings.ToUpper(strings.TrimSpace(n.Country))
		reqForNode, _ = vycheck.NormalizeRequest(reqForNode)

		switch {
		case connected && n.Can(vycheck.CapVycheck) && s.NodeVycheckStart != nil:
			batch.Nodes[n.ID] = &vycheckNodeState{
				State:     vycheck.StateQueued,
				StartedAt: now,
			}
			jobs = append(jobs, dispatchJob{node: n, useLocal: false, req: reqForNode})
		case n.Local:
			batch.Nodes[n.ID] = &vycheckNodeState{
				State:     vycheck.StateQueued,
				StartedAt: now,
			}
			jobs = append(jobs, dispatchJob{node: n, useLocal: true, req: reqForNode})
		case !connected:
			batch.Nodes[n.ID] = &vycheckNodeState{
				State:      vycheck.StateOffline,
				StartedAt:  now,
				FinishedAt: now,
			}
		default:
			batch.Nodes[n.ID] = &vycheckNodeState{
				State:      vycheck.StateUnsupported,
				StartedAt:  now,
				FinishedAt: now,
			}
		}
	}

	if len(jobs) == 0 {
		batch.FinishedAt = now
	}
	s.vycheck.batch = batch
	s.persistVycheckBatchLocked(context.WithoutCancel(ctx))
	view := s.buildVycheckViewLocked(nodes, primaryByNode)
	s.vycheck.mu.Unlock()

	_ = s.mutate(ctx, change{
		actor:  actor,
		action: "vycheck.start",
		entity: "node",
		diff: map[string]any{
			"runId":  runID,
			"mode":   normReq.Mode,
			"family": normReq.Family,
			"nodes":  len(targets),
		},
	}, func(store.DBTX) error { return nil })

	bgCtx := context.WithoutCancel(ctx)
	for _, job := range jobs {
		go func(j dispatchJob) {
			if j.useLocal {
				runner := s.localVycheckRunner()
				err := runner.Start(j.req, func(st vycheck.Status) {
					s.RecordVycheckStatus(bgCtx, j.node.ID, &st)
				})
				if err != nil {
					s.RecordVycheckStatus(bgCtx, j.node.ID, &vycheck.Status{
						RunID:      j.req.RunID,
						State:      vycheck.StateError,
						StartedAt:  now,
						FinishedAt: s.now().Unix(),
						Error:      err.Error(),
					})
				}
				return
			}
			cctx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
			defer cancel()
			if err := s.NodeVycheckStart(cctx, j.node.ID, j.req); err != nil {
				s.RecordVycheckStatus(bgCtx, j.node.ID, &vycheck.Status{
					RunID:      j.req.RunID,
					State:      vycheck.StateError,
					StartedAt:  now,
					FinishedAt: s.now().Unix(),
					Error:      err.Error(),
				})
			}
		}(job)
	}

	return view, nil
}

// CancelVycheck cancels all currently active node checks in the active batch.
func (s *Service) CancelVycheck(ctx context.Context, actor Actor) (*VycheckBatchView, error) {
	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	addrs, err := store.ListAddresses(ctx, s.st.DB, 0)
	if err != nil {
		return nil, err
	}
	primaryByNode := make(map[int64]string, len(nodes))
	for _, a := range addrs {
		if a.IsPrimary {
			primaryByNode[a.NodeID] = a.IP
		} else if _, ok := primaryByNode[a.NodeID]; !ok {
			primaryByNode[a.NodeID] = a.IP
		}
	}
	nodeByID := make(map[int64]*store.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	var runID string
	var remoteIDs []int64
	cancelLocal := false

	s.vycheck.mu.Lock()
	s.ensureVycheckLoadedLocked(ctx)
	b := s.vycheck.batch
	now := s.now().Unix()
	if b != nil {
		runID = b.RunID
		for nodeID, ns := range b.Nodes {
			if ns == nil || !vycheck.IsActive(ns.State) {
				continue
			}
			ns.State = vycheck.StateCanceled
			ns.FinishedAt = now
			ns.Error = ""
			if n := nodeByID[nodeID]; n != nil && n.Local {
				cancelLocal = true
			}
			remoteIDs = append(remoteIDs, nodeID)
		}
		if b.FinishedAt == 0 {
			b.FinishedAt = now
		}
		s.persistVycheckBatchLocked(context.WithoutCancel(ctx))
	}
	view := s.buildVycheckViewLocked(nodes, primaryByNode)
	s.vycheck.mu.Unlock()

	if cancelLocal && s.LocalVycheck != nil {
		s.LocalVycheck.Cancel(runID)
	}
	if len(remoteIDs) > 0 && s.NodeVycheckCancel != nil {
		bgCtx := context.WithoutCancel(ctx)
		for _, id := range remoteIDs {
			go func(nodeID int64) {
				cctx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
				defer cancel()
				_ = s.NodeVycheckCancel(cctx, nodeID, runID)
			}(id)
		}
	}

	if runID != "" {
		_ = s.mutate(ctx, change{
			actor:  actor,
			action: "vycheck.cancel",
			entity: "node",
			diff:   map[string]any{"runId": runID},
		}, func(store.DBTX) error { return nil })
	}

	return view, nil
}

// RecordVycheckStatus applies a live or final vycheck update reported by a node agent (or local runner).
func (s *Service) RecordVycheckStatus(ctx context.Context, nodeID int64, st *vycheck.Status) {
	if st == nil || st.RunID == "" {
		return
	}
	var report json.RawMessage
	if len(st.Report) > 0 && len(st.Report) <= vycheck.MaxReportBytes && json.Valid(st.Report) {
		report = append(json.RawMessage(nil), st.Report...)
	}

	var persistBatch bool
	var persistReport bool
	var runID string

	s.vycheck.mu.Lock()
	s.ensureVycheckLoadedLocked(ctx)
	b := s.vycheck.batch
	if b == nil || b.RunID != st.RunID {
		s.vycheck.mu.Unlock()
		return
	}
	ns := b.Nodes[nodeID]
	if ns == nil {
		s.vycheck.mu.Unlock()
		return
	}
	// Do not overwrite a final canceled/done state with a stale late-arriving progress message.
	if !vycheck.IsActive(ns.State) && vycheck.IsActive(st.State) {
		s.vycheck.mu.Unlock()
		return
	}
	ns.State = st.State
	ns.Stage = st.Stage
	if st.StartedAt > 0 {
		ns.StartedAt = st.StartedAt
	}
	if st.FinishedAt > 0 {
		ns.FinishedAt = st.FinishedAt
	}
	if st.VycheckVersion != "" {
		ns.VycheckVersion = st.VycheckVersion
	}
	ns.Error = st.Error
	if len(report) > 0 {
		ns.Report = report
		persistReport = true
		runID = b.RunID
	}
	if !vycheck.IsActive(st.State) {
		if ns.FinishedAt == 0 {
			ns.FinishedAt = s.now().Unix()
		}
		if !s.isBatchRunningLocked() && b.FinishedAt == 0 {
			b.FinishedAt = s.now().Unix()
		}
		persistBatch = true
	}
	if persistBatch {
		s.persistVycheckBatchLocked(context.WithoutCancel(ctx))
	}
	s.vycheck.mu.Unlock()

	if persistReport {
		s.persistVycheckReport(context.WithoutCancel(ctx), nodeID, runID, report)
	}
}

func (s *Service) localVycheckRunner() *vycheck.Runner {
	s.vycheck.mu.Lock()
	defer s.vycheck.mu.Unlock()
	if s.LocalVycheck == nil {
		s.LocalVycheck = vycheck.NewRunner()
	}
	return s.LocalVycheck
}
