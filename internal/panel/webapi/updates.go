package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyto4ka/vynel/internal/buildinfo"
	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/update"
)

// How often the panel asks its release for the newest version; how long after «Обновить» the
// panel waits for the node to say it started; how long a finished update stays on the card.
const (
	updateCheckEvery = 30 * time.Minute
	updateSentWait   = 2 * time.Minute
	updateShowDone   = 30 * time.Minute
)

// Update states, as the UI shows them.
const (
	UpdSent       = "sent"       // the command went out; the node has not said it started yet
	UpdRunning    = "running"    // the node reports its update running
	UpdRestarting = "restarting" // running, and the node (or the panel) is restarting
	UpdDone       = "done"       // finished, recently
	UpdFailed     = "failed"     // the command or the update failed, recently
)

// updates keeps what the panel knows about new versions and the updates it started.
type updates struct {
	mu        sync.Mutex
	source    update.Source
	checkID   uint64
	checking  bool
	latest    string
	checkErr  string
	checkedAt time.Time
	jobs      map[int64]*updJob // node id -> the update started from the panel (0 = the panel)
	hidden    map[int64]int64   // node id -> results that finished up to then are dismissed
}

// updJob is an update the panel started.
type updJob struct {
	sentAt     time.Time
	version    string // the server's version when «Обновить» was pressed
	failAt     time.Time
	failMsg    string    // the command itself failed
	doneAt     time.Time // the server came back with another version
	newVersion string
}

func (u *updates) check(ctx context.Context, force bool) {
	u.mu.Lock()
	src := u.syncSourceLocked()
	fresh := !force && (u.checking || time.Since(u.checkedAt) < updateCheckEvery)
	if !fresh {
		u.checking = true
		u.checkID++
	}
	id := u.checkID
	u.mu.Unlock()
	if fresh {
		return
	}
	reqCtx := ctx
	if !force {
		reqCtx = context.Background()
	}
	v, err := update.Latest(reqCtx, src)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.syncSourceLocked() != src || u.checkID != id {
		return
	}
	u.checking = false
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	u.checkedAt = time.Now()
	if err != nil {
		u.checkErr = err.Error()
		return
	}
	u.latest, u.checkErr = v, ""
}

func (u *updates) markSent(id int64, version string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.jobs == nil {
		u.jobs = map[int64]*updJob{}
	}
	delete(u.hidden, id)
	j := &updJob{sentAt: time.Now(), version: version}
	if err != nil {
		j.failAt, j.failMsg = j.sentAt, updateError(err)
	}
	u.jobs[id] = j
}

// dismiss hides the update state of id until the next update.
func (u *updates) dismiss(id int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.jobs, id)
	if u.hidden == nil {
		u.hidden = map[int64]int64{}
	}
	u.hidden[id] = time.Now().Unix()
}

// hydrate restores jobs and dismissal timestamps from SQLite after a panel restart.
func (u *updates) hydrate(runs map[int64]*store.UpdateRun, now time.Time) {
	if len(runs) == 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.jobs == nil {
		u.jobs = map[int64]*updJob{}
	}
	if u.hidden == nil {
		u.hidden = map[int64]int64{}
	}
	for id, r := range runs {
		if r.DismissedAt > u.hidden[id] {
			u.hidden[id] = r.DismissedAt
		}
		if _, exists := u.jobs[id]; exists || r.SentAt <= 0 || r.DismissedAt >= r.SentAt {
			continue
		}
		sentAt := time.Unix(r.SentAt, 0)
		if now.Sub(sentAt) >= updateSentWait+updateShowDone {
			continue
		}
		j := &updJob{sentAt: sentAt, version: r.FromVersion}
		if r.State == UpdFailed && r.StartedAt == r.SentAt && r.FinishedAt == r.SentAt && r.Log != "" {
			j.failAt, j.failMsg = sentAt, r.Log
		}
		u.jobs[id] = j
	}
}

