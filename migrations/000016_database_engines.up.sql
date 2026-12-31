-- Databases ordered before the choice existed are MySQL.
ALTER TABLE client_databases
  ADD COLUMN engine ENUM('mysql','mariadb','postgresql','valkey') NOT NULL DEFAULT 'mysql' AFTER invoice_id;

-- The seeded text of the packages named one engine.
UPDATE packages SET features = REPLACE(CAST(features AS CHAR), 'MySQL 8.4 dengan login sendiri', 'MySQL, MariaDB, PostgreSQL, atau Valkey (Redis)')
  WHERE product = 'database';
