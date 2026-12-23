-- Repaired source update: row 1005 advances its cursor key with a valid amount.
UPDATE orders
SET updated_at = '2026-01-06T09:10:00Z', amount_cents = 1299
WHERE id = 1005;
