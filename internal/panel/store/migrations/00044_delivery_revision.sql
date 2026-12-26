-- +goose Up
ALTER TABLE webhook_deliveries ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
CREATE INDEX webhook_pending ON webhook_deliveries (webhook_id, id) WHERE state='pending';

-- +goose Down
DROP INDEX webhook_pending;
ALTER TABLE webhook_deliveries DROP COLUMN revision;
