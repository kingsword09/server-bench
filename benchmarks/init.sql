BEGIN;
CREATE TABLE IF NOT EXISTS bench_items (
    id integer PRIMARY KEY,
    payload text NOT NULL,
    version bigint NOT NULL DEFAULT 0
);
TRUNCATE bench_items;
INSERT INTO bench_items (id, payload)
SELECT id, repeat(md5(id::text), 8)
FROM generate_series(1, :rows) AS series(id);
COMMIT;
VACUUM (ANALYZE) bench_items;
