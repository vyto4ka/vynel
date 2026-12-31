package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// Group is an internal squad: a set of access rules.
type Group struct {
	ID          int64
	Name        string
	Description string
	Sort        int64
	CreatedAt   int64
}

// Access kinds (docs/INBOUNDS.md §1.5).
const (
	AccessNodeInbound     = "node_inbound"
	AccessProfile         = "profile"
	AccessNode            = "node"
	AccessNodeExclude     = "node_exclude"     // excludes all inbounds of a node from broader rules of the same group
	AccessAll             = "all"              // every inbound, cascade and balancer, those added later too (ref 0)
	AccessEverything      = "all_everything"   // every inbound, cascade, balancer and external subscription, those added later too (ref 0)
	AccessXrayTemplate    = "xray_template"    // all inbounds of nodes applied from template (RefKey = templateId)
	AccessTemplateInbound = "template_inbound" // one inbound tag across nodes applied from template (RefKey = templateId:tag)
)

// AccessRule grants a group access to inbounds.
type AccessRule struct {
	ID      int64
	GroupID int64
	Kind    string
	RefID   int64
	RefKey  string
}

// CreateGroup inserts a group.
func CreateGroup(ctx context.Context, q DBTX, g *Group) error {
	g.CreatedAt = unix()
	res, err := q.ExecContext(ctx, `INSERT INTO groups (name, description, sort, created_at) VALUES (?, ?, ?, ?)`, g.Name, g.Description, g.Sort, g.CreatedAt)
	if err != nil {
		return mapErr(err)
	}
	g.ID, err = res.LastInsertId()
	return err
}

// UpdateGroup saves a group.
func UpdateGroup(ctx context.Context, q DBTX, g *Group) error {
	return execOne(ctx, q, `UPDATE groups SET name=?, description=?, sort=? WHERE id=?`, g.Name, g.Description, g.Sort, g.ID)
}

// GetGroup loads a group by id.
func GetGroup(ctx context.Context, q DBTX, id int64) (*Group, error) {
	g := &Group{}
	err := q.QueryRowContext(ctx, `SELECT id, name, description, sort, created_at FROM groups WHERE id=?`, id).
		Scan(&g.ID, &g.Name, &g.Description, &g.Sort, &g.CreatedAt)
	return g, mapErr(err)
}

// GetGroupByName loads a group by name.
func GetGroupByName(ctx context.Context, q DBTX, name string) (*Group, error) {
	g := &Group{}
	err := q.QueryRowContext(ctx, `SELECT id, name, description, sort, created_at FROM groups WHERE name=?`, name).
		Scan(&g.ID, &g.Name, &g.Description, &g.Sort, &g.CreatedAt)
	return g, mapErr(err)
}

