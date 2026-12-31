-- Fails while databases without a backend exist, because nothing older can run them.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app','zip_app') NOT NULL;
ALTER TABLE client_databases
  DROP KEY uq_client_databases_public_port,
  DROP COLUMN storage_gb,
  DROP COLUMN public_port,
  DROP COLUMN allowed_networks,
  DROP COLUMN access_revision,
  DROP COLUMN applied_revision,
  DROP COLUMN tls_ca,
  DROP COLUMN tls_certificate,
  DROP COLUMN encrypted_tls_key;
