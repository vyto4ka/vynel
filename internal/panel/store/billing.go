package store

import (
	"context"
	"database/sql"
	"errors"
)

// Provider is a hosting provider the nodes are rented from (docs/USER_GUIDE.md §9.1).
type Provider struct {
	ID        int64
	Name      string
	URL       string
	LoginURL  string
	Icon      string // data: URI, "" = none
	CreatedAt int64
}

const providerCols = `id, name, url, login_url, icon, created_at`

func scanProvider(sc interface{ Scan(...any) error }) (*Provider, error) {
	p := &Provider{}
	if err := sc.Scan(&p.ID, &p.Name, &p.URL, &p.LoginURL, &p.Icon, &p.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	return p, nil
}

// CreateProvider inserts a provider.
func CreateProvider(ctx context.Context, q DBTX, p *Provider) error {
	p.CreatedAt = unix()
	res, err := q.ExecContext(ctx, `INSERT INTO providers (name, url, login_url, icon, created_at) VALUES (?, ?, ?, ?, ?)`,
		p.Name, p.URL, p.LoginURL, p.Icon, p.CreatedAt)
	if err != nil {
		return mapErr(err)
	}
	p.ID, err = res.LastInsertId()
	return err
}

// UpdateProvider saves a provider.
func UpdateProvider(ctx context.Context, q DBTX, p *Provider) error {
	return execOne(ctx, q, `UPDATE providers SET name=?, url=?, login_url=?, icon=? WHERE id=?`, p.Name, p.URL, p.LoginURL, p.Icon, p.ID)
}

// GetProvider reads a provider.
func GetProvider(ctx context.Context, q DBTX, id int64) (*Provider, error) {
	return scanProvider(q.QueryRowContext(ctx, `SELECT `+providerCols+` FROM providers WHERE id=?`, id))
}

// ListProviders lists the providers by name.
func ListProviders(ctx context.Context, q DBTX) ([]*Provider, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+providerCols+` FROM providers ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Provider
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteProvider removes a provider; its nodes keep their billing without one.
func DeleteProvider(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM providers WHERE id=?`, id)
}

// NodeBilling is what a node costs and how much traffic it may use.
type NodeBilling struct {
	NodeID         int64
	ProviderID     *int64
	Cost           float64
	Currency       string
	CostPeriod     string // day | week | month | year
	CostEvery      int    // step of CostPeriod (>= 1)
	PaidUntil      *int64
	RemindedFor    int64
	TrafficLimit   int64 // bytes per period, 0 = none
	ResetDay       int
	TrafficCount   string // both | out | in
	OffPeriod      int64  // period start for which the limit switched the node off
	OverridePeriod int64  // the period the admin switched it back on anyway
}

const billingCols = `node_id, provider_id, cost, currency, cost_period, cost_every, paid_until, reminded_for, traffic_limit, reset_day,
	traffic_count, off_period, override_period`

func scanBilling(sc interface{ Scan(...any) error }) (*NodeBilling, error) {
	b := &NodeBilling{}
	if err := sc.Scan(&b.NodeID, &b.ProviderID, &b.Cost, &b.Currency, &b.CostPeriod, &b.CostEvery, &b.PaidUntil, &b.RemindedFor, &b.TrafficLimit,
		&b.ResetDay, &b.TrafficCount, &b.OffPeriod, &b.OverridePeriod); err != nil {
		return nil, mapErr(err)
	}
	if b.CostEvery < 1 {
		b.CostEvery = 1
	}
	return b, nil
}

// QueuePayment records all recipients and marks the due date in the same transaction.
func QueuePayment(ctx context.Context, q DBTX, nodeID, expenseID, due int64, admins []int64) error {
	if len(admins) == 0 {
		return nil
	}
	query := "UPDATE node_billing SET reminded_for=? WHERE node_id=? AND paid_until=? AND reminded_for<>?"
	clearPrevious := "DELETE FROM billing_reminders WHERE node_id=?"
	id := nodeID
	if expenseID != 0 {
		query = "UPDATE billing_expenses SET reminded_for=? WHERE id=? AND paid_until=? AND reminded_for<>?"
		clearPrevious = "DELETE FROM billing_reminders WHERE expense_id=?"
		id = expenseID
	}
	res, err := q.ExecContext(ctx, query, due, id, due, due)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := q.ExecContext(ctx, clearPrevious, id); err != nil {
		return err
	}
	for _, admin := range admins {
		if _, err := q.ExecContext(ctx, `INSERT INTO billing_reminders(admin_id,node_id,expense_id,paid_until)
			VALUES (?,nullif(?,0),nullif(?,0),?)`, admin, nodeID, expenseID, due); err != nil {
			return err
		}
	}
	return nil
}