// mergeUpdateStatus combines a live status (from agent or local disk) with the persisted run
// in SQLite so logs are never lost across restarts or reconnects.
func mergeUpdateStatus(live *update.Status, run *store.UpdateRun) *update.Status {
	if live == nil && run == nil {
		return nil
	}
	if run == nil {
		c := *live
		return &c
	}
	// Ignore a finished live status left over from an earlier update before the current trigger.
	if live != nil && run.SentAt > 0 && !live.Running && live.StartedAt < run.SentAt-30 {
		live = nil
	}
	fromDB := &update.Status{
		Running:    run.State == UpdRunning || run.State == UpdRestarting,
		OK:         run.OK,
		StartedAt:  run.StartedAt,
		FinishedAt: run.FinishedAt,
		Version:    run.ToVersion,
		Log:        run.Log,
	}
	if live == nil {
		if fromDB.StartedAt == 0 && fromDB.FinishedAt == 0 && fromDB.Log == "" {
			return nil
		}
		return fromDB
	}
	out := *live
	// If the live status is older than the persisted one, prefer the persisted status.
	if fromDB.StartedAt > out.StartedAt+5 {
		return fromDB
	}
	// Preserve a non-empty persisted log if the live status hasn't populated it yet.
	if strings.TrimSpace(out.Log) == "" && strings.TrimSpace(fromDB.Log) != "" {
		out.Log = fromDB.Log
	}
	return &out
}

// silentNode explains an update the node never reported.
const silentNode = "Нода не сообщила о начале обновления за 2 минуты. Скорее всего, на ней версия, которая ещё не умеет обновляться из панели: обновите её один раз установщиком (--mode update), дальше обновления из панели будут видны. Лог на ноде: /var/log/vynel-update.log"

// state decides what to show for one server from what the panel did (its job), what the server
// reports (st; nil = nothing yet, or an agent too old to report) and the version it runs now.
func (u *updates) state(id int64, st *update.Status, online bool, version string, now time.Time) (state string, log string, started, finished int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if st != nil {
		log, started, finished = st.Log, st.StartedAt, st.FinishedAt
	}
	show := int64(updateShowDone / time.Second)
	j := u.jobs[id]
	// The server came back with another version: updated, whatever the panel saw on the way
	// (an old agent that never reported, or an update done by hand after a failed one).
	if j != nil && j.doneAt.IsZero() && version != "" && j.version != "" && version != j.version {
		j.doneAt, j.newVersion = now, version
	}
	running := st != nil && st.Running
	if j != nil && !j.doneAt.IsZero() && !running {
		if now.Sub(j.doneAt) >= updateShowDone {
			delete(u.jobs, id)
			return "", log, started, finished
		}
		if st != nil && st.FinishedAt >= j.sentAt.Unix()-30 {
			if !st.OK {
				return UpdFailed, log, started, finished
			}
			if strings.TrimSpace(log) == "" {
				log = "Версия " + j.version + " → " + j.newVersion
			}
			return UpdDone, log, started, finished
		}
		if strings.TrimSpace(log) != "" {
			if started == 0 {
				started = j.sentAt.Unix()
			}
			if finished == 0 {
				finished = j.doneAt.Unix()
			}
			return UpdDone, log, started, finished
		}
		return UpdDone, "Версия " + j.version + " → " + j.newVersion, j.sentAt.Unix(), j.doneAt.Unix()
	}
	switch {
	case running && !online:
		return UpdRestarting, log, started, 0
	case running:
		return UpdRunning, log, started, 0
	}
	if j != nil {
		reported := st != nil && st.StartedAt >= j.sentAt.Unix()-30 // the node clock may lag a little
		switch {
		case j.failMsg != "" && now.Sub(j.failAt) < updateShowDone:
			return UpdFailed, j.failMsg, j.failAt.Unix(), j.failAt.Unix()
		case j.failMsg != "":
			delete(u.jobs, id)
		case !reported && now.Sub(j.sentAt) < updateSentWait:
			if !online {
				return UpdRestarting, log, j.sentAt.Unix(), 0
			}
			return UpdSent, log, j.sentAt.Unix(), 0
		case !reported && now.Sub(j.sentAt) < updateSentWait+updateShowDone:
			if strings.TrimSpace(log) != "" {
				return UpdFailed, log + "\n\n" + silentNode, j.sentAt.Unix(), j.sentAt.Add(updateSentWait).Unix()
			}
			return UpdFailed, silentNode, j.sentAt.Unix(), j.sentAt.Add(updateSentWait).Unix()
		case !reported:
			delete(u.jobs, id)
		}
	}
	if st != nil && st.FinishedAt > u.hidden[id] && now.Unix()-st.FinishedAt < show {
		if st.OK {
			if strings.TrimSpace(log) == "" {
				ver := st.Version
				if ver == "" {
					ver = version
				}
				if ver != "" {
					log = "Версия " + ver
				}
			}
			return UpdDone, log, started, finished
		}
		return UpdFailed, log, started, finished
	}
	return "", log, started, finished
}

func newer(version, latest string) bool {
	return latest != "" && version != "" && version != "dev" && version != latest
}

