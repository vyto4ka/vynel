package store

import (
	"context"
	"encoding/json"

	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// XrayTemplate is a saved Xray config.json + sidecar PortRule list in the database.
type XrayTemplate struct {
	ID         string
	Title      string
	Summary    string
	ConfigJSON string
	Ports      []xrayconf.PortRule
	ClientJSON string
	Version    int
	CreatedAt  int64
	UpdatedAt  int64
}

const xrayTemplateCols = `id, title, summary, config_json, ports_json, client_json, version, created_at, updated_at`

func scanXrayTemplate(sc interface{ Scan(...any) error }) (*XrayTemplate, error) {
	t := &XrayTemplate{}
	var portsRaw string
	if err := sc.Scan(&t.ID, &t.Title, &t.Summary, &t.ConfigJSON, &portsRaw, &t.ClientJSON, &t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, mapErr(err)
	}
	if portsRaw != "" {
		if err := json.Unmarshal([]byte(portsRaw), &t.Ports); err != nil {
			return nil, err
		}
	}
	if t.Ports == nil {
		t.Ports = []xrayconf.PortRule{}
	}
	return t, nil
}

// ListXrayTemplates returns all stored Xray templates ordered by id.
func ListXrayTemplates(ctx context.Context, q DBTX) ([]*XrayTemplate, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+xrayTemplateCols+` FROM xray_templates ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*XrayTemplate
	for rows.Next() {
		t, err := scanXrayTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetXrayTemplate loads one stored Xray template by id.
func GetXrayTemplate(ctx context.Context, q DBTX, id string) (*XrayTemplate, error) {
	return scanXrayTemplate(q.QueryRowContext(ctx, `SELECT `+xrayTemplateCols+` FROM xray_templates WHERE id=?`, id))
}

// SaveXrayTemplate inserts a new Xray template (version=1) or updates an existing one (version=version+1).
func SaveXrayTemplate(ctx context.Context, q DBTX, t *XrayTemplate) error {
	now := unix()
	portsBytes, err := json.Marshal(nonNilPorts(t.Ports))
	if err != nil {
		return err
	}
	initialVer := t.Version
	if initialVer <= 0 {
		initialVer = 1
	}
	err = q.QueryRowContext(ctx, `INSERT INTO xray_templates (id, title, summary, config_json, ports_json, client_json, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			title=excluded.title,
			summary=excluded.summary,
			config_json=excluded.config_json,
			ports_json=excluded.ports_json,
			client_json=excluded.client_json,
			version=xray_templates.version+1,
			updated_at=excluded.updated_at
		RETURNING version, created_at, updated_at`,
		t.ID, t.Title, t.Summary, t.ConfigJSON, string(portsBytes), t.ClientJSON, initialVer, now, now).
		Scan(&t.Version, &t.CreatedAt, &t.UpdatedAt)
	return mapErr(err)
}

// DeleteXrayTemplate removes a stored Xray template by id.
func DeleteXrayTemplate(ctx context.Context, q DBTX, id string) error {
	return execOne(ctx, q, `DELETE FROM xray_templates WHERE id=?`, id)
}

// NodeXrayConfig is the complete Xray config.json + sidecar PortRule copy applied to one node.
type NodeXrayConfig struct {
	NodeID          int64
	ConfigJSON      string
	Ports           []xrayconf.PortRule
	ClientJSON      string
	InboundClients  map[string]string // by inbound tag, including empty overrides of ClientJSON
	TemplateID      string
	TemplateVersion int
	AppliedHash     string
	UpdatedAt       int64
}

// ClientForInbound falls back to the node's client profile when the inbound has no override.
func (nc *NodeXrayConfig) ClientForInbound(tag string) string {
	if client, ok := nc.InboundClients[tag]; ok {
		return client
	}
	return nc.ClientJSON
}

const nodeConfigCols = `node_id, config_json, ports_json, client_json, inbound_clients_json, template_id, template_version, applied_hash, updated_at`

func scanNodeConfig(sc interface{ Scan(...any) error }) (*NodeXrayConfig, error) {
	nc := &NodeXrayConfig{}
	var portsRaw, clientsRaw string
	if err := sc.Scan(&nc.NodeID, &nc.ConfigJSON, &portsRaw, &nc.ClientJSON, &clientsRaw, &nc.TemplateID, &nc.TemplateVersion, &nc.AppliedHash, &nc.UpdatedAt); err != nil {
		return nil, mapErr(err)
	}
	if portsRaw != "" {
		if err := json.Unmarshal([]byte(portsRaw), &nc.Ports); err != nil {
			return nil, err
		}
	}
	if nc.Ports == nil {
		nc.Ports = []xrayconf.PortRule{}
	}
	if clientsRaw != "" {
		if err := json.Unmarshal([]byte(clientsRaw), &nc.InboundClients); err != nil {
			return nil, err
		}
	}
	return nc, nil
}

// GetNodeConfig loads the Xray config copy for nodeID.
func GetNodeConfig(ctx context.Context, q DBTX, nodeID int64) (*NodeXrayConfig, error) {
	return scanNodeConfig(q.QueryRowContext(ctx, `SELECT `+nodeConfigCols+` FROM node_configs WHERE node_id=?`, nodeID))
}

// ListNodeConfigs returns all node configs keyed or ordered by node_id.
func ListNodeConfigs(ctx context.Context, q DBTX) ([]*NodeXrayConfig, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+nodeConfigCols+` FROM node_configs ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*NodeXrayConfig
	for rows.Next() {
		nc, err := scanNodeConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, nc)
	}
	return out, rows.Err()
}

// SaveNodeConfig creates or replaces the Xray config copy for nc.NodeID.
func SaveNodeConfig(ctx context.Context, q DBTX, nc *NodeXrayConfig) error {
	now := unix()
	nc.UpdatedAt = now
	portsBytes, err := json.Marshal(nonNilPorts(nc.Ports))
	if err != nil {
		return err
	}
	clientsRaw := "{}"
	if len(nc.InboundClients) > 0 {
		data, err := json.Marshal(nc.InboundClients)
		if err != nil {
			return err
		}
		clientsRaw = string(data)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO node_configs (node_id, config_json, ports_json, client_json, inbound_clients_json, template_id, template_version, applied_hash, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET
			config_json=excluded.config_json,
			ports_json=excluded.ports_json,
			client_json=excluded.client_json,
			inbound_clients_json=excluded.inbound_clients_json,
			template_id=excluded.template_id,
			template_version=excluded.template_version,
			applied_hash=excluded.applied_hash,
			updated_at=excluded.updated_at`,
		nc.NodeID, nc.ConfigJSON, string(portsBytes), nc.ClientJSON, clientsRaw, nc.TemplateID, nc.TemplateVersion, nc.AppliedHash, now)
	return mapErr(err)
}

// DeleteNodeConfig removes the Xray config copy for nodeID.
func DeleteNodeConfig(ctx context.Context, q DBTX, nodeID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM node_configs WHERE node_id=?`, nodeID)
	return err
}

func nonNilPorts(ps []xrayconf.PortRule) []xrayconf.PortRule {
	if ps == nil {
		return []xrayconf.PortRule{}
	}
	return ps
}
