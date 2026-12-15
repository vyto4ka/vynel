-- +goose Up
ALTER TABLE node_configs ADD COLUMN inbound_clients_json TEXT NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE node_configs DROP COLUMN inbound_clients_json;
