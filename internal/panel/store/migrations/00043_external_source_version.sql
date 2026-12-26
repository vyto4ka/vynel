-- +goose Up
ALTER TABLE external_subs ADD COLUMN source_version INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE external_subs DROP COLUMN source_version;
