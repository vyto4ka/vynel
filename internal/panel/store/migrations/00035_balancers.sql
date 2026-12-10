-- Client-side load balancers grouping multiple node inbounds and/or cascades.

-- +goose Up
CREATE TABLE balancers (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL UNIQUE,
    remark         TEXT    NOT NULL DEFAULT '',
    strategy       TEXT    NOT NULL DEFAULT 'leastPing',
    expected       INTEGER NOT NULL DEFAULT 1,
    probe_url      TEXT    NOT NULL DEFAULT '',
    probe_interval TEXT    NOT NULL DEFAULT '',
    probe_sampling INTEGER NOT NULL DEFAULT 0,
    enabled        INTEGER NOT NULL DEFAULT 1,
    created_at     INTEGER NOT NULL
);

CREATE TABLE balancer_members (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    balancer_id     INTEGER NOT NULL REFERENCES balancers (id) ON DELETE CASCADE,
    node_inbound_id INTEGER REFERENCES node_inbounds (id) ON DELETE CASCADE,
    cascade_id      INTEGER REFERENCES cascades (id) ON DELETE CASCADE,
    sort            INTEGER NOT NULL DEFAULT 0,
    weight          REAL    NOT NULL DEFAULT 1,
    CHECK ((node_inbound_id IS NULL) <> (cascade_id IS NULL))
);
CREATE INDEX balancer_members_balancer ON balancer_members (balancer_id, sort, id);
CREATE UNIQUE INDEX balancer_members_inbound ON balancer_members (balancer_id, node_inbound_id) WHERE node_inbound_id IS NOT NULL;
CREATE UNIQUE INDEX balancer_members_cascade ON balancer_members (balancer_id, cascade_id) WHERE cascade_id IS NOT NULL;

-- +goose StatementBegin
CREATE TRIGGER balancers_grants AFTER DELETE ON balancers BEGIN
    DELETE FROM grants WHERE kind = 'balancer' AND ref_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS balancers_grants;
DROP TABLE IF EXISTS balancer_members;
DROP TABLE IF EXISTS balancers;