// UpdateNode is one server in the update overview (id 0 = the panel and its local node).
type UpdateNode struct {
	ID         int64  `json:"id"`
	Code       string `json:"code"`
	Name       string `json:"name"`
	Flag       string `json:"flag"`
	Local      bool   `json:"local"`
	Online     bool   `json:"online"`
	Version    string `json:"version"`
	Available  bool   `json:"available"`
	Updating   bool   `json:"updating"` // state is sent, running or restarting
	State      string `json:"state"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	FinishedAt int64  `json:"finishedAt,omitempty"`
	Log        string `json:"log,omitempty"`
}

var commitHexRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func (s *Server) panelCommit() string {
	c := strings.TrimSpace(s.cfg.Commit)
	if c == "" {
		c = strings.TrimSpace(buildinfo.Commit)
	}
	if c != "" && c != "none" && c != "unknown" {
		return c
	}
	if _, tail, ok := strings.Cut(s.cfg.Version, "-dev."); ok && commitHexRe.MatchString(tail) {
		return tail
	}
	return ""
}

// UpdateInfo is GET /api/updates.
type UpdateInfo struct {
	Release   string       `json:"release"`
	Channel   string       `json:"channel"`
	Ref       string       `json:"ref"`
	Commit    string       `json:"commit,omitempty"`
	Latest    string       `json:"latest"`
	CheckErr  string       `json:"checkError,omitempty"`
	CheckedAt int64        `json:"checkedAt"`
	Panel     UpdateNode   `json:"panel"`
	Nodes     []UpdateNode `json:"nodes"` // remote nodes (the local one updates with the panel)
	Count     int          `json:"count"` // how many (panel + nodes) have a newer version
}

func (n *UpdateNode) setState(state, log string, started, finished int64) {
	n.State, n.Log, n.StartedAt, n.FinishedAt = state, log, started, finished
	n.Updating = state == UpdSent || state == UpdRunning || state == UpdRestarting
}

func (s *Server) updateInfo(ctx context.Context, withLog bool) (*UpdateInfo, error) {
	go s.upd.check(context.Background(), false)
	sts, err := s.svc.NodeStatuses(ctx, s.cfg.Connected)
	if err != nil {
		return nil, err
	}
	panelLive := update.LocalStatus()
	if panelLive != nil {
		_ = s.svc.RecordUpdateStatus(ctx, 0, panelLive)
	}
	now := time.Now()
	runs, _ := s.svc.UpdateRuns(ctx)
	s.upd.hydrate(runs, now)

	s.upd.mu.Lock()
	src := s.upd.syncSourceLocked()
	info := &UpdateInfo{
		Release:  src.Release,
		Channel:  src.Channel(),
		Ref:      src.Ref,
		Commit:   s.panelCommit(),
		Latest:   s.upd.latest,
		CheckErr: s.upd.checkErr,
		Nodes:    []UpdateNode{},
	}
	if !s.upd.checkedAt.IsZero() {
		info.CheckedAt = s.upd.checkedAt.Unix()
	}
	s.upd.mu.Unlock()

	panelSt := mergeUpdateStatus(panelLive, runs[0])
	info.Panel = UpdateNode{Name: "Панель", Local: true, Online: true, Version: s.cfg.Version, Available: newer(s.cfg.Version, info.Latest)}
	info.Panel.setState(s.upd.state(0, panelSt, true, s.cfg.Version, now))
	if info.Panel.Available {
		info.Count++
	}
	for _, ns := range sts {
		n := ns.Node
		if n.Local {
			info.Panel.Code = n.Code
			info.Panel.Flag = n.Country
			if n.Name != "" {
				info.Panel.Name = "Панель · " + n.Name
			}
			continue
		}
		online := s.cfg.Connected != nil && s.cfg.Connected(n.ID)
		var live *update.Status
		if s.cfg.UpdateStatus != nil {
			live = s.cfg.UpdateStatus(n.ID)
		}
		st := mergeUpdateStatus(live, runs[n.ID])
		un := UpdateNode{ID: n.ID, Code: n.Code, Name: n.Name, Flag: n.Country, Online: online, Version: n.AgentVersion,
			Available: newer(n.AgentVersion, info.Latest)}
		un.setState(s.upd.state(n.ID, st, online, n.AgentVersion, now))
		if un.Available {
			info.Count++
		}
		info.Nodes = append(info.Nodes, un)
	}
	if !withLog {
		info.Panel.Log = ""
		for i := range info.Nodes {
			info.Nodes[i].Log = ""
		}
	}
	return info, nil
}

func (u *updates) reset() {
	u.mu.Lock()
	u.resetLocked()
	u.mu.Unlock()
}

func (u *updates) syncSourceLocked() update.Source {
	src := update.LoadSource()
	if u.source != src {
		u.source = src
		u.resetLocked()
	}
	return src
}

func (u *updates) resetLocked() {
	u.checkID++
	u.checking = false
	u.latest, u.checkErr, u.checkedAt = "", "", time.Time{}
}

func (s *Server) getUpdates(r *http.Request) (any, error) { return s.localUpdateInfo(r) }

func (s *Server) checkUpdates(r *http.Request) (any, error) {
	s.upd.check(r.Context(), true)
	return s.localUpdateInfo(r)
}

func normalizeBranchRef(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"https://github.com/", "http://github.com/"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			if _, tail, hasTree := strings.Cut(rest, "/tree/"); hasTree {
				if cut, _, hasQ := strings.Cut(tail, "?"); hasQ {
					tail = cut
				}
				if cut, _, hasH := strings.Cut(tail, "#"); hasH {
					tail = cut
				}
				s = tail
			}
			break
		}
	}
	s = strings.TrimPrefix(s, "refs/heads/")
	s = strings.Trim(s, "/")
	return strings.TrimSpace(s)
}

// setUpdateChannel is POST /api/updates/channel {"channel": "stable" | "dev", "ref": "..."}:
// switches the release channel this panel (and its nodes on update) follows.
func (s *Server) setUpdateChannel(r *http.Request) (any, error) {
	if err := store.CheckWrites(r.Context(), s.svc.Store().DB); err != nil {
		return nil, err
	}
	var in struct {
		Channel string `json:"channel"`
		Ref     string `json:"ref"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ch := strings.TrimSpace(in.Channel)
	ref := normalizeBranchRef(in.Ref)
	switch ch {
	case update.ChannelStable:
		ref = ""
	case update.ChannelDev:
		if ref == "" {
			ref = "main"
		}
	default:
		return nil, badRequest("неизвестный канал обновлений")
	}
	cur := update.LoadSource()
	next, err := cur.WithChannel(ch, ref)
	if err != nil {
		return nil, badRequest("некорректное имя ветки")
	}
	if next != cur {
		if err := update.SaveSource(next); err != nil {
			if errors.Is(err, update.ErrRunning) {
				return nil, &httpError{http.StatusConflict, updateError(err)}
			}
			return nil, fmt.Errorf("cannot save update channel: %w", err)
		}
		s.upd.reset()
		if s.svc != nil {
			_ = s.svc.LogPanelAction(r.Context(), actor(r), "update-channel", next.Channel()+" ("+next.Release+")")
		}
	}
	s.upd.check(r.Context(), true)
	return s.localUpdateInfo(r)
}

