package store

import (
	"context"
	"database/sql"
)

// BalancerMember references one node inbound or cascade inside a client-side balancer.
type BalancerMember struct {
	ID            int64
	BalancerID    int64
	NodeInboundID *int64
	CascadeID     *int64
	Sort          int
	Weight        float64
}

// Balancer groups multiple node inbounds and/or cascades for client-core load balancing.
type Balancer struct {
	ID            int64
	Name          string
	Remark        string // display name in apps; "" = Name
	Strategy      string // leastPing | leastLoad | roundRobin | random
	Expected      int    // leastLoad expected count (>= 1)
	ProbeURL      string // burstObservatory destination; "" = default
	ProbeInterval string // burstObservatory interval (e.g. "20s"); "" = default
	ProbeSampling int    // burstObservatory sampling count; 0 = default
	Enabled       bool
	CreatedAt     int64
	Members       []BalancerMember
}

const balancerCols = `id, name, remark, strategy, expected, probe_url, probe_interval, probe_sampling, enabled, created_at`

func scanBalancer(sc interface{ Scan(...any) error }) (*Balancer, error) {
	b := &Balancer{}
	if err := sc.Scan(&b.ID, &b.Name, &b.Remark, &b.Strategy, &b.Expected, &b.ProbeURL, &b.ProbeInterval, &b.ProbeSampling, &b.Enabled, &b.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	return b, nil
}

func scanBalancerMember(sc interface{ Scan(...any) error }) (BalancerMember, error) {
	var m BalancerMember
	var niID, cID sql.NullInt64
	if err := sc.Scan(&m.ID, &m.BalancerID, &niID, &cID, &m.Sort, &m.Weight); err != nil {
		return BalancerMember{}, mapErr(err)
	}
	m.NodeInboundID = ptrInt(niID)
	m.CascadeID = ptrInt(cID)
	return m, nil
}

func replaceBalancerMembers(ctx context.Context, q DBTX, balancerID int64, members []BalancerMember) ([]BalancerMember, error) {
	if _, err := q.ExecContext(ctx, `DELETE FROM balancer_members WHERE balancer_id=?`, balancerID); err != nil {
		return nil, err
	}
	out := make([]BalancerMember, 0, len(members))
	for i, m := range members {
		w := m.Weight
		if w <= 0 {
			w = 1
		}
		res, err := q.ExecContext(ctx, `INSERT INTO balancer_members (balancer_id, node_inbound_id, cascade_id, sort, weight)
			VALUES (?, ?, ?, ?, ?)`, balancerID, nullInt(m.NodeInboundID), nullInt(m.CascadeID), i, w)
		if err != nil {
			return nil, mapErr(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		m.ID, m.BalancerID, m.Sort, m.Weight = id, balancerID, i, w
		out = append(out, m)
	}
	return out, nil
}

// CreateBalancer inserts a balancer and its ordered members.
func CreateBalancer(ctx context.Context, q DBTX, b *Balancer) error {
	b.CreatedAt = unix()
	res, err := q.ExecContext(ctx, `INSERT INTO balancers (name, remark, strategy, expected, probe_url, probe_interval, probe_sampling, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.Name, b.Remark, b.Strategy, b.Expected, b.ProbeURL, b.ProbeInterval, b.ProbeSampling, b.Enabled, b.CreatedAt)
	if err != nil {
		return mapErr(err)
	}
	if b.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	b.Members, err = replaceBalancerMembers(ctx, q, b.ID, b.Members)
	return err
}

// UpdateBalancer updates a balancer and replaces its ordered members.
func UpdateBalancer(ctx context.Context, q DBTX, b *Balancer) error {
	if err := execOne(ctx, q, `UPDATE balancers SET name=?, remark=?, strategy=?, expected=?, probe_url=?, probe_interval=?, probe_sampling=?, enabled=? WHERE id=?`,
		b.Name, b.Remark, b.Strategy, b.Expected, b.ProbeURL, b.ProbeInterval, b.ProbeSampling, b.Enabled, b.ID); err != nil {
		return err
	}
	var err error
	b.Members, err = replaceBalancerMembers(ctx, q, b.ID, b.Members)
	return err
}

// UpdateBalancerRemark updates only a balancer's display remark.
func UpdateBalancerRemark(ctx context.Context, q DBTX, id int64, remark string) error {
	return execOne(ctx, q, `UPDATE balancers SET remark=? WHERE id=?`, remark, id)
}

// UpdateCascadeRemark updates only a cascade's display remark.
func UpdateCascadeRemark(ctx context.Context, q DBTX, id int64, remark string) error {
	return execOne(ctx, q, `UPDATE cascades SET remark=? WHERE id=?`, remark, id)
}

// GetBalancer loads a balancer and its ordered members.
func GetBalancer(ctx context.Context, q DBTX, id int64) (*Balancer, error) {
	b, err := scanBalancer(q.QueryRowContext(ctx, `SELECT `+balancerCols+` FROM balancers WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id, balancer_id, node_inbound_id, cascade_id, sort, weight
		FROM balancer_members WHERE balancer_id=? ORDER BY sort, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		m, err := scanBalancerMember(rows)
		if err != nil {
			return nil, err
		}
		b.Members = append(b.Members, m)
	}
	return b, rows.Err()
}

// ListBalancers returns all balancers with their ordered members.
func ListBalancers(ctx context.Context, q DBTX) ([]*Balancer, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+balancerCols+` FROM balancers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Balancer
	byID := map[int64]*Balancer{}
	for rows.Next() {
		b, err := scanBalancer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
		byID[b.ID] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	mrows, err := q.QueryContext(ctx, `SELECT id, balancer_id, node_inbound_id, cascade_id, sort, weight
		FROM balancer_members ORDER BY balancer_id, sort, id`)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		m, err := scanBalancerMember(mrows)
		if err != nil {
			return nil, err
		}
		if b := byID[m.BalancerID]; b != nil {
			b.Members = append(b.Members, m)
		}
	}
	return out, mrows.Err()
}

// DeleteBalancer removes a balancer and its grants.
func DeleteBalancer(ctx context.Context, q DBTX, id int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM grants WHERE kind=? AND ref_id=?`, GrantBalancer, id); err != nil {
		return err
	}
	return execOne(ctx, q, `DELETE FROM balancers WHERE id=?`, id)
}
