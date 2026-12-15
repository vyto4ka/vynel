-- +goose Up
-- Agents can replay traffic for a deleted user. Keep IDs unique without rebuilding foreign keys.
CREATE TABLE user_sequence (last_id INTEGER NOT NULL);
INSERT INTO user_sequence SELECT max(
    coalesce((SELECT max(id) FROM users), 0),
    coalesce((SELECT max(entity_id) FROM audit_log WHERE entity = 'user'), 0)
);

-- +goose StatementBegin
CREATE TRIGGER users_advance_id AFTER INSERT ON users BEGIN
    UPDATE user_sequence SET last_id = max(last_id, NEW.id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER users_advance_id;
DROP TABLE user_sequence;
