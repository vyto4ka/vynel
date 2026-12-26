package store

import (
	"context"
	"database/sql"
	"errors"
)

// Hour and Day truncate unix seconds (UTC).
func Hour(ts int64) int64 { return ts - ts%3600 }

// Day truncates unix seconds to the UTC day.
func Day(ts int64) int64 { return ts - ts%86400 }

// SetStatsCursor remembers the last ingested batch of a node.
func SetStatsCursor(ctx context.Context, q DBTX, nodeID int64, epoch string, seq int64) error {
	return execOne(ctx, q, `UPDATE nodes SET stats_epoch=?, stats_seq=? WHERE id=?`, epoch, seq, nodeID)
}

// A batch from before the last reset still belongs in the lifetime and history totals.
const addUserTrafficSQL = `UPDATE users SET
	traffic_used_bytes = traffic_used_bytes + CASE WHEN last_reset_at IS NULL OR ?3 >= last_reset_at THEN ?1 ELSE 0 END,
	lifetime_used_bytes = lifetime_used_bytes + ?1 WHERE id=?2`

// AddUserTraffic adds a traffic delta to a user and to all per-user aggregates.
// It returns false when the user no longer exists.
func AddUserTraffic(ctx context.Context, q DBTX, userID, nodeID, ts, up, down int64) (bool, error) {
	res, err := q.ExecContext(ctx, addUserTrafficSQL, up+down, userID, ts)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	stmts := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO user_traffic_hourly (user_id, hour, up, down) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, hour) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`, []any{userID, Hour(ts), up, down}},
		{`INSERT INTO user_traffic_daily (user_id, day, up, down) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, day) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`, []any{userID, Day(ts), up, down}},
		{`INSERT INTO user_node_daily (user_id, node_id, day, up, down) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (user_id, node_id, day) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`, []any{userID, nodeID, Day(ts), up, down}},
	}
	for _, st := range stmts {
		if _, err := q.ExecContext(ctx, st.sql, st.args...); err != nil {
			return false, err
		}
	}
	return true, nil
}

// TrafficWriter writes the traffic of many users in one transaction. Its statements are
// prepared once: a node's batch has a row per active user, and parsing the same SQL for each
// of tens of thousands of rows was most of the time.
type TrafficWriter struct {
	user, hourly, daily, nodeDaily, ref, online *sql.Stmt
}

type preparer interface {
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// NewTrafficWriter prepares the statements on q (a transaction or the database).
func NewTrafficWriter(ctx context.Context, q DBTX) (*TrafficWriter, error) {
	p, ok := q.(preparer)
	if !ok {
		return nil, errors.New("traffic writer: cannot prepare statements")
	}
	w := &TrafficWriter{}
	for _, s := range []struct {
		dst **sql.Stmt
		sql string
	}{
		{&w.user, addUserTrafficSQL},
		{&w.hourly, `INSERT INTO user_traffic_hourly (user_id, hour, up, down) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, hour) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`},
		{&w.daily, `INSERT INTO user_traffic_daily (user_id, day, up, down) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, day) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`},
		{&w.nodeDaily, `INSERT INTO user_node_daily (user_id, node_id, day, up, down) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (user_id, node_id, day) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`},
		{&w.ref, `INSERT INTO user_ref_daily (user_id, ref, day, up, down) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (day, user_id, ref) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`},
		{&w.online, markOnlineSQL},
	} {
		st, err := p.PrepareContext(ctx, s.sql)
		if err != nil {
			w.Close()
			return nil, err
		}
		*s.dst = st
	}
	return w, nil
}

// Close releases the statements.
func (w *TrafficWriter) Close() {
	for _, s := range []*sql.Stmt{w.user, w.hourly, w.daily, w.nodeDaily, w.ref, w.online} {
		if s != nil {
			_ = s.Close()
		}
	}
}

// Add is AddUserTraffic with the prepared statements.
func (w *TrafficWriter) Add(ctx context.Context, userID, nodeID, ts, up, down int64) (bool, error) {
	res, err := w.user.ExecContext(ctx, up+down, userID, ts)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := w.hourly.ExecContext(ctx, userID, Hour(ts), up, down); err != nil {
		return false, err
	}
	if _, err := w.daily.ExecContext(ctx, userID, Day(ts), up, down); err != nil {
		return false, err
	}
	if _, err := w.nodeDaily.ExecContext(ctx, userID, nodeID, Day(ts), up, down); err != nil {
		return false, err
	}
	return true, nil
}

// Ref adds a user's traffic to where it went (an inbound or a cascade), for the «Аналитика» page.
func (w *TrafficWriter) Ref(ctx context.Context, userID int64, ref string, ts, up, down int64) error {
	_, err := w.ref.ExecContext(ctx, userID, ref, Day(ts), up, down)
	return err
}

// Online is MarkOnline with the prepared statement.
func (w *TrafficWriter) Online(ctx context.Context, userID, ts, received int64) error {
	_, err := w.online.ExecContext(ctx, ts, userID, received)
	return err
}

// ActiveOverLimit lists active users whose traffic reached their limit (they become limited).
func ActiveOverLimit(ctx context.Context, q DBTX) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM users WHERE status='active' AND traffic_limit_bytes IS NOT NULL
		AND traffic_used_bytes >= traffic_limit_bytes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AddNodeTraffic adds to a node's hourly traffic.
func AddNodeTraffic(ctx context.Context, q DBTX, nodeID, ts, up, down int64) error {
	_, err := q.ExecContext(ctx, `INSERT INTO node_traffic_hourly (node_id, hour, up, down) VALUES (?, ?, ?, ?)
		ON CONFLICT (node_id, hour) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`, nodeID, Hour(ts), up, down)
	return err
}

// A queued report cannot replace a newer valid sighting. The panel's receipt
// time also bounds sightings from fast node clocks and repairs old future values.
const markOnlineSQL = `UPDATE users SET online_at=min(?1, ?3) WHERE id=?2
	AND (online_at IS NULL OR online_at < ?1 OR online_at > ?3)`

// MarkOnline records the latest sighting, including when nodes replay queued reports.
func MarkOnline(ctx context.Context, q DBTX, userID, ts int64) error {
	_, err := q.ExecContext(ctx, markOnlineSQL, ts, userID, unix())
	return err
}

// Metrics is one node_metrics row.
type Metrics struct {
	NodeID   int64
	TS       int64
	CPU      float64
	MemUsed  int64
	MemTotal int64
	Load1    float64
	RxBps    int64
	TxBps    int64
	Uptime   int64
	Online   int64
	Steal    float64 // percent of CPU time taken by the hypervisor for others
}

// AddMetrics stores a metrics sample.
func AddMetrics(ctx context.Context, q DBTX, m Metrics) error {
	_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO node_metrics (node_id, ts, cpu, mem_used, mem_total, load1, rx_bps, tx_bps, uptime, online, steal)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.NodeID, m.TS, m.CPU, m.MemUsed, m.MemTotal, m.Load1, m.RxBps, m.TxBps, m.Uptime, m.Online, m.Steal)
	return err
}

// RollupMetrics folds the samples of [from, to) into 5-minute rows (again when run twice: the
// rows are replaced). to should be the start of the current 5 minutes.
func RollupMetrics(ctx context.Context, q DBTX, from, to int64) error {
	return rollupMetrics(ctx, q, from, to, 0)
}

// Once raw samples expire, merge the new observation with the retained aggregate.
// Legacy rows have an unknown sample count and must keep their original averages.
func RollupLateMetrics(ctx context.Context, q DBTX, nodeID, ts, now int64) error {
	bucket := ts - ts%300
	if bucket >= now-7*86400 {
		return rollupMetrics(ctx, q, bucket, bucket+300, nodeID)
	}
	_, err := q.ExecContext(ctx, `INSERT INTO node_metrics_5m
 (node_id, ts, cpu, cpu_max, steal, mem_used, mem_total, rx_bps, tx_bps, rx_max, tx_max, online, samples)
 SELECT node_id, ?, cpu, cpu, steal, mem_used, mem_total, rx_bps, tx_bps, rx_bps, tx_bps, online, 1
 FROM node_metrics WHERE node_id=? AND ts=?
 ON CONFLICT(node_id, ts) DO UPDATE SET
 cpu=(cpu*samples+excluded.cpu)/(samples+1), steal=(steal*samples+excluded.steal)/(samples+1),
 mem_used=(mem_used*samples+excluded.mem_used)/(samples+1), mem_total=max(mem_total,excluded.mem_total),
 rx_bps=(rx_bps*samples+excluded.rx_bps)/(samples+1), tx_bps=(tx_bps*samples+excluded.tx_bps)/(samples+1),
 cpu_max=max(cpu_max,excluded.cpu_max), rx_max=max(rx_max,excluded.rx_max), tx_max=max(tx_max,excluded.tx_max),
 online=max(online,excluded.online), samples=samples+1 WHERE samples>0`, bucket, nodeID, ts)
	return err
}

func rollupMetrics(ctx context.Context, q DBTX, from, to, nodeID int64) error {
	filter := "node_id IN (SELECT id FROM nodes)"
	args := []any{from, to}
	if nodeID != 0 {
		filter = "node_id=?"
		args = append(args, nodeID)
	}
	_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO node_metrics_5m
  (node_id, ts, cpu, cpu_max, steal, mem_used, mem_total, rx_bps, tx_bps, rx_max, tx_max, online, samples)
  SELECT node_id, ts - ts % 300, avg(cpu), max(cpu), avg(steal), CAST(avg(mem_used) AS INTEGER), max(mem_total),
   CAST(avg(rx_bps) AS INTEGER), CAST(avg(tx_bps) AS INTEGER), max(rx_bps), max(tx_bps), max(online), count(*)
  FROM node_metrics WHERE ts >= ? AND ts < ? AND `+filter+` GROUP BY node_id, ts - ts % 300`, args...)
	return err
}

