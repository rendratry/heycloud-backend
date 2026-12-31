-- Fails while landing pages from the client's own code exist, because nothing older can run them.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app','zip_app','database') NOT NULL;
ALTER TABLE app_uploads DROP COLUMN needs_server;
