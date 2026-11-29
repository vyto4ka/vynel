-- User-Agent the panel sends when it downloads an external subscription (which app it poses as).
-- Empty means the default (v2rayNG).

-- +goose Up
ALTER TABLE external_subs ADD COLUMN user_agent TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE external_subs DROP COLUMN user_agent;
