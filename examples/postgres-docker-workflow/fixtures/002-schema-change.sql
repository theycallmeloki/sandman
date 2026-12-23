-- Procedural schema change: widen amount_cents from int4 to int8.
ALTER TABLE orders ALTER COLUMN amount_cents TYPE bigint;
