\set item_id random(1, :nrows)
BEGIN;
UPDATE bench_items SET version = version + 1 WHERE id = :item_id RETURNING version;
COMMIT;