// localUpdateInfo is updateInfo with the panel's own entry named in the language of the request.
func (s *Server) localUpdateInfo(r *http.Request) (any, error) {
	withLog := r.URL.Query().Get("logs") == "1"
	info, err := s.updateInfo(r.Context(), withLog)
	if err != nil {
		return nil, err
	}
	info.Panel.Name = i18n.T(i18n.FromRequest(r), info.Panel.Name)
	return info, nil
}

// dismissUpdate is POST /api/updates/dismiss {"id": N}: hide a finished or failed update.
func (s *Server) dismissUpdate(r *http.Request) (any, error) {
	var in struct {
		ID int64 `json:"id"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	s.upd.dismiss(in.ID)
	_ = s.svc.DismissUpdateRun(r.Context(), in.ID)
	return nil, nil
}

// updateLog is GET /api/updates/log?id=N (0 = the panel): the server's state and its log.
func (s *Server) updateLog(r *http.Request) (any, error) {
	var id int64
	if raw := strings.TrimSpace(r.URL.Query().Get("id")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, badRequest("bad id")
		}
		id = parsed
	}
	info, err := s.updateInfo(r.Context(), true)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		info.Panel.Name = i18n.T(i18n.FromRequest(r), info.Panel.Name)
		return info.Panel, nil
	}
	for _, n := range info.Nodes {
		if n.ID == id {
			return n, nil
		}
	}
	if sts, serr := s.svc.NodeStatuses(r.Context(), s.cfg.Connected); serr == nil {
		for _, ns := range sts {
			if ns.Node.Local && ns.Node.ID == id {
				info.Panel.Name = i18n.T(i18n.FromRequest(r), info.Panel.Name)
				return info.Panel, nil
			}
		}
	}
	return nil, service.ErrNotFound
}

// runUpdates: {"target": "all" | "panel" | "node", "id": N, "force": bool}. "all" starts every
// outdated remote node (or every online remote node when force is true) at once and then the
// panel, so the servers are down together for a minute instead of one after another.
func (s *Server) runUpdates(r *http.Request) (any, error) {
	if err := store.CheckWrites(r.Context(), s.svc.Store().DB); err != nil {
		return nil, err
	}
	var in struct {
		Target string `json:"target"`
		ID     int64  `json:"id"`
		Force  bool   `json:"force"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	info, err := s.updateInfo(ctx, false)
	if err != nil {
		return nil, err
	}
	if in.Target != "panel" && s.cfg.NodeAction == nil {
		return nil, badRequest("обновление нод недоступно")
	}
	panelName := i18n.T(i18n.FromRequest(r), "Панель")
	var mu sync.Mutex
	startedSet := map[int64]bool{}
	failed := map[string]string{}
	versionOf := map[int64]string{0: info.Panel.Version}
	for _, n := range info.Nodes {
		versionOf[n.ID] = n.Version
	}
	// Persist the trigger before dispatching the command so an immediate NodeMessage_Update
	// from the node is never overwritten back to an empty "sent" record.
	begin := func(id int64) {
		s.upd.markSent(id, versionOf[id], nil)
		_ = s.svc.RecordUpdateSent(ctx, id, versionOf[id], "")
	}
	finish := func(name string, id int64, err error) {
		if err != nil {
			errMsg := updateError(err)
			s.upd.markSent(id, versionOf[id], err)
			_ = s.svc.RecordUpdateSent(ctx, id, versionOf[id], errMsg)
			mu.Lock()
			failed[name] = errMsg
			mu.Unlock()
			return
		}
		mu.Lock()
		startedSet[id] = true
		mu.Unlock()
	}
	nodeUpdate := func(n UpdateNode) {
		begin(n.ID)
		_, err := s.cfg.NodeAction(ctx, n.ID, "update")
		finish(n.Name, n.ID, err)
		res := "ok"
		if err != nil {
			res = err.Error()
		}
		_ = s.svc.LogNodeAction(ctx, actor(r), n.ID, "update", res)
	}
	panelUpdate := func() {
		begin(0)
		err := update.Start(ctx)
		finish(panelName, 0, err)
		res := "ok"
		if err != nil {
			res = err.Error()
		}
		_ = s.svc.LogPanelAction(ctx, actor(r), "update", res)
	}
	switch in.Target {
	case "node":
		for _, n := range info.Nodes {
			if n.ID == in.ID {
				nodeUpdate(n)
			}
		}
	case "panel":
		panelUpdate()
	case "all":
		var wg sync.WaitGroup
		for _, n := range info.Nodes {
			if (in.Force || n.Available) && n.Online && !n.Updating {
				wg.Add(1)
				go func() { defer wg.Done(); nodeUpdate(n) }()
			}
		}
		wg.Wait()
		// The panel last: once it restarts, this request and the page go down with it.
		if (in.Force || info.Panel.Available) && !info.Panel.Updating {
			panelUpdate()
		}
	default:
		return nil, badRequest("что обновлять: all, panel или node")
	}
	started, startedIDs := []string{}, []int64{}
	for _, n := range info.Nodes {
		if startedSet[n.ID] {
			started = append(started, n.Name)
			startedIDs = append(startedIDs, n.ID)
		}
	}
	panelStarted := startedSet[0]
	if panelStarted {
		started = append(started, panelName)
		startedIDs = append(startedIDs, 0)
	}
	targets := make([]UpdateNode, 0, len(startedIDs))
	if len(startedIDs) > 0 {
		if fresh, ferr := s.updateInfo(ctx, true); ferr == nil {
			byID := make(map[int64]UpdateNode, len(fresh.Nodes)+1)
			fresh.Panel.Name = i18n.T(i18n.FromRequest(r), fresh.Panel.Name)
			byID[0] = fresh.Panel
			for _, n := range fresh.Nodes {
				byID[n.ID] = n
			}
			for _, sid := range startedIDs {
				if n, ok := byID[sid]; ok {
					targets = append(targets, n)
				}
			}
		}
	}
	return map[string]any{
		"started":      started,
		"startedIds":   startedIDs,
		"panelStarted": panelStarted,
		"targets":      targets,
		"failed":       failed,
	}, nil
}

// updateError explains the usual failures in words.
func updateError(err error) string {
	switch {
	case errors.Is(err, update.ErrRunning):
		return "обновление уже идёт"
	case err.Error() == "unknown action 5":
		return "эта версия ноды не умеет обновляться из панели: один раз обновите её командой установки с --mode update"
	}
	return err.Error()
}
