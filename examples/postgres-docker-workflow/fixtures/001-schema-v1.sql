-- Deterministic initial source table for the PostgreSQL Docker workflow.
-- Column types match the connector's canonical int4 result schema.
CREATE TABLE orders (
    id integer PRIMARY KEY,
    updated_at timestamptz NOT NULL,
    customer_id text NOT NULL,
    status text NOT NULL,
    amount_cents integer NOT NULL
);

INSERT INTO orders (id, updated_at, customer_id, status, amount_cents) VALUES
    (1001, '2026-01-05T09:00:00Z', 'cust-01', 'paid', 1250),
    (1002, '2026-01-05T09:05:00Z', 'cust-02', 'new', 4999),
    (1003, '2026-01-05T09:10:00Z', 'cust-01', 'shipped', 3050),
    (1004, '2026-01-05T09:15:00Z', 'cust-03', 'cancelled', 999);
