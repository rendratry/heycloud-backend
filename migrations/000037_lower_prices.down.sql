-- The prices stay: a superadmin may have changed them since. Sizes below 1 GB
-- round up to 1 GB, which the older version needs at least.
UPDATE packages SET features = JSON_SET(features, '$.storage_gb', CAST(CEIL(CAST(features->>'$.storage_gb' AS DECIMAL(9,3))) AS UNSIGNED))
  WHERE COALESCE(CAST(features->>'$.storage_gb' AS DECIMAL(9,3)), 0) > 0;
UPDATE deployments SET storage_gb = CEIL(storage_gb);
UPDATE client_databases SET storage_gb = CEIL(storage_gb);
ALTER TABLE deployments MODIFY storage_gb INT UNSIGNED NOT NULL DEFAULT 0;
ALTER TABLE client_databases MODIFY storage_gb INT UNSIGNED NOT NULL DEFAULT 0;
