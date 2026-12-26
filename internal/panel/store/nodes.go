package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Node is a server running the agent.
type Node struct {
	ID                      int64
	Name                    string
	Code                    string
	Country                 string
	Domain                  string
	DecoyPath               string // custom decoy HTML file or directory on the node's server; "" = built-in
	BaseConfigID            *int64
	Tags                    []string
	Local                   bool
	Enabled                 bool
	Manual                  bool // the panel manages only Xray; nginx and the network are the admin's
	CertSerial              string
	AgentVersion            string
	XrayVersion             string
	LastSeenAt              *int64
	DesiredRevision         int64
	DesiredHash             string
	AppliedHash             string
	LastError               string
	Sort                    int64
	CreatedAt               int64
	UpdatedAt               int64
	RequirementsConfirmedAt int64 // when the admin confirmed the node's wizard requirements; 0 = not yet
	StatsEpoch              string
	StatsSeq                int64
	Warnings                []string
	CaddyVersion            string
	NginxVersion            string
	Capabilities            []string // what the agent understands beyond the original protocol ("nginx")
	PeerIPs                 []string // addresses the node connected to the gateway from, newest first
}

// Can reports whether the node's agent has a capability.
func (n *Node) Can(capability string) bool {
	for _, c := range n.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

const nodeCols = `id, name, code, country, domain, decoy_path, base_config_id, tags, local, enabled, manual, cert_serial,
	agent_version, xray_version, last_seen_at, desired_revision, desired_hash, applied_hash, last_error, sort,
	created_at, updated_at, requirements_confirmed_at, stats_epoch, stats_seq, warnings, caddy_version, nginx_version, capabilities, peer_ips`

func scanNode(sc interface{ Scan(...any) error }) (*Node, error) {
	n := &Node{}
	var base, seen sql.NullInt64
	var tags, warnings, caps, peers string
	err := sc.Scan(&n.ID, &n.Name, &n.Code, &n.Country, &n.Domain, &n.DecoyPath, &base, &tags, &n.Local, &n.Enabled, &n.Manual, &n.CertSerial,
		&n.AgentVersion, &n.XrayVersion, &seen, &n.DesiredRevision, &n.DesiredHash, &n.AppliedHash, &n.LastError, &n.Sort,
		&n.CreatedAt, &n.UpdatedAt, &n.RequirementsConfirmedAt, &n.StatsEpoch, &n.StatsSeq, &warnings, &n.CaddyVersion, &n.NginxVersion, &caps, &peers)
	if err != nil {
		return nil, mapErr(err)
	}
	n.BaseConfigID, n.LastSeenAt = ptrInt(base), ptrInt(seen)
	_ = json.Unmarshal([]byte(tags), &n.Tags)
	_ = json.Unmarshal([]byte(warnings), &n.Warnings)
	_ = json.Unmarshal([]byte(caps), &n.Capabilities)
	_ = json.Unmarshal([]byte(peers), &n.PeerIPs)
	return n, nil
}

// CreateNode inserts a node and sets n.ID.
func CreateNode(ctx context.Context, q DBTX, n *Node) error {
	now := unix()
	n.CreatedAt, n.UpdatedAt = now, now
	if n.Tags == nil {
		n.Tags = []string{}
	}
	res, err := q.ExecContext(ctx, `INSERT INTO nodes (id, name, code, country, domain, decoy_path, base_config_id, tags, local, enabled, manual, sort, created_at, updated_at)
		VALUES ((SELECT last_id + 1 FROM node_sequence), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.Name, n.Code, n.Country, n.Domain, n.DecoyPath, nullInt(n.BaseConfigID), toJSON(n.Tags), n.Local, n.Enabled, n.Manual, n.Sort, now, now)
	if err != nil {
		return mapErr(err)
	}
	n.ID, err = res.LastInsertId()
	return err
}

// UpdateNode saves the editable fields.
func UpdateNode(ctx context.Context, q DBTX, n *Node) error {
	n.UpdatedAt = unix()
	if n.Tags == nil {
		n.Tags = []string{}
	}
	return execOne(ctx, q, `UPDATE nodes SET name=?, code=?, country=?, domain=?, decoy_path=?, base_config_id=?, tags=?, enabled=?, manual=?, sort=?, updated_at=?
		WHERE id=?`, n.Name, n.Code, n.Country, n.Domain, n.DecoyPath, nullInt(n.BaseConfigID), toJSON(n.Tags), n.Enabled, n.Manual, n.Sort, n.UpdatedAt, n.ID)
}

// GetNode loads a node by id.
func GetNode(ctx context.Context, q DBTX, id int64) (*Node, error) {
	return scanNode(q.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id=?`, id))
}

