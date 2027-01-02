-- The built-in templates an installation has received. Later releases add new ones
-- once, and do not bring back those that staff deleted.
CREATE TABLE seeded_templates (
  slug       VARCHAR(64) NOT NULL PRIMARY KEY,
  created_at BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO seeded_templates (slug, created_at)
SELECT builtin.slug, UNIX_TIMESTAMP() * 1000
FROM (SELECT 'company-profile' AS slug UNION SELECT 'product-catalog' UNION SELECT 'cafe-restaurant') AS builtin
WHERE EXISTS (SELECT 1 FROM site_templates);
