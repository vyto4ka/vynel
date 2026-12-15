-- +goose Up
ALTER TABLE billing_reminders ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE billing_reminders ADD COLUMN next_attempt_at INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE billing_reminders DROP COLUMN next_attempt_at;
ALTER TABLE billing_reminders DROP COLUMN attempts;
