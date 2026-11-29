-- Who the panel poses as when it downloads an external subscription: User-Agent and the device
-- headers (x-hwid, x-device-os, x-ver-os, x-device-model). Empty means the default.

-- +goose Up
ALTER TABLE external_subs ADD COLUMN user_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE external_subs ADD COLUMN hwid TEXT NOT NULL DEFAULT '';
ALTER TABLE external_subs ADD COLUMN device_os TEXT NOT NULL DEFAULT '';
ALTER TABLE external_subs ADD COLUMN os_version TEXT NOT NULL DEFAULT '';
ALTER TABLE external_subs ADD COLUMN device_model TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE external_subs DROP COLUMN device_model;
ALTER TABLE external_subs DROP COLUMN os_version;
ALTER TABLE external_subs DROP COLUMN device_os;
ALTER TABLE external_subs DROP COLUMN hwid;
ALTER TABLE external_subs DROP COLUMN user_agent;
