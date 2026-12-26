-- +goose Up
-- Older databases retain counters and reports for deleted nodes.
CREATE TABLE node_sequence (last_id INTEGER NOT NULL);
INSERT INTO node_sequence SELECT max(
    coalesce((SELECT max(id) FROM nodes), 0),
    coalesce((SELECT max(entity_id) FROM audit_log WHERE entity = 'node'), 0),
    coalesce((SELECT max(node_id) FROM node_metrics), 0),
    coalesce((SELECT max(node_id) FROM node_traffic_hourly), 0),
    coalesce((SELECT max(node_id) FROM node_iface_hourly), 0),
    coalesce((SELECT max(ref_id) FROM group_access WHERE kind IN ('node','node_exclude')), 0),
    coalesce((SELECT max(CAST(substr(key, 16) AS INTEGER)) FROM settings WHERE key GLOB 'node.inventory.[0-9]*'), 0),
    coalesce((SELECT max(node_id) FROM update_runs), 0),
    coalesce((SELECT max(CAST(substr(key, 16) AS INTEGER)) FROM settings WHERE key GLOB 'vycheck.report.[0-9]*'), 0)
);

-- +goose StatementBegin
CREATE TRIGGER nodes_advance_id AFTER INSERT ON nodes BEGIN
    UPDATE node_sequence SET last_id = max(last_id, NEW.id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER nodes_advance_id;
DROP TABLE node_sequence;