// ListGroups returns all groups.
func ListGroups(ctx context.Context, q DBTX) ([]*Group, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, description, sort, created_at FROM groups ORDER BY sort, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Group
	for rows.Next() {
		g := &Group{}
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.Sort, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteGroup removes a group (memberships and rules cascade).
func DeleteGroup(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM groups WHERE id=?`, id)
}

// AddAccessRule adds a rule; adding an existing rule is a no-op.
func AddAccessRule(ctx context.Context, q DBTX, r *AccessRule) error {
	err := q.QueryRowContext(ctx, `INSERT INTO group_access (group_id, kind, ref_id, ref_key) VALUES (?, ?, ?, ?)
		ON CONFLICT (group_id, kind, ref_id, ref_key) DO UPDATE SET kind=excluded.kind RETURNING id`,
		r.GroupID, r.Kind, r.RefID, r.RefKey).Scan(&r.ID)
	return mapErr(err)
}

// RemoveAccessRule deletes a rule with integer ref_id (and empty ref_key).
func RemoveAccessRule(ctx context.Context, q DBTX, groupID int64, kind string, refID int64) error {
	return RemoveAccessRuleFull(ctx, q, groupID, kind, refID, "")
}

// RemoveAccessRuleFull deletes a rule matching (groupID, kind, refID, refKey).
func RemoveAccessRuleFull(ctx context.Context, q DBTX, groupID int64, kind string, refID int64, refKey string) error {
	return execOne(ctx, q, `DELETE FROM group_access WHERE group_id=? AND kind=? AND ref_id=? AND ref_key=?`, groupID, kind, refID, refKey)
}

// ListAccessRules returns rules of one group (0 = all groups).
func ListAccessRules(ctx context.Context, q DBTX, groupID int64) ([]*AccessRule, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, group_id, kind, ref_id, ref_key FROM group_access WHERE (?=0 OR group_id=?) ORDER BY id`, groupID, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*AccessRule
	for rows.Next() {
		r := &AccessRule{}
		if err := rows.Scan(&r.ID, &r.GroupID, &r.Kind, &r.RefID, &r.RefKey); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteAccessRulesByRef removes rules pointing at a deleted integer object.
func DeleteAccessRulesByRef(ctx context.Context, q DBTX, kind string, refID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM group_access WHERE kind=? AND ref_id=?`, kind, refID)
	return err
}

// DeleteAccessRulesByTemplate removes rules pointing at a deleted Xray template id.
func DeleteAccessRulesByTemplate(ctx context.Context, q DBTX, templateID string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM group_access WHERE (kind='xray_template' AND ref_key=?) OR (kind='template_inbound' AND instr(ref_key, ? || ':') = 1)`,
		templateID, templateID)
	return err
}

// UserTemplate is a preset for new users.
type UserTemplate struct {
	ID                int64
	Name              string
	IsDefault         bool
	ExpireMonths      int
	ExpireDays        int
	TrafficLimitBytes *int64
	ResetStrategy     string
	HWIDLimit         *int64
	ClientType        string
	GroupIDs          []int64
	Note              string
	Grants            []TemplateGrant // cascades and merged subscriptions a new user gets
	CreatedAt         int64
}

// TemplateGrant is a cascade or a merged subscription a template gives.
type TemplateGrant struct {
	Kind  string `json:"kind"` // GrantCascade or GrantExternal
	RefID int64  `json:"refId"`
}

const userTemplateCols = `id, name, is_default, expire_months, expire_days, traffic_limit_bytes, reset_strategy, hwid_limit, client_type, group_ids, note, created_at, grants`

func scanUserTemplate(sc interface{ Scan(...any) error }) (*UserTemplate, error) {
	t := &UserTemplate{}
	var limit, hwid sql.NullInt64
	var groups, grants string
	if err := sc.Scan(&t.ID, &t.Name, &t.IsDefault, &t.ExpireMonths, &t.ExpireDays, &limit, &t.ResetStrategy, &hwid, &t.ClientType, &groups, &t.Note, &t.CreatedAt,
		&grants); err != nil {
		return nil, mapErr(err)
	}
	t.TrafficLimitBytes, t.HWIDLimit = ptrInt(limit), ptrInt(hwid)
	_ = json.Unmarshal([]byte(groups), &t.GroupIDs)
	_ = json.Unmarshal([]byte(grants), &t.Grants)
	if t.Grants == nil {
		t.Grants = []TemplateGrant{}
	}
	return t, nil
}

func clearDefaultTemplate(ctx context.Context, q DBTX, t *UserTemplate) error {
	if !t.IsDefault {
		return nil
	}
	_, err := q.ExecContext(ctx, `UPDATE user_templates SET is_default=0 WHERE id != ?`, t.ID)
	return err
}

// CreateUserTemplate inserts a template; a new default unsets the previous one.
func CreateUserTemplate(ctx context.Context, q DBTX, t *UserTemplate) error {
	t.CreatedAt = unix()
	if t.GroupIDs == nil {
		t.GroupIDs = []int64{}
	}
	if t.Grants == nil {
		t.Grants = []TemplateGrant{}
	}
	res, err := q.ExecContext(ctx, `INSERT INTO user_templates (name, is_default, expire_months, expire_days, traffic_limit_bytes, reset_strategy, hwid_limit, client_type, group_ids, note, created_at, grants)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.Name, t.IsDefault, t.ExpireMonths, t.ExpireDays, nullInt(t.TrafficLimitBytes), t.ResetStrategy,
		nullInt(t.HWIDLimit), t.ClientType, toJSON(t.GroupIDs), t.Note, t.CreatedAt, toJSON(t.Grants))
	if err != nil {
		return mapErr(err)
	}
	if t.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	return clearDefaultTemplate(ctx, q, t)
}

// UpdateUserTemplate saves a template.
func UpdateUserTemplate(ctx context.Context, q DBTX, t *UserTemplate) error {
	if t.GroupIDs == nil {
		t.GroupIDs = []int64{}
	}
	if t.Grants == nil {
		t.Grants = []TemplateGrant{}
	}
	if err := execOne(ctx, q, `UPDATE user_templates SET name=?, is_default=?, expire_months=?, expire_days=?, traffic_limit_bytes=?, reset_strategy=?, hwid_limit=?, client_type=?, group_ids=?, note=?,
		grants=? WHERE id=?`, t.Name, t.IsDefault, t.ExpireMonths, t.ExpireDays, nullInt(t.TrafficLimitBytes), t.ResetStrategy, nullInt(t.HWIDLimit),
		t.ClientType, toJSON(t.GroupIDs), t.Note, toJSON(t.Grants), t.ID); err != nil {
		return err
	}
	return clearDefaultTemplate(ctx, q, t)
}

// GetUserTemplate loads a template by id; id 0 returns the default template.
func GetUserTemplate(ctx context.Context, q DBTX, id int64) (*UserTemplate, error) {
	if id == 0 {
		return scanUserTemplate(q.QueryRowContext(ctx, `SELECT `+userTemplateCols+` FROM user_templates WHERE is_default=1`))
	}
	return scanUserTemplate(q.QueryRowContext(ctx, `SELECT `+userTemplateCols+` FROM user_templates WHERE id=?`, id))
}

// GetUserTemplateByName loads a template by name.
func GetUserTemplateByName(ctx context.Context, q DBTX, name string) (*UserTemplate, error) {
	return scanUserTemplate(q.QueryRowContext(ctx, `SELECT `+userTemplateCols+` FROM user_templates WHERE name=?`, name))
}

// ListUserTemplates returns all templates.
func ListUserTemplates(ctx context.Context, q DBTX) ([]*UserTemplate, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+userTemplateCols+` FROM user_templates ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*UserTemplate
	for rows.Next() {
		t, err := scanUserTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteUserTemplate removes a template.
func DeleteUserTemplate(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM user_templates WHERE id=?`, id)
}

// User statuses (docs/ARCHITECTURE.md §7.2).
const (
	StatusActive   = "active"
	StatusDisabled = "disabled"
	StatusLimited  = "limited"
	StatusExpired  = "expired"
)

// User is a VPN user.
type User struct {
	ID                int64
	Username          string
	UUID              string
	SubToken          string
	Disabled          bool
	Status            string
	ExpireAt          *int64
	TrafficLimitBytes *int64
	TrafficUsedBytes  int64
	LifetimeUsedBytes int64
	ResetStrategy     string
	LastResetAt       *int64
	HWIDLimit         *int64
	HWIDOff           bool   // no HWID check for this user
	IPLimit           *int64 // addresses at once; nil = the default, 0 = unlimited
	ClientType        string
	TemplateID        *int64
	TelegramID        *int64
	ExternalID        *string
	Note              string
	OnlineAt          *int64
	CreatedBy         string
	CreatedAt         int64
	UpdatedAt         int64
	SubLastAt         *int64
	SubLastUA         string
}

const userCols = `id, username, uuid, sub_token, disabled, status, expire_at, traffic_limit_bytes, traffic_used_bytes, lifetime_used_bytes,
	reset_strategy, last_reset_at, hwid_limit, client_type, template_id, telegram_id, external_id, note, online_at, created_by, created_at, updated_at,
	sub_last_at, sub_last_ua, hwid_off, ip_limit`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var expire, limit, reset, hwid, tpl, tg, online, subAt, ipLimit sql.NullInt64
	var ext sql.NullString
	if err := sc.Scan(&u.ID, &u.Username, &u.UUID, &u.SubToken, &u.Disabled, &u.Status, &expire, &limit, &u.TrafficUsedBytes, &u.LifetimeUsedBytes,
		&u.ResetStrategy, &reset, &hwid, &u.ClientType, &tpl, &tg, &ext, &u.Note, &online, &u.CreatedBy, &u.CreatedAt, &u.UpdatedAt,
		&subAt, &u.SubLastUA, &u.HWIDOff, &ipLimit); err != nil {
		return nil, mapErr(err)
	}
	u.SubLastAt, u.IPLimit = ptrInt(subAt), ptrInt(ipLimit)
	u.ExpireAt, u.TrafficLimitBytes, u.LastResetAt, u.HWIDLimit = ptrInt(expire), ptrInt(limit), ptrInt(reset), ptrInt(hwid)
	u.TemplateID, u.TelegramID, u.OnlineAt, u.ExternalID = ptrInt(tpl), ptrInt(tg), ptrInt(online), ptrStr(ext)
	return u, nil
}

// CreateUser inserts a user.
func CreateUser(ctx context.Context, q DBTX, u *User) error {
	now := unix()
	u.CreatedAt, u.UpdatedAt = now, now
	res, err := q.ExecContext(ctx, `INSERT INTO users (id, username, uuid, sub_token, disabled, status, expire_at, traffic_limit_bytes, traffic_used_bytes, lifetime_used_bytes,
		reset_strategy, hwid_limit, hwid_off, client_type, template_id, telegram_id, external_id, note, created_by, created_at, updated_at, ip_limit)
		VALUES ((SELECT last_id + 1 FROM user_sequence), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Username, u.UUID, u.SubToken, u.Disabled, u.Status, nullInt(u.ExpireAt), nullInt(u.TrafficLimitBytes), u.TrafficUsedBytes, u.LifetimeUsedBytes,
		u.ResetStrategy, nullInt(u.HWIDLimit), u.HWIDOff, u.ClientType, nullInt(u.TemplateID), nullInt(u.TelegramID), nullStr(u.ExternalID), u.Note, u.CreatedBy, now, now, nullInt(u.IPLimit))
	if err != nil {
		return mapErr(err)
	}
	u.ID, err = res.LastInsertId()
	return err
}

// UpdateUser saves all editable user fields (not traffic counters).
func UpdateUser(ctx context.Context, q DBTX, u *User) error {
	u.UpdatedAt = unix()
	return execOne(ctx, q, `UPDATE users SET username=?, uuid=?, sub_token=?, disabled=?, status=?, expire_at=?, traffic_limit_bytes=?, traffic_used_bytes=?,
		reset_strategy=?, last_reset_at=?, hwid_limit=?, hwid_off=?, client_type=?, telegram_id=?, external_id=?, note=?, updated_at=?, ip_limit=? WHERE id=?`,
		u.Username, u.UUID, u.SubToken, u.Disabled, u.Status, nullInt(u.ExpireAt), nullInt(u.TrafficLimitBytes), u.TrafficUsedBytes,
		u.ResetStrategy, nullInt(u.LastResetAt), nullInt(u.HWIDLimit), u.HWIDOff, u.ClientType, nullInt(u.TelegramID), nullStr(u.ExternalID), u.Note, u.UpdatedAt,
		nullInt(u.IPLimit), u.ID)
}

// ActiveUUIDs returns id → UUID of every active user.
func ActiveUUIDs(ctx context.Context, q DBTX) (map[int64]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, uuid FROM users WHERE status='active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var uuid string
		if err := rows.Scan(&id, &uuid); err != nil {
			return nil, err
		}
		out[id] = uuid
	}
	return out, rows.Err()
}

// UserIPLimits returns the users with their own limit of addresses.
func UserIPLimits(ctx context.Context, q DBTX) (map[int64]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, ip_limit FROM users WHERE ip_limit IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = int(n)
	}
	return out, rows.Err()
}

// SetUserStatus changes only the status.
func SetUserStatus(ctx context.Context, q DBTX, id int64, status string) error {
	return execOne(ctx, q, `UPDATE users SET status=?, updated_at=? WHERE id=?`, status, unix(), id)
}

// GetUser loads a user by id.
func GetUser(ctx context.Context, q DBTX, id int64) (*User, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id=?`, id))
}

// GetUserBySubToken loads a user by subscription token.
func GetUserBySubToken(ctx context.Context, q DBTX, token string) (*User, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE sub_token=?`, token))
}

// TouchSubscription records the last subscription fetch.
func TouchSubscription(ctx context.Context, q DBTX, id, ts int64, ua string) error {
	_, err := q.ExecContext(ctx, `UPDATE users SET sub_last_at=?, sub_last_ua=? WHERE id=?`, ts, ua, id)
	return err
}

// GetUserByUsername loads a user by username.
func GetUserByUsername(ctx context.Context, q DBTX, username string) (*User, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username=?`, username))
}

// GetUserByUUID loads a user by uuid.
func GetUserByUUID(ctx context.Context, q DBTX, uuid string) (*User, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE uuid=?`, uuid))
}

