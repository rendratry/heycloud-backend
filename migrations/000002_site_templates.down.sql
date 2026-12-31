UPDATE deployments SET template_type = 'company_profile' WHERE template_type = 'page';
ALTER TABLE deployments
  DROP FOREIGN KEY fk_deployments_template,
  DROP COLUMN template_id,
  DROP COLUMN content,
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app') NOT NULL;
DROP TABLE site_templates;
