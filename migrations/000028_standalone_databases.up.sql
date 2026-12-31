-- database: a client database without a backend, reachable from the internet.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app','zip_app','database') NOT NULL;

ALTER TABLE client_databases
  -- What the package held when it was sold, or later if it grew. Making a
  -- package smaller must not lock databases that were paid for.
  ADD COLUMN storage_gb INT UNSIGNED NOT NULL DEFAULT 0 AFTER engine,
  -- The next columns are only set for databases without a backend. The port is
  -- unique on all nodes, so a database keeps it when it moves.
  ADD COLUMN public_port INT UNSIGNED NULL AFTER encrypted_root_password,
  -- JSON list of the IPv4 networks that may connect. Null means every address.
  ADD COLUMN allowed_networks JSON NULL AFTER public_port,
  -- The node has the current list when both numbers are equal.
  ADD COLUMN access_revision INT UNSIGNED NOT NULL DEFAULT 0 AFTER allowed_networks,
  ADD COLUMN applied_revision INT UNSIGNED NOT NULL DEFAULT 0 AFTER access_revision,
  ADD COLUMN tls_ca TEXT NULL AFTER applied_revision,
  ADD COLUMN tls_certificate TEXT NULL AFTER tls_ca,
  ADD COLUMN encrypted_tls_key TEXT NULL AFTER tls_certificate,
  ADD UNIQUE KEY uq_client_databases_public_port (public_port);

UPDATE client_databases b JOIN packages p ON p.id = b.package_id SET b.storage_gb = COALESCE(p.features->'$.storage_gb', 0);

-- The price list now shows these two limits from the package's own settings.
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', 'Penyimpanan % GB', NULL, '$.items')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', 'Penyimpanan % GB', NULL, '$.items') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', 'RAM % MB', NULL, '$.items')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', 'RAM % MB', NULL, '$.items') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', 'RAM % GB', NULL, '$.items')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', 'RAM % GB', NULL, '$.items') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', '% GB storage', NULL, '$.items_en')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', '% GB storage', NULL, '$.items_en') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', '% MB RAM', NULL, '$.items_en')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', '% MB RAM', NULL, '$.items_en') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', '% GB RAM', NULL, '$.items_en')))
  WHERE product = 'database' AND JSON_SEARCH(features, 'one', '% GB RAM', NULL, '$.items_en') IS NOT NULL;
