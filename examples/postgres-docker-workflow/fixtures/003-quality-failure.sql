-- Incremental source update: row 1002 advances its cursor key and row 1005
-- is inserted with a non-positive amount for the quality gate to reject.
UPDATE orders
SET updated_at = '2026-01-06T09:00:00Z', status = 'paid'
WHERE id = 1002;

INSERT INTO orders (id, updated_at, customer_id, status, amount_cents) VALUES
    (1005, '2026-01-06T09:05:00Z', 'cust-04', 'new', 0);
