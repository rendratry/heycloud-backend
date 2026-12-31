-- Page templates move from the binary into the database, so a superadmin can
-- add them without a release.
CREATE TABLE site_templates (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name        VARCHAR(120) NOT NULL,
  description VARCHAR(500) NOT NULL DEFAULT '',
  -- Go html/template source of the whole page.
  html        MEDIUMTEXT NOT NULL,
  -- What clients can fill in, and example values for the preview.
  fields      JSON NOT NULL,
  sample_name VARCHAR(120) NOT NULL,
  sample      JSON NOT NULL,
  is_active   BOOLEAN NOT NULL DEFAULT TRUE,
  created_at  BIGINT NOT NULL,
  updated_at  BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- company_profile and product_catalog are legacy values. Seeding turns such
-- rows into 'page' once the built-in templates exist.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page') NOT NULL,
  ADD COLUMN template_id BIGINT UNSIGNED NULL AFTER template_type,
  ADD COLUMN content JSON NULL AFTER template_id,
  ADD CONSTRAINT fk_deployments_template FOREIGN KEY (template_id) REFERENCES site_templates (id);
