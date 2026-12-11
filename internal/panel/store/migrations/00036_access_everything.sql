-- Allow 'all_everything' in group_access (all servers, cascades, balancers and external subscriptions).

-- +goose Up
CREATE TABLE group_access_new (
    id       INTEGER PRIMARY KEY,
    group_id INTEGER NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
    kind     TEXT    NOT NULL CHECK (kind IN ('node_inbound', 'profile', 'node', 'all', 'all_everything', 'xray_template', 'template_inbound')),
    ref_id   INTEGER NOT NULL DEFAULT 0,
    ref_key  TEXT    NOT NULL DEFAULT '',
    UNIQUE (group_id, kind, ref_id, ref_key)
);
INSERT INTO group_access_new (id, group_id, kind, ref_id, ref_key)
SELECT id, group_id, kind, ref_id, ref_key FROM group_access;
DROP TABLE group_access;
ALTER TABLE group_access_new RENAME TO group_access;

-- +goose Down
DELETE FROM group_access WHERE kind = 'all_everything';
