package store

import (
	"context"
	"database/sql"
	"errors"
)

// Node outage kinds.
const (
	OutageUnknown = "unknown" // currently ongoing; classified once the node reconnects
	OutageNetwork = "network" // agent stayed alive while panel connection was lost
	OutageFull    = "full"    // agent did not confirm continuous uptime (reboot, crash, restart)
)

// NodeOutage is one unavailability episode of a node.
type NodeOutage struct {
	ID          int64
	NodeID      int64
	StartedAt   int64
	EndedAt     *int64
	Kind        string
	AgentLostAt *int64
	AgentUptime *int64
	CreatedAt   int64
}

const outageCols = `id, node_id, started_at, ended_at, kind, agent_lost_at, agent_uptime, created_at`

func scanNodeOutage(sc interface{ Scan(...any) error }) (*NodeOutage, error) {
	o := &NodeOutage{}
	var ended, lost, up sql.NullInt64
	if err := sc.Scan(&o.ID, &o.NodeID, &o.StartedAt, &ended, &o.Kind, &lost, &up, &o.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	o.EndedAt, o.AgentLostAt, o.AgentUptime = ptrInt(ended), ptrInt(lost), ptrInt(up)
	return o, nil
}

// GetOpenNodeOutage returns the currently ongoing outage of a node, or ErrNotFound.
func GetOpenNodeOutage(ctx context.Context, q DBTX, nodeID int64) (*NodeOutage, error) {
	return scanNodeOutage(q.QueryRowContext(ctx,
		`SELECT `+outageCols+` FROM node_outages WHERE node_id=? AND ended_at IS NULL ORDER BY started_at DESC, id DESC LIMIT 1`, nodeID))
}

// LatestNodeOutage returns the most recent outage of a node (open or closed), or ErrNotFound.
func LatestNodeOutage(ctx context.Context, q DBTX, nodeID int64) (*NodeOutage, error) {
	return scanNodeOutage(q.QueryRowContext(ctx,
		`SELECT `+outageCols+` FROM node_outages WHERE node_id=? ORDER BY started_at DESC, id DESC LIMIT 1`, nodeID))
}

// OpenNodeOutage inserts an ongoing outage if the node does not already have one open.
// Returns the open outage (existing or newly created) and whether it was newly created.
func OpenNodeOutage(ctx context.Context, q DBTX, nodeID, startedAt int64) (*NodeOutage, bool, error) {
	existing, err := GetOpenNodeOutage(ctx, q, nodeID)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	now := unix()
	o := &NodeOutage{
		NodeID:    nodeID,
		StartedAt: startedAt,
		Kind:      OutageUnknown,
		CreatedAt: now,
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO node_outages (node_id, started_at, ended_at, kind, agent_lost_at, agent_uptime, created_at) VALUES (?, ?, NULL, ?, NULL, NULL, ?)`,
		o.NodeID, o.StartedAt, o.Kind, o.CreatedAt)
	if err != nil {
		return nil, false, mapErr(err)
	}
	o.ID, err = res.LastInsertId()
	return o, true, err
}

// CloseNodeOutage marks an open outage as ended and sets its classified kind.
func CloseNodeOutage(ctx context.Context, q DBTX, id, endedAt int64, kind string, agentLostAt, agentUptime *int64) error {
	return execOne(ctx, q,
		`UPDATE node_outages SET ended_at=?, kind=?, agent_lost_at=?, agent_uptime=? WHERE id=?`,
		endedAt, kind, nullInt(agentLostAt), nullInt(agentUptime), id)
}

// CloseAllOpenNodeOutages closes any open outages for nodeID (e.g. when the node is disabled).
func CloseAllOpenNodeOutages(ctx context.Context, q DBTX, nodeID, endedAt int64, kind string, agentLostAt, agentUptime *int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE node_outages SET ended_at=?, kind=?, agent_lost_at=?, agent_uptime=? WHERE node_id=? AND ended_at IS NULL`,
		endedAt, kind, nullInt(agentLostAt), nullInt(agentUptime), nodeID)
	if err != nil {
		return 0, mapErr(err)
	}
	return res.RowsAffected()
}

// InsertClosedNodeOutage records an already-finished outage (e.g. detected retroactively on reconnect).
func InsertClosedNodeOutage(ctx context.Context, q DBTX, o *NodeOutage) error {
	if o.CreatedAt == 0 {
		o.CreatedAt = unix()
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO node_outages (node_id, started_at, ended_at, kind, agent_lost_at, agent_uptime, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		o.NodeID, o.StartedAt, nullInt(o.EndedAt), o.Kind, nullInt(o.AgentLostAt), nullInt(o.AgentUptime), o.CreatedAt)
	if err != nil {
		return mapErr(err)
	}
	o.ID, err = res.LastInsertId()
	return err
}

// ListNodeOutages returns outages overlapping [from, to), optionally filtered to a single node (nodeID > 0),
// ordered newest first.
func ListNodeOutages(ctx context.Context, q DBTX, from, to, nodeID int64) ([]*NodeOutage, error) {
	query := `SELECT ` + outageCols + ` FROM node_outages
		WHERE started_at < ? AND (ended_at IS NULL OR ended_at > ?) AND (? = 0 OR node_id = ?)
		ORDER BY started_at DESC, id DESC`
	rows, err := q.QueryContext(ctx, query, to, from, nodeID, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*NodeOutage
	for rows.Next() {
		o, err := scanNodeOutage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
