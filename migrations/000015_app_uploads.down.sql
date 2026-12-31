-- Uploaded apps have no counterpart in the old schema. Their containers keep
-- running, but they cannot be deployed again.
UPDATE deployments SET template_type = 'docker_app' WHERE template_type = 'zip_app';

ALTER TABLE deployments
  DROP FOREIGN KEY fk_deployments_upload,
  DROP COLUMN upload_id,
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app') NOT NULL;

DROP TABLE app_uploads;
