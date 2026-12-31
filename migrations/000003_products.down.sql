UPDATE deployment_logs SET level = 'info' WHERE level = 'output';
ALTER TABLE deployment_logs MODIFY level ENUM('info','warn','error') NOT NULL DEFAULT 'info';
DROP TABLE client_databases;
ALTER TABLE invoices DROP COLUMN description;
UPDATE deployments SET template_type = 'docker_app' WHERE template_type = 'git_app';
ALTER TABLE deployments
  DROP FOREIGN KEY fk_deployments_invoice,
  DROP COLUMN invoice_id,
  DROP COLUMN encrypted_env,
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page') NOT NULL;
ALTER TABLE packages
  DROP FOREIGN KEY fk_packages_bundle_landing_page,
  DROP FOREIGN KEY fk_packages_bundle_backend,
  DROP FOREIGN KEY fk_packages_bundle_database,
  DROP COLUMN bundle_landing_page_id,
  DROP COLUMN bundle_backend_id,
  DROP COLUMN bundle_database_id,
  DROP COLUMN product;
