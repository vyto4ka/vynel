-- +goose Up
ALTER TABLE node_metrics_5m ADD COLUMN samples INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE node_metrics_5m DROP COLUMN samples;
