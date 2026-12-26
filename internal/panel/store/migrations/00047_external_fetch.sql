-- +goose Up
ALTER TABLE external_subs ADD COLUMN attempted_at INTEGER;
ALTER TABLE external_subs ADD COLUMN fetch_revision INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE external_subs DROP COLUMN fetch_revision;
ALTER TABLE external_subs DROP COLUMN attempted_at;
