-- Custom infrastructure expenses (domains, extra IPs, storage, upstream subscriptions) and
-- flexible billing periods (every N days/weeks/months/years) for both nodes and custom items.

-- +goose Up
ALTER TABLE node_billing ADD COLUMN cost_every INTEGER NOT NULL DEFAULT 1;

CREATE TABLE billing_expenses (
    id           INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL,
    provider_id  INTEGER REFERENCES providers (id) ON DELETE SET NULL,
    cost         REAL    NOT NULL DEFAULT 0,
    currency     TEXT    NOT NULL DEFAULT '₽',
    cost_period  TEXT    NOT NULL DEFAULT 'month', -- day | week | month | year
    cost_every   INTEGER NOT NULL DEFAULT 1,
    paid_until   INTEGER,                          -- NULL = not tracked
    reminded_for INTEGER NOT NULL DEFAULT 0,       -- the paid_until already reminded about
    note         TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL
);

-- +goose Down
DROP TABLE billing_expenses;
ALTER TABLE node_billing DROP COLUMN cost_every;