// UserFilter narrows ListUsers.
type UserFilter struct {
	Status       string  // '' = any
	Search       string  // substring of username or note
	GroupID      *int64  // member of this group
	TelegramID   *int64  // exactly this Telegram account
	ExternalID   *string // exactly this id in the other system
	OnlineSince  *int64  // online_at >= this unix timestamp
	ExpiringFrom *int64  // active users with expire_at > ExpiringFrom (used with ExpiringTo)
	ExpiringTo   *int64  // active users with expire_at <= ExpiringTo
	Sort         string  // a key of userSorts; '' = by id
	Desc         bool
	Limit        int
	Offset       int
}

// userSorts are the columns the users table sorts by. "Never" sorts last going up: no end date
// after every date, never online before everyone.
var userSorts = map[string][2]string{
	"username": {"username COLLATE NOCASE", "username COLLATE NOCASE DESC"},
	"status": {"CASE status WHEN 'active' THEN 0 WHEN 'limited' THEN 1 WHEN 'expired' THEN 2 ELSE 3 END",
		"CASE status WHEN 'active' THEN 0 WHEN 'limited' THEN 1 WHEN 'expired' THEN 2 ELSE 3 END DESC"},
	"traffic": {"traffic_used_bytes", "traffic_used_bytes DESC"},
	"expire":  {"expire_at IS NULL, expire_at", "expire_at IS NULL DESC, expire_at DESC"},
	"groups": {"(SELECT min(g.name) FROM user_groups ug JOIN groups g ON g.id = ug.group_id WHERE ug.user_id = users.id) IS NULL, " +
		"(SELECT min(g.name) FROM user_groups ug JOIN groups g ON g.id = ug.group_id WHERE ug.user_id = users.id)",
		"(SELECT min(g.name) FROM user_groups ug JOIN groups g ON g.id = ug.group_id WHERE ug.user_id = users.id) DESC"},
	"online":  {"online_at IS NOT NULL, online_at", "online_at IS NULL, online_at DESC"},
	"created": {"created_at", "created_at DESC"},
}