// GetLocalNode loads the panel's local node, if one exists.
func GetLocalNode(ctx context.Context, q DBTX) (*Node, error) {
	return scanNode(q.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE local=1 ORDER BY id LIMIT 1`))
}

// GetNodeByCode loads a node by its code.
func GetNodeByCode(ctx context.Context, q DBTX, code string) (*Node, error) {
	return scanNode(q.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE code=?`, code))
}

// GetNodeByCertSerial finds the node owning a client certificate.
func GetNodeByCertSerial(ctx context.Context, q DBTX, serial string) (*Node, error) {
	if serial == "" {
		return nil, ErrNotFound
	}
	return scanNode(q.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE cert_serial=?`, serial))
}

// ListNodes returns all nodes ordered for display.
func ListNodes(ctx context.Context, q DBTX) ([]*Node, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY sort, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteNode removes a node and (by cascade) its inbounds, addresses and tokens.
func DeleteNode(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `DELETE FROM nodes WHERE id=?`, id)
}

// SetNodeCert stores the serial of the node's current client certificate (” revokes).
func SetNodeCert(ctx context.Context, q DBTX, id int64, serial string) error {
	return execOne(ctx, q, `UPDATE nodes SET cert_serial=?, updated_at=? WHERE id=?`, serial, unix(), id)
}

// RevokeNodeCredentials clears the node's certificate serial, remembered gateway peer IPs and
// unused install tokens, optionally disabling the node as well.
func RevokeNodeCredentials(ctx context.Context, q DBTX, id int64, disable bool) error {
	if err := execOne(ctx, q, `UPDATE nodes SET cert_serial='', peer_ips='[]', enabled=CASE WHEN ? THEN 0 ELSE enabled END, updated_at=? WHERE id=?`,
		disable, unix(), id); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM node_install_tokens WHERE node_id=? AND used_at IS NULL`, id)
	return mapErr(err)
}

// SetNodeDesired records the latest desired state hash and revision.
func SetNodeDesired(ctx context.Context, q DBTX, id, revision int64, hash string) error {
	return execOne(ctx, q, `UPDATE nodes SET desired_revision=?, desired_hash=? WHERE id=?`, revision, hash, id)
}

// SetNodeManual turns the node's manual mode on or off (manual: the panel manages only Xray).
func SetNodeManual(ctx context.Context, q DBTX, id int64, manual bool) error {
	return execOne(ctx, q, `UPDATE nodes SET manual=? WHERE id=?`, manual, id)
}

// SetNodeBaseConfig links a node to a custom base config (nil = inherit the default one).
func SetNodeBaseConfig(ctx context.Context, q DBTX, id int64, baseConfigID *int64) error {
	return execOne(ctx, q, `UPDATE nodes SET base_config_id=?, updated_at=? WHERE id=?`, nullInt(baseConfigID), unix(), id)
}

// SetNodeRequirementsConfirmed marks the node's wizard requirements confirmed (ts = 0 unconfirms).
func SetNodeRequirementsConfirmed(ctx context.Context, q DBTX, id, ts int64) error {
	return execOne(ctx, q, `UPDATE nodes SET requirements_confirmed_at=? WHERE id=?`, ts, id)
}

// NodeRuntime is what the gateway learns from a connected agent.
type NodeRuntime struct {
	AgentVersion string
	XrayVersion  string
	AppliedHash  string
	LastError    string
}

// SetNodeRuntime updates live fields reported by the agent.
func SetNodeRuntime(ctx context.Context, q DBTX, id int64, rt NodeRuntime) error {
	return execOne(ctx, q, `UPDATE nodes SET agent_version=?, xray_version=?, applied_hash=?, last_error=?, last_seen_at=? WHERE id=?`,
		rt.AgentVersion, rt.XrayVersion, rt.AppliedHash, rt.LastError, unix(), id)
}

