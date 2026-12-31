UPDATE packages SET features = REPLACE(CAST(features AS CHAR), 'MySQL, MariaDB, PostgreSQL, atau Valkey (Redis)', 'MySQL 8.4 dengan login sendiri')
  WHERE product = 'database';
-- Databases of other engines cannot be used by the older version.
ALTER TABLE client_databases DROP COLUMN engine;
