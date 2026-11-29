-- Xray templates (plain config.json + sidecar port/forwarding rules) and per-node config copies.
-- Rebuilds node_inbounds so tags are unique per node (UNIQUE(node_id, tag)), profile_id is optional,
-- and cascades + cascade grants are preserved intact across the rebuild.

-- +goose Up
CREATE TABLE xray_templates (
    id          TEXT    PRIMARY KEY,
    title       TEXT    NOT NULL,
    summary     TEXT    NOT NULL DEFAULT '',
    config_json TEXT    NOT NULL,
    ports_json  TEXT    NOT NULL DEFAULT '[]',
    client_json TEXT    NOT NULL DEFAULT '',
    version     INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

CREATE TABLE node_configs (
    node_id          INTEGER PRIMARY KEY REFERENCES nodes (id) ON DELETE CASCADE,
    config_json      TEXT    NOT NULL,
    ports_json       TEXT    NOT NULL DEFAULT '[]',
    client_json      TEXT    NOT NULL DEFAULT '',
    template_id      TEXT    NOT NULL DEFAULT '',
    template_version INTEGER NOT NULL DEFAULT 0,
    applied_hash     TEXT    NOT NULL DEFAULT '',
    updated_at       INTEGER NOT NULL
);

DROP TRIGGER IF EXISTS cascades_grants;

CREATE TABLE cascades_bak (
    id               INTEGER PRIMARY KEY,
    name             TEXT    NOT NULL,
    entry_inbound_id INTEGER NOT NULL,
    exit_inbound_id  INTEGER NOT NULL,
    remark           TEXT    NOT NULL,
    service_uuid     TEXT    NOT NULL,
    enabled          INTEGER NOT NULL,
    created_at       INTEGER NOT NULL
);
INSERT INTO cascades_bak SELECT id, name, entry_inbound_id, exit_inbound_id, remark, service_uuid, enabled, created_at FROM cascades;
DROP TABLE cascades;

CREATE TABLE node_inbounds_new (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id           INTEGER NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    profile_id        INTEGER REFERENCES profiles (id) ON DELETE SET NULL,
    template_id       TEXT    NOT NULL DEFAULT '',
    template_tag      TEXT    NOT NULL DEFAULT '',
    tag               TEXT    NOT NULL,
    listen_address_id INTEGER REFERENCES node_addresses (id) ON DELETE SET NULL,
    egress_address_id INTEGER REFERENCES node_addresses (id) ON DELETE SET NULL,
    port_override     INTEGER NOT NULL DEFAULT 0,
    values_json       TEXT    NOT NULL DEFAULT '{}',
    override_json     TEXT    NOT NULL DEFAULT '{}',
    enabled           INTEGER NOT NULL DEFAULT 1,
    sort              INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    host_json         TEXT    NOT NULL DEFAULT '{}',
    UNIQUE (node_id, tag)
);

INSERT INTO node_inbounds_new (
    id, node_id, profile_id, template_id, template_tag, tag,
    listen_address_id, egress_address_id, port_override,
    values_json, override_json, enabled, sort, created_at, updated_at, host_json
)
SELECT
    id, node_id, profile_id, '', '', tag,
    listen_address_id, egress_address_id, port_override,
    values_json, override_json, enabled, sort, created_at, updated_at, host_json
FROM node_inbounds;

DROP TABLE node_inbounds;
ALTER TABLE node_inbounds_new RENAME TO node_inbounds;
CREATE INDEX node_inbounds_node ON node_inbounds (node_id);

CREATE TABLE cascades (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT    NOT NULL UNIQUE,
    entry_inbound_id INTEGER NOT NULL REFERENCES node_inbounds (id) ON DELETE CASCADE,
    exit_inbound_id  INTEGER NOT NULL REFERENCES node_inbounds (id) ON DELETE CASCADE,
    remark           TEXT    NOT NULL DEFAULT '',
    service_uuid     TEXT    NOT NULL,
    enabled          INTEGER NOT NULL DEFAULT 1,
    created_at       INTEGER NOT NULL
);
INSERT INTO cascades SELECT id, name, entry_inbound_id, exit_inbound_id, remark, service_uuid, enabled, created_at FROM cascades_bak;
DROP TABLE cascades_bak;

-- +goose StatementBegin
CREATE TRIGGER cascades_grants AFTER DELETE ON cascades BEGIN
    DELETE FROM grants WHERE kind = 'cascade' AND ref_id = OLD.id;
END;
-- +goose StatementEnd

CREATE TABLE group_access_new (
    id       INTEGER PRIMARY KEY,
    group_id INTEGER NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    kind     TEXT    NOT NULL CHECK (kind IN ('node_inbound', 'profile', 'node', 'all', 'xray_template', 'template_inbound')),
    ref_id   INTEGER NOT NULL DEFAULT 0,
    ref_key  TEXT    NOT NULL DEFAULT '',
    UNIQUE (group_id, kind, ref_id, ref_key)
);
INSERT INTO group_access_new (id, group_id, kind, ref_id, ref_key)
SELECT id, group_id, kind, ref_id, '' FROM group_access;
DROP TABLE group_access;
ALTER TABLE group_access_new RENAME TO group_access;

-- +goose Down
DROP TABLE IF EXISTS node_configs;
DROP TABLE IF EXISTS xray_templates;
