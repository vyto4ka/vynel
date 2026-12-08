-- Node outage history (network vs full outages) and direct user-to-node grant cleanup.

-- +goose Up
CREATE TABLE node_outages (
    id            INTEGER PRIMARY KEY,
    node_id       INTEGER NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    started_at    INTEGER NOT NULL,
    ended_at      INTEGER,
    kind          TEXT    NOT NULL DEFAULT 'unknown' CHECK (kind IN ('unknown', 'network', 'full')),
    agent_lost_at INTEGER,
    agent_uptime  INTEGER,
    created_at    INTEGER NOT NULL
);
CREATE INDEX node_outages_node_started ON node_outages (node_id, started_at);
CREATE INDEX node_outages_started ON node_outages (started_at);
CREATE INDEX node_outages_open ON node_outages (node_id) WHERE ended_at IS NULL;

-- Clean up any direct node grants when a node is removed.
DELETE FROM grants WHERE kind = 'node' AND ref_id NOT IN (SELECT id FROM nodes);

-- +goose StatementBegin
CREATE TRIGGER nodes_grants AFTER DELETE ON nodes BEGIN
    DELETE FROM grants WHERE kind = 'node' AND ref_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS nodes_grants;
DROP TABLE IF EXISTS node_outages;