// LoadPoint is a node's load over one bucket of the dashboard.
type LoadPoint struct {
	NodeID   int64
	T        int64
	CPU      float64 // average percent
	CPUMax   float64
	Steal    float64
	MemUsed  int64 // average bytes
	MemTotal int64
	RxBps    int64 // average
	TxBps    int64
	RxMax    int64
	TxMax    int64
}

// LoadSeries reads the 5-minute rows of [from, to), merged into buckets of bucket seconds.
func LoadSeries(ctx context.Context, q DBTX, from, to, bucket int64) ([]LoadPoint, error) {
	rows, err := q.QueryContext(ctx, `SELECT node_id, ts - ts % ? AS t, avg(cpu), max(cpu_max), avg(steal), CAST(avg(mem_used) AS INTEGER),
		max(mem_total), CAST(avg(rx_bps) AS INTEGER), CAST(avg(tx_bps) AS INTEGER), max(rx_max), max(tx_max)
		FROM node_metrics_5m WHERE ts >= ? AND ts < ? GROUP BY node_id, t ORDER BY t`, bucket, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LoadPoint
	for rows.Next() {
		var p LoadPoint
		if err := rows.Scan(&p.NodeID, &p.T, &p.CPU, &p.CPUMax, &p.Steal, &p.MemUsed, &p.MemTotal, &p.RxBps, &p.TxBps, &p.RxMax, &p.TxMax); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LatestMetrics returns the newest sample of a node.
func LatestMetrics(ctx context.Context, q DBTX, nodeID int64) (*Metrics, error) {
	m := &Metrics{}
	err := q.QueryRowContext(ctx, `SELECT node_id, ts, cpu, mem_used, mem_total, load1, rx_bps, tx_bps, uptime, online
		FROM node_metrics WHERE node_id=? ORDER BY ts DESC LIMIT 1`, nodeID).
		Scan(&m.NodeID, &m.TS, &m.CPU, &m.MemUsed, &m.MemTotal, &m.Load1, &m.RxBps, &m.TxBps, &m.Uptime, &m.Online)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// NodeTrafficSince sums a node's traffic since ts.
func NodeTrafficSince(ctx context.Context, q DBTX, nodeID, since int64) (up, down int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT coalesce(sum(up),0), coalesce(sum(down),0) FROM node_traffic_hourly WHERE node_id=? AND hour >= ?`,
		nodeID, Hour(since)).Scan(&up, &down)
	return
}

// TrafficSince sums all users' traffic since ts (daily granularity).
func TrafficSince(ctx context.Context, q DBTX, since int64) (up, down int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT coalesce(sum(up),0), coalesce(sum(down),0) FROM user_traffic_daily WHERE day >= ?`, Day(since)).Scan(&up, &down)
	return
}

// UserTotal is a user with a traffic sum.
type UserTotal struct {
	UserID   int64
	Username string
	Bytes    int64
}

// TopUsersSince returns users with the most traffic since ts.
func TopUsersSince(ctx context.Context, q DBTX, since int64, limit int) ([]UserTotal, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.user_id, u.username, sum(d.up + d.down) AS b FROM user_traffic_daily d JOIN users u ON u.id = d.user_id
		WHERE d.day >= ? GROUP BY d.user_id ORDER BY b DESC LIMIT ?`, Day(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserTotal
	for rows.Next() {
		var t UserTotal
		if err := rows.Scan(&t.UserID, &t.Username, &t.Bytes); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// NodeTotal is traffic of one user on one node.
type NodeTotal struct {
	NodeID int64
	Code   string
	Bytes  int64
}

// UserTrafficByNode sums a user's traffic per node since ts.
func UserTrafficByNode(ctx context.Context, q DBTX, userID, since int64) ([]NodeTotal, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.node_id, coalesce(n.code, '#'||d.node_id), sum(d.up + d.down) FROM user_node_daily d LEFT JOIN nodes n ON n.id = d.node_id
		WHERE d.user_id=? AND d.day >= ? GROUP BY d.node_id ORDER BY 3 DESC`, userID, Day(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeTotal
	for rows.Next() {
		var t NodeTotal
		if err := rows.Scan(&t.NodeID, &t.Code, &t.Bytes); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountUsersByStatus returns status -> count.
func CountUsersByStatus(ctx context.Context, q DBTX) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT status, count(*) FROM users GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// CountOnlineSince counts users seen online since ts.
func CountOnlineSince(ctx context.Context, q DBTX, since int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE online_at >= ?`, since).Scan(&n)
	return n, err
}

// PruneStats deletes rows older than the retention windows (docs/ARCHITECTURE.md §9).
func PruneStats(ctx context.Context, q DBTX, now int64) error {
	stmts := []struct {
		sql string
		age int64
	}{
		{`DELETE FROM user_traffic_hourly WHERE hour < ?`, 7 * 86400},
		{`DELETE FROM user_node_daily WHERE day < ?`, 90 * 86400},
		{`DELETE FROM user_ref_daily WHERE day < ?`, 90 * 86400},
		{`DELETE FROM user_ips WHERE last_at < ?`, 90 * 86400},
		{`DELETE FROM node_iface_hourly WHERE hour < ?`, 90 * 86400},
		{`DELETE FROM node_traffic_hourly WHERE hour < ?`, 90 * 86400},
		{`DELETE FROM node_metrics WHERE ts < ?`, 7 * 86400},
		{`DELETE FROM node_metrics_5m WHERE ts < ?`, 90 * 86400},
		{`DELETE FROM node_outages WHERE ended_at IS NOT NULL AND ended_at < ?`, 90 * 86400},
		{`DELETE FROM events_outbox WHERE ts < ?`, 30 * 86400},
	}
	for _, st := range stmts {
		if _, err := q.ExecContext(ctx, st.sql, now-st.age); err != nil {
			return err
		}
	}
	return nil
}

// UsersDueReset lists users whose current period started after creation and the last reset.
// Pass nil to check everyone during maintenance, or the users named in a stats batch.
func UsersDueReset(ctx context.Context, q DBTX, starts map[string]int64, ids []int64) ([]*User, error) {
	query := `SELECT ` + userCols + ` FROM users WHERE max(created_at, coalesce(last_reset_at, created_at)) <
		CASE reset_strategy WHEN 'day' THEN ? WHEN 'week' THEN ? WHEN 'month' THEN ? END`
	args := []any{starts["day"], starts["week"], starts["month"]}
	if ids != nil {
		query += ` AND id IN (SELECT value FROM json_each(?))`
		args = append(args, toJSON(ids))
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DayTotal is the traffic of one day.
type DayTotal struct {
	Day      int64
	Up, Down int64
}

// TrafficByDay sums traffic per day since ts, for all users or one (userID > 0).
func TrafficByDay(ctx context.Context, q DBTX, userID, since int64) ([]DayTotal, error) {
	rows, err := q.QueryContext(ctx, `SELECT day, sum(up), sum(down) FROM user_traffic_daily WHERE day >= ? AND (? = 0 OR user_id = ?)
		GROUP BY day ORDER BY day`, Day(since), userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DayTotal
	for rows.Next() {
		var t DayTotal
		if err := rows.Scan(&t.Day, &t.Up, &t.Down); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// OldestServerStatsAt returns the earliest unix timestamp of any stored server metrics or
// node traffic sample, or 0 when no server stats exist yet.
func OldestServerStatsAt(ctx context.Context, q DBTX) (int64, error) {
	var oldest int64
	err := q.QueryRowContext(ctx, `SELECT coalesce(min(t), 0) FROM (
		SELECT min(ts) AS t FROM (SELECT min(ts) AS ts FROM node_metrics_5m GROUP BY node_id)
		UNION ALL
		SELECT min(ts) AS t FROM (SELECT min(ts) AS ts FROM node_metrics GROUP BY node_id)
		UNION ALL
		SELECT min(hour) AS t FROM (SELECT min(hour) AS hour FROM node_traffic_hourly GROUP BY node_id)
	) WHERE t IS NOT NULL AND t > 0`).Scan(&oldest)
	return oldest, err
}
