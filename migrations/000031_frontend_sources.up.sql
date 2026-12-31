-- docker_site, git_site and zip_site: a landing page from the client's own code
-- instead of a template.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app','zip_app','database','docker_site','git_site','zip_site') NOT NULL;

-- Whether the project runs a server of its own, which a landing page has no
-- memory for. False for a Dockerfile, because only the client knows.
ALTER TABLE app_uploads ADD COLUMN needs_server BOOLEAN NOT NULL DEFAULT FALSE AFTER kind;
-- Next.js, Astro and SvelteKit can do both, and uploads from before did not say.
UPDATE app_uploads SET needs_server = kind NOT IN ('dockerfile','static','react','vue','angular','svelte','gatsby','vite');
