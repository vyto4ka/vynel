-- +goose Up
CREATE TABLE billing_reminders (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    admin_id INTEGER NOT NULL,
    node_id INTEGER REFERENCES node_billing(node_id) ON DELETE CASCADE,
    expense_id INTEGER REFERENCES billing_expenses(id) ON DELETE CASCADE,
    paid_until INTEGER NOT NULL,
    CHECK ((node_id IS NULL) <> (expense_id IS NULL))
);

-- +goose Down
DROP TABLE billing_reminders;
