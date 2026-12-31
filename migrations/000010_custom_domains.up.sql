ALTER TABLE deployments
  -- Only a connected custom domain is served. missing: the name does not
  -- resolve. elsewhere: it resolves to something other than the site.
  ADD COLUMN domain_state ENUM('unchecked','missing','elsewhere','connected') NOT NULL DEFAULT 'unchecked' AFTER custom_domain,
  ADD COLUMN domain_checked_at BIGINT NULL AFTER domain_state,
  -- The node still serves the hostnames from before a domain change.
  ADD COLUMN hosts_stale BOOLEAN NOT NULL DEFAULT FALSE AFTER domain_checked_at;

-- A custom domain is a CNAME to the site's subdomain, so every site needs one.
UPDATE deployments SET subdomain = CONCAT('situs-', id), hosts_stale = TRUE
  WHERE subdomain IS NULL AND custom_domain IS NOT NULL;