func (f UserFilter) order() string {
	s, ok := userSorts[f.Sort]
	if !ok {
		return "id"
	}
	if f.Desc {
		return s[1] + ", id DESC"
	}
	return s[0] + ", id"
}

func (f UserFilter) where() (string, []any) {
	where, args := []string{"1=1"}, []any{}
	if f.Status != "" {
		where, args = append(where, "status=?"), append(args, f.Status)
	}
	if f.Search != "" {
		where = append(where, "(username LIKE ? OR note LIKE ?)")
		like := "%" + f.Search + "%"
		args = append(args, like, like)
	}
	if f.GroupID != nil {
		where, args = append(where, "id IN (SELECT user_id FROM user_groups WHERE group_id=?)"), append(args, *f.GroupID)
	}
	if f.TelegramID != nil {
		where, args = append(where, "telegram_id=?"), append(args, *f.TelegramID)
	}
	if f.ExternalID != nil {
		where, args = append(where, "external_id=?"), append(args, *f.ExternalID)
	}
	if f.OnlineSince != nil {
		where, args = append(where, "online_at IS NOT NULL AND online_at >= ?"), append(args, *f.OnlineSince)
	}
	if f.ExpiringTo != nil {
		if f.ExpiringFrom != nil {
			where = append(where, "status=? AND expire_at IS NOT NULL AND expire_at > ? AND expire_at <= ?")
			args = append(args, StatusActive, *f.ExpiringFrom, *f.ExpiringTo)
		} else {
			where = append(where, "status=? AND expire_at IS NOT NULL AND expire_at <= ?")
			args = append(args, StatusActive, *f.ExpiringTo)
		}
	}
	return strings.Join(where, " AND "), args
}

