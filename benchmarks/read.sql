\set item_id random(1, :nrows)
SELECT id, payload, version FROM bench_items WHERE id = :item_id;