type PaymentReminder struct {
	ID, AdminID, NodeID, ExpenseID, PaidUntil int64
	Attempts                                  int
}

func PendingPayments(ctx context.Context, q DBTX, now int64) ([]PaymentReminder, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, admin_id, coalesce(node_id,0), coalesce(expense_id,0), paid_until, attempts
		FROM billing_reminders WHERE next_attempt_at <= ? ORDER BY id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaymentReminder
	for rows.Next() {
		var r PaymentReminder
		if err := rows.Scan(&r.ID, &r.AdminID, &r.NodeID, &r.ExpenseID, &r.PaidUntil, &r.Attempts); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func RetryPaymentReminder(ctx context.Context, q DBTX, id, next int64) error {
	_, err := q.ExecContext(ctx, "UPDATE billing_reminders SET attempts=attempts+1, next_attempt_at=? WHERE id=?", next, id)
	return err
}

func FinishPaymentReminder(ctx context.Context, q DBTX, id int64) error {
	_, err := q.ExecContext(ctx, "DELETE FROM billing_reminders WHERE id=?", id)
	return err
}

// DefaultBilling is a node's billing before anything is set.
func DefaultBilling(nodeID int64) *NodeBilling {
	return &NodeBilling{NodeID: nodeID, Currency: "₽", CostPeriod: "month", CostEvery: 1, ResetDay: 1, TrafficCount: "both"}
}

// GetNodeBilling reads a node's billing (the default when none is stored).
func GetNodeBilling(ctx context.Context, q DBTX, nodeID int64) (*NodeBilling, error) {
	b, err := scanBilling(q.QueryRowContext(ctx, `SELECT `+billingCols+` FROM node_billing WHERE node_id=?`, nodeID))
	if errors.Is(err, ErrNotFound) {
		return DefaultBilling(nodeID), nil
	}
	return b, err
}

// ListNodeBilling reads the billing of every node that has one, by node id.
func ListNodeBilling(ctx context.Context, q DBTX) (map[int64]*NodeBilling, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+billingCols+` FROM node_billing`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*NodeBilling{}
	for rows.Next() {
		b, err := scanBilling(rows)
		if err != nil {
			return nil, err
		}
		out[b.NodeID] = b
	}
	return out, rows.Err()
}

// SaveNodeBilling stores a node's billing.
func SaveNodeBilling(ctx context.Context, q DBTX, b *NodeBilling) error {
	every := max(b.CostEvery, 1)
	_, err := q.ExecContext(ctx, `INSERT INTO node_billing (`+billingCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET provider_id=excluded.provider_id, cost=excluded.cost, currency=excluded.currency,
		cost_period=excluded.cost_period, cost_every=excluded.cost_every, paid_until=excluded.paid_until, reminded_for=excluded.reminded_for,
		traffic_limit=excluded.traffic_limit, reset_day=excluded.reset_day, traffic_count=excluded.traffic_count,
		off_period=excluded.off_period, override_period=excluded.override_period`,
		b.NodeID, b.ProviderID, b.Cost, b.Currency, b.CostPeriod, every, b.PaidUntil, b.RemindedFor, b.TrafficLimit, b.ResetDay,
		b.TrafficCount, b.OffPeriod, b.OverridePeriod)
	return mapErr(err)
}

// BillingExpense is a custom infrastructure expense (domains, storage, extra IPs, etc.).
type BillingExpense struct {
	ID          int64
	Name        string
	ProviderID  *int64
	Cost        float64
	Currency    string
	CostPeriod  string // day | week | month | year
	CostEvery   int
	PaidUntil   *int64
	RemindedFor int64
	Note        string
	CreatedAt   int64
}

const expenseCols = `id, name, provider_id, cost, currency, cost_period, cost_every, paid_until, reminded_for, note, created_at`

func scanExpense(sc interface{ Scan(...any) error }) (*BillingExpense, error) {
	e := &BillingExpense{}
	if err := sc.Scan(&e.ID, &e.Name, &e.ProviderID, &e.Cost, &e.Currency, &e.CostPeriod, &e.CostEvery,
		&e.PaidUntil, &e.RemindedFor, &e.Note, &e.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	if e.CostEvery < 1 {
		e.CostEvery = 1
	}
	return e, nil
}

// CreateBillingExpense inserts a custom billing expense.
func CreateBillingExpense(ctx context.Context, q DBTX, e *BillingExpense) error {
	e.CreatedAt = unix()
	every := max(e.CostEvery, 1)
	res, err := q.ExecContext(ctx, `INSERT INTO billing_expenses (name, provider_id, cost, currency, cost_period, cost_every, paid_until, reminded_for, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Name, e.ProviderID, e.Cost, e.Currency, e.CostPeriod, every, e.PaidUntil, e.RemindedFor, e.Note, e.CreatedAt)
	if err != nil {
		return mapErr(err)
	}
	e.ID, err = res.LastInsertId()
	return err
}

// UpdateBillingExpense updates a custom billing expense.
func UpdateBillingExpense(ctx context.Context, q DBTX, e *BillingExpense) error {
	every := max(e.CostEvery, 1)
	return execOne(ctx, q, `UPDATE billing_expenses SET name=?, provider_id=?, cost=?, currency=?, cost_period=?, cost_every=?, paid_until=?, reminded_for=?, note=? WHERE id=?`,
		e.Name, e.ProviderID, e.Cost, e.Currency, e.CostPeriod, every, e.PaidUntil, e.RemindedFor, e.Note, e.ID)
}

// GetBillingExpense reads one custom billing expense.
func GetBillingExpense(ctx context.Context, q DBTX, id int64) (*BillingExpense, error) {
	return scanExpense(q.QueryRowContext(ctx, `SELECT `+expenseCols+` FROM billing_expenses WHERE id=?`, id))
}

// ListBillingExpenses lists custom billing expenses sorted by name.
func ListBillingExpenses(ctx context.Context, q DBTX) ([]*BillingExpense, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+expenseCols+` FROM billing_expenses ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*BillingExpense
	for rows.Next() {
		e, err := scanExpense(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteBillingExpense removes a custom billing expense.
func DeleteBillingExpense(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM billing_expenses WHERE id=?`, id)
}

// SetNodeEnabled switches a node on or off.
func SetNodeEnabled(ctx context.Context, q DBTX, id int64, on bool) error {
	return execOne(ctx, q, `UPDATE nodes SET enabled=? WHERE id=?`, on, id)
}

// AddIfaceTraffic adds bytes that went through a node's network interface in the hour of ts.
func AddIfaceTraffic(ctx context.Context, q DBTX, nodeID, ts, rx, tx int64) error {
	_, err := q.ExecContext(ctx, `INSERT INTO node_iface_hourly (node_id, hour, rx, tx) VALUES (?, ?, ?, ?)
		ON CONFLICT (node_id, hour) DO UPDATE SET rx = rx + excluded.rx, tx = tx + excluded.tx`, nodeID, Hour(ts), rx, tx)
	return err
}

// IfaceTraffic sums a node's interface traffic since from (an hour boundary).
func IfaceTraffic(ctx context.Context, q DBTX, nodeID, from int64) (rx, tx int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT coalesce(sum(rx), 0), coalesce(sum(tx), 0) FROM node_iface_hourly WHERE node_id=? AND hour >= ?`,
		nodeID, Hour(from)).Scan(&rx, &tx)
	return rx, tx, err
}

// LastMetricsAt is the time of a node's latest metrics sample before ts (0 = none).
func LastMetricsAt(ctx context.Context, q DBTX, nodeID, ts int64) (int64, error) {
	var at sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT max(ts) FROM node_metrics WHERE node_id=? AND ts < ?`, nodeID, ts).Scan(&at)
	return at.Int64, err
}
