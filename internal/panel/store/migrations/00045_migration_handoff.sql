-- +goose Up
CREATE TABLE migration_handoff (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    snapshot TEXT NOT NULL,
    recipient TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL CHECK (phase IN ('frozen', 'standby', 'committed', 'active')),
    deadline INTEGER NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE migration_handoff;
