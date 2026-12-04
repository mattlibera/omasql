DROP DATABASE IF EXISTS fixture;
DROP DATABASE IF EXISTS fixture_b;
CREATE DATABASE fixture CHARACTER SET utf8mb4;
CREATE DATABASE fixture_b;
USE fixture;

CREATE TABLE users (
  id INT AUTO_INCREMENT PRIMARY KEY,
  email VARCHAR(255) NOT NULL,
  name VARCHAR(255) NULL,
  bio TEXT NULL,
  avatar BLOB NULL,
  meta JSON NULL,
  created_at DATETIME NOT NULL
);

INSERT INTO users (id, email, name, bio, avatar, meta, created_at) VALUES
 (1, 'null@example.com', NULL, NULL, NULL, NULL, '2026-01-01 00:00:00'),
 (2, 'string-null@example.com', 'NULL', 'literal NULL string', NULL, '{"k": 1}', '2026-01-02 00:00:00'),
 (3, 'empty@example.com', '', '', NULL, NULL, '2026-01-03 00:00:00'),
 (4, 'yamada@example.com', '山田 太郎 🍣', 'line one\nline two\tand a tab', NULL, '{"tags": ["a", "b"]}', '2026-01-04 00:00:00'),
 (5, 'blob@example.com', 'Blob Owner', NULL, RANDOM_BYTES(1024), NULL, '2026-01-05 00:00:00');
UPDATE users SET avatar = CONCAT(avatar, RANDOM_BYTES(1024), RANDOM_BYTES(1024)) WHERE id = 5;

INSERT INTO users (email, name, bio, created_at)
WITH RECURSIVE seq(n) AS (SELECT 6 UNION ALL SELECT n + 1 FROM seq WHERE n < 250)
SELECT CONCAT('user', n, '@example.com'), CONCAT('User ', n), REPEAT('lorem ipsum ', n % 20), '2026-02-01 00:00:00' + INTERVAL n HOUR FROM seq;

CREATE TABLE order_items (
  order_id INT NOT NULL,
  line INT NOT NULL,
  sku VARCHAR(32) NOT NULL,
  PRIMARY KEY (order_id, line)
);
INSERT INTO order_items
WITH RECURSIVE seq(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM seq WHERE n < 119)
SELECT 1000 + n DIV 4, n MOD 4, CONCAT('SKU-', n) FROM seq;

CREATE TABLE audit_log (msg TEXT);
INSERT INTO audit_log
WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 30)
SELECT CONCAT('event ', n) FROM seq;

CREATE TABLE `we``ird name` (id INT PRIMARY KEY, `select` VARCHAR(10));
INSERT INTO `we``ird name` VALUES (1, 'a'), (2, 'b'), (3, 'c');

CREATE VIEW active_users AS SELECT id, email FROM users WHERE id <= 10;

CREATE TABLE fixture_b.t (id INT PRIMARY KEY);
INSERT INTO fixture_b.t VALUES (1), (2);
ANALYZE TABLE users, order_items, audit_log;

CREATE TABLE fixture.orders (
  id INT AUTO_INCREMENT PRIMARY KEY,
  user_id INT NOT NULL,
  total DECIMAL(10,2) NOT NULL DEFAULT 0 COMMENT 'gross',
  status ENUM('new','paid') NOT NULL DEFAULT 'new',
  UNIQUE KEY orders_status_user (status, user_id),
  CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES fixture.users (id) ON DELETE CASCADE
);
CREATE TRIGGER fixture.orders_bi BEFORE INSERT ON fixture.orders FOR EACH ROW SET NEW.total = NEW.total;

CREATE TABLE fixture_b.refs (
  id INT PRIMARY KEY,
  user_id INT,
  CONSTRAINT refs_user_fk FOREIGN KEY (user_id) REFERENCES fixture.users (id)
);
