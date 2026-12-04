-- PostgreSQL fixture for integration tests (database "fixture").
DROP SCHEMA IF EXISTS public CASCADE;
DROP SCHEMA IF EXISTS other CASCADE;
CREATE SCHEMA public;
CREATE SCHEMA other;

CREATE TABLE users (
  id SERIAL PRIMARY KEY,
  email TEXT NOT NULL,
  name TEXT NULL,
  bio TEXT NULL,
  avatar BYTEA NULL,
  meta JSONB NULL,
  active BOOLEAN NOT NULL DEFAULT true,
  created_at TIMESTAMPTZ NOT NULL
);

INSERT INTO users (id, email, name, bio, avatar, meta, created_at) VALUES
 (1, 'null@example.com', NULL, NULL, NULL, NULL, '2026-01-01 00:00:00+00'),
 (2, 'string-null@example.com', 'NULL', 'literal NULL string', NULL, '{"k": 1}', '2026-01-02 00:00:00+00'),
 (3, 'empty@example.com', '', '', NULL, NULL, '2026-01-03 00:00:00+00'),
 (4, 'yamada@example.com', '山田 太郎 🍣', E'line one\nline two\tand a tab', NULL, '{"tags": ["a", "b"]}', '2026-01-04 00:00:00+00'),
 (5, 'blob@example.com', 'Blob Owner', NULL, decode(repeat('00ff10', 1024), 'hex'), NULL, '2026-01-05 00:00:00+00');

INSERT INTO users (id, email, name, bio, created_at)
SELECT n, 'user' || n || '@example.com', 'User ' || n, repeat('lorem ipsum ', n % 20), '2026-02-01 00:00:00+00'::timestamptz + n * interval '1 hour'
FROM generate_series(6, 250) AS n;
SELECT setval('users_id_seq', 250);

CREATE TABLE order_items (
  order_id INT NOT NULL,
  line INT NOT NULL,
  sku VARCHAR(32) NOT NULL,
  PRIMARY KEY (order_id, line)
);
INSERT INTO order_items SELECT 1000 + n / 4, n % 4, 'SKU-' || n FROM generate_series(0, 119) AS n;

CREATE TABLE audit_log (msg TEXT NOT NULL, at TIMESTAMP NOT NULL);
INSERT INTO audit_log SELECT 'event ' || n, '2026-03-01'::timestamp + n * interval '1 minute' FROM generate_series(1, 30) AS n;

CREATE TABLE "we""ird name" (id INT PRIMARY KEY, "sp ace" TEXT);
INSERT INTO "we""ird name" VALUES (1, 'a'), (2, 'b'), (3, 'c');

CREATE VIEW active_users AS SELECT id, email FROM users WHERE id <= 10;

CREATE TABLE other.t (id INT PRIMARY KEY, v TEXT);
INSERT INTO other.t VALUES (1, 'x');

CREATE TABLE orders (
  id SERIAL PRIMARY KEY,
  user_id INT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  code TEXT NOT NULL,
  total NUMERIC(10,2) NOT NULL DEFAULT 0,
  CONSTRAINT orders_code_uq UNIQUE (code)
);
CREATE INDEX orders_user_idx ON orders (user_id);
COMMENT ON COLUMN orders.code IS 'external order code';
CREATE FUNCTION orders_bi() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.code := upper(NEW.code);
  RETURN NEW;
END $$;
CREATE TRIGGER orders_bi BEFORE INSERT ON orders FOR EACH ROW EXECUTE FUNCTION orders_bi();

CREATE TABLE other.refs (
  id INT PRIMARY KEY,
  user_id INT REFERENCES public.users(id),
  w_id INT REFERENCES public."we""ird name"(id)
);

ANALYZE;
