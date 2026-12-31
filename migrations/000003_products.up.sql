-- The catalogue sells four products, each in several sizes.
ALTER TABLE packages
  ADD COLUMN product ENUM('landing_page','backend','database','bundle') NOT NULL DEFAULT 'landing_page' AFTER id,
  -- Only for bundles: the packages whose limits the parts get.
  ADD COLUMN bundle_landing_page_id BIGINT UNSIGNED NULL AFTER target_node_tag,
  ADD COLUMN bundle_backend_id BIGINT UNSIGNED NULL AFTER bundle_landing_page_id,
  ADD COLUMN bundle_database_id BIGINT UNSIGNED NULL AFTER bundle_backend_id,
  ADD CONSTRAINT fk_packages_bundle_landing_page FOREIGN KEY (bundle_landing_page_id) REFERENCES packages (id),
  ADD CONSTRAINT fk_packages_bundle_backend FOREIGN KEY (bundle_backend_id) REFERENCES packages (id),
  ADD CONSTRAINT fk_packages_bundle_database FOREIGN KEY (bundle_database_id) REFERENCES packages (id);

-- The three general tiers are replaced. Sites that use them keep working.
UPDATE packages SET is_active = FALSE;

-- git_app: built on the node from the Dockerfile of a Git repository.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app') NOT NULL,
  -- The order that pays for this service. A bundle pays for several.
  ADD COLUMN invoice_id BIGINT UNSIGNED NULL AFTER package_id,
  -- JSON list of the client's environment variables, encrypted.
  ADD COLUMN encrypted_env MEDIUMTEXT NULL AFTER container_port,
  ADD CONSTRAINT fk_deployments_invoice FOREIGN KEY (invoice_id) REFERENCES invoices (id);

UPDATE deployments d SET d.invoice_id = (SELECT MIN(i.id) FROM invoices i WHERE i.deployment_id = d.id);

ALTER TABLE invoices ADD COLUMN description VARCHAR(255) NOT NULL DEFAULT '' AFTER deployment_id;
UPDATE invoices i JOIN deployments d ON d.id = i.deployment_id JOIN packages p ON p.id = d.package_id SET i.description = p.name;

-- A private MySQL server next to one backend, on that backend's node.
CREATE TABLE client_databases (
  id                      BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  deployment_id           BIGINT UNSIGNED NOT NULL,
  package_id              BIGINT UNSIGNED NOT NULL,
  invoice_id              BIGINT UNSIGNED NOT NULL,
  -- Where the data lives. Differs from the backend's node during a migration.
  vps_node_id             BIGINT UNSIGNED NULL,
  -- queued: paid, created by the backend's next deployment.
  status                  ENUM('pending_payment','queued','active','cancelled') NOT NULL DEFAULT 'pending_payment',
  encrypted_password      TEXT NOT NULL,
  encrypted_root_password TEXT NOT NULL,
  used_mb                 INT UNSIGNED NOT NULL DEFAULT 0,
  is_over_limit           BOOLEAN NOT NULL DEFAULT FALSE,
  checked_at              BIGINT NULL,
  expires_at              BIGINT NULL,
  created_at              BIGINT NOT NULL,
  updated_at              BIGINT NOT NULL,
  -- One database per backend. Cancelled orders do not count.
  live_deployment_id      BIGINT UNSIGNED AS (IF(status = 'cancelled', NULL, deployment_id)) VIRTUAL,
  UNIQUE KEY uq_client_databases_live (live_deployment_id),
  KEY idx_client_databases_deployment (deployment_id),
  KEY idx_client_databases_invoice (invoice_id),
  CONSTRAINT fk_client_databases_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  CONSTRAINT fk_client_databases_package FOREIGN KEY (package_id) REFERENCES packages (id),
  CONSTRAINT fk_client_databases_invoice FOREIGN KEY (invoice_id) REFERENCES invoices (id),
  CONSTRAINT fk_client_databases_node FOREIGN KEY (vps_node_id) REFERENCES vps_nodes (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- output: raw lines of the client's own build or application.
ALTER TABLE deployment_logs MODIFY level ENUM('info','warn','error','output') NOT NULL DEFAULT 'info';