// NodeFacts are host facts reported in Hello.
type NodeFacts struct {
	CaddyVersion string
	NginxVersion string
	Warnings     []string
	Capabilities []string
}

// SetNodeFacts stores host facts reported in Hello.
func SetNodeFacts(ctx context.Context, q DBTX, id int64, f NodeFacts) error {
	if f.Warnings == nil {
		f.Warnings = []string{}
	}
	if f.Capabilities == nil {
		f.Capabilities = []string{}
	}
	return execOne(ctx, q, `UPDATE nodes SET caddy_version=?, nginx_version=?, warnings=?, capabilities=? WHERE id=?`,
		f.CaddyVersion, f.NginxVersion, toJSON(f.Warnings), toJSON(f.Capabilities), id)
}

// AddNodePeerIP remembers an address the node connected from (the last four, newest first).
func AddNodePeerIP(ctx context.Context, q DBTX, id int64, ip string) error {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT peer_ips FROM nodes WHERE id=?`, id).Scan(&raw); err != nil {
		return mapErr(err)
	}
	var ips []string
	_ = json.Unmarshal([]byte(raw), &ips)
	out := []string{ip}
	for _, x := range ips {
		if x != ip && len(out) < 4 {
			out = append(out, x)
		}
	}
	if len(ips) > 0 && ips[0] == ip {
		return nil
	}
	return execOne(ctx, q, `UPDATE nodes SET peer_ips=? WHERE id=?`, toJSON(out), id)
}

// PendingInstallTokens counts unused, unexpired install tokens of remote nodes (a local node
// never joins through the gateway).
func PendingInstallTokens(ctx context.Context, q DBTX) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM node_install_tokens t JOIN nodes n ON n.id = t.node_id
		WHERE t.used_at IS NULL AND t.expires_at > ? AND n.local = 0`, unix()).Scan(&n)
	return n, err
}

// TouchNode updates last_seen_at.
func TouchNode(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `UPDATE nodes SET last_seen_at=? WHERE id=?`, unix(), id)
}

func execOne(ctx context.Context, q DBTX, query string, args ...any) error {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return mapErr(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// InstallToken is a one-time node registration secret (stored hashed).
type InstallToken struct {
	ID        int64
	NodeID    int64
	TokenHash string
	ExpiresAt int64
	UsedAt    *int64
}

// CreateInstallToken stores a new token hash and invalidates older unused tokens of the node.
func CreateInstallToken(ctx context.Context, q DBTX, nodeID int64, hash string, expiresAt int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM node_install_tokens WHERE node_id=? AND used_at IS NULL`, nodeID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `INSERT INTO node_install_tokens (node_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		nodeID, hash, expiresAt, unix())
	return mapErr(err)
}

// GetInstallToken finds a token by hash.
func GetInstallToken(ctx context.Context, q DBTX, hash string) (*InstallToken, error) {
	t := &InstallToken{}
	var used sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id, node_id, token_hash, expires_at, used_at FROM node_install_tokens WHERE token_hash=?`, hash).
		Scan(&t.ID, &t.NodeID, &t.TokenHash, &t.ExpiresAt, &used)
	if err != nil {
		return nil, mapErr(err)
	}
	t.UsedAt = ptrInt(used)
	return t, nil
}

// MarkInstallTokenUsed consumes a token; it fails if the token was already used.
func MarkInstallTokenUsed(ctx context.Context, q DBTX, id int64) error {
	return execOne(ctx, q, `UPDATE node_install_tokens SET used_at=? WHERE id=? AND used_at IS NULL`, unix(), id)
}

// LatestInstallToken returns the newest install token of a node.
func LatestInstallToken(ctx context.Context, q DBTX, nodeID int64) (*InstallToken, error) {
	t := &InstallToken{}
	var used sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id, node_id, token_hash, expires_at, used_at FROM node_install_tokens WHERE node_id=? ORDER BY id DESC LIMIT 1`, nodeID).
		Scan(&t.ID, &t.NodeID, &t.TokenHash, &t.ExpiresAt, &used)
	if err != nil {
		return nil, mapErr(err)
	}
	t.UsedAt = ptrInt(used)
	return t, nil
}
