-- +goose Up
CREATE TABLE profile_templates_revision (revision INTEGER NOT NULL);
INSERT INTO profile_templates_revision VALUES (0);

-- +goose StatementBegin
CREATE TRIGGER profile_templates_insert AFTER INSERT ON profile_templates BEGIN
    UPDATE profile_templates_revision SET revision = revision + 1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER profile_templates_update AFTER UPDATE ON profile_templates BEGIN
    UPDATE profile_templates_revision SET revision = revision + 1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER profile_templates_delete AFTER DELETE ON profile_templates BEGIN
    UPDATE profile_templates_revision SET revision = revision + 1;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER profile_templates_delete;
DROP TRIGGER profile_templates_update;
DROP TRIGGER profile_templates_insert;
DROP TABLE profile_templates_revision;