// CountUsers counts users matching the filter (Limit and Offset ignored).
func CountUsers(ctx context.Context, q DBTX, f UserFilter) (int, error) {
	where, args := f.where()
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE `+where, args...).Scan(&n)
	return n, err
}

// UsersGroups returns user id → its groups for the given users (one query).
func UsersGroups(ctx context.Context, q DBTX, ids []int64) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT user_id, group_id FROM user_groups WHERE user_id IN (SELECT value FROM json_each(?))
		ORDER BY user_id, group_id`, toJSON(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u, g int64
		if err := rows.Scan(&u, &g); err != nil {
			return nil, err
		}
		out[u] = append(out[u], g)
	}
	return out, rows.Err()
}

// ListUsers returns users matching the filter.
func ListUsers(ctx context.Context, q DBTX, f UserFilter) ([]*User, error) {
	whereSQL, args := f.where()
	limit := f.Limit
	if limit <= 0 {
		limit = -1
	}
	args = append(args, limit, f.Offset)
	rows, err := q.QueryContext(ctx, `SELECT `+userCols+` FROM users WHERE `+whereSQL+` ORDER BY `+f.order()+` LIMIT ? OFFSET ?`, args...)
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

// DeleteUser removes a user.
func DeleteUser(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM users WHERE id=?`, id)
}

// SetUserGroups replaces a user's group memberships.
func SetUserGroups(ctx context.Context, q DBTX, userID int64, groupIDs []int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM user_groups WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, g := range groupIDs {
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO user_groups (user_id, group_id) VALUES (?, ?)`, userID, g); err != nil {
			return mapErr(err)
		}
	}
	return nil
}

// UserGroupIDs returns a user's groups.
func UserGroupIDs(ctx context.Context, q DBTX, userID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT group_id FROM user_groups WHERE user_id=? ORDER BY group_id`, userID)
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

// ActiveMember is an active user with one of its groups (used to build desired node state).
type ActiveMember struct {
	UserID  int64
	UUID    string
	GroupID int64
}

// ListActiveMembers returns (active user, group) pairs.
func ListActiveMembers(ctx context.Context, q DBTX) ([]ActiveMember, error) {
	rows, err := q.QueryContext(ctx, `SELECT u.id, u.uuid, ug.group_id FROM users u JOIN user_groups ug ON ug.user_id = u.id
		WHERE u.status='active' ORDER BY u.id, ug.group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActiveMember
	for rows.Next() {
		var m ActiveMember
		if err := rows.Scan(&m.UserID, &m.UUID, &m.GroupID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GroupMemberCounts returns group id -> number of users in it.
func GroupMemberCounts(ctx context.Context, q DBTX) (map[int64]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT group_id, count(*) FROM user_groups GROUP BY group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var g int64
		var n int
		if err := rows.Scan(&g, &n); err != nil {
			return nil, err
		}
		out[g] = n
	}
	return out, rows.Err()
}

// ListUsersByIDs loads users whose ids are in ids.
func ListUsersByIDs(ctx context.Context, q DBTX, ids []int64) ([]*User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT `+userCols+` FROM users WHERE id IN (SELECT value FROM json_each(?))`, toJSON(ids))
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

// GroupMemberUserIDs returns distinct user ids that belong to at least one of groupIDs.
func GroupMemberUserIDs(ctx context.Context, q DBTX, groupIDs []int64) ([]int64, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT user_id FROM user_groups WHERE group_id IN (SELECT value FROM json_each(?)) ORDER BY user_id`, toJSON(groupIDs))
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
