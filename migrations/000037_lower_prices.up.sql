-- Storage below 1 GB: 0.100 is 100 MB.
ALTER TABLE deployments MODIFY storage_gb DECIMAL(9,3) NOT NULL DEFAULT 0;
ALTER TABLE client_databases MODIFY storage_gb DECIMAL(9,3) NOT NULL DEFAULT 0;

-- Lower prices. Only packages that still have the first prices change, so what a
-- superadmin set stays. Orders keep their price, see order_items.

-- The small size gets less storage. What was sold before keeps what it had.
UPDATE deployments d JOIN packages p ON p.id = d.package_id
  SET d.storage_gb = GREATEST(d.storage_gb, CAST(p.features->>'$.storage_gb' AS DECIMAL(9,3)))
  WHERE (p.slug, p.price_monthly_idr) IN (('landing-kecil', 49000), ('backend-kecil', 79000));
UPDATE client_databases b JOIN packages p ON p.id = b.package_id
  SET b.storage_gb = GREATEST(b.storage_gb, CAST(p.features->>'$.storage_gb' AS DECIMAL(9,3)))
  WHERE (p.slug, p.price_monthly_idr) = ('database-kecil', 49000);

UPDATE packages SET features = JSON_SET(features, '$.storage_gb', 0.1),
  description = 'Untuk website pertama Anda atau yang masih dikembangkan.',
  description_en = 'For your first website, or one still in development.'
  WHERE slug = 'landing-kecil' AND price_monthly_idr = 49000;
UPDATE packages SET features = JSON_SET(features, '$.storage_gb', 0.1, '$.ram_mb', 256, '$.cpu', 0.25,
    '$.items', CAST(REPLACE(features->'$.items', 'RAM 512 MB dan 0,5 vCPU', 'RAM 256 MB dan 0,25 vCPU') AS JSON),
    '$.items_en', CAST(REPLACE(COALESCE(features->'$.items_en', JSON_ARRAY()), '512 MB RAM and 0.5 vCPU', '256 MB RAM and 0.25 vCPU') AS JSON)),
  description = 'Untuk deploy pertama dan tahap pengembangan.',
  description_en = 'For a first deployment and for development.'
  WHERE slug = 'backend-kecil' AND price_monthly_idr = 79000;
UPDATE packages SET features = JSON_SET(features, '$.storage_gb', 0.1),
  description = 'Untuk mencoba dan tahap pengembangan.',
  description_en = 'For trying things out and for development.'
  WHERE slug = 'database-kecil' AND price_monthly_idr = 49000;
UPDATE packages SET
  description = 'Landing page, backend, dan database untuk deploy pertama.',
  description_en = 'Landing page, backend and database for a first deployment.'
  WHERE slug = 'lengkap-kecil' AND price_monthly_idr = 149000;

UPDATE packages SET price_monthly_idr = 10000, price_yearly_idr = 100000 WHERE slug = 'landing-kecil' AND price_monthly_idr = 49000 AND price_yearly_idr = 490000;
UPDATE packages SET price_monthly_idr = 50000, price_yearly_idr = 500000 WHERE slug = 'landing-sedang' AND price_monthly_idr = 99000 AND price_yearly_idr = 990000;
UPDATE packages SET price_monthly_idr = 100000, price_yearly_idr = 1000000 WHERE slug = 'landing-besar' AND price_monthly_idr = 199000 AND price_yearly_idr = 1990000;
UPDATE packages SET price_monthly_idr = 10000, price_yearly_idr = 100000 WHERE slug = 'backend-kecil' AND price_monthly_idr = 79000 AND price_yearly_idr = 790000;
UPDATE packages SET price_monthly_idr = 50000, price_yearly_idr = 500000 WHERE slug = 'backend-sedang' AND price_monthly_idr = 149000 AND price_yearly_idr = 1490000;
UPDATE packages SET price_monthly_idr = 100000, price_yearly_idr = 1000000 WHERE slug = 'backend-besar' AND price_monthly_idr = 299000 AND price_yearly_idr = 2990000;
UPDATE packages SET price_monthly_idr = 10000, price_yearly_idr = 100000 WHERE slug = 'database-kecil' AND price_monthly_idr = 49000 AND price_yearly_idr = 490000;
UPDATE packages SET price_monthly_idr = 50000, price_yearly_idr = 500000 WHERE slug = 'database-sedang' AND price_monthly_idr = 99000 AND price_yearly_idr = 990000;
UPDATE packages SET price_monthly_idr = 100000, price_yearly_idr = 1000000 WHERE slug = 'database-besar' AND price_monthly_idr = 199000 AND price_yearly_idr = 1990000;
UPDATE packages SET price_monthly_idr = 25000, price_yearly_idr = 250000 WHERE slug = 'lengkap-kecil' AND price_monthly_idr = 149000 AND price_yearly_idr = 1490000;
UPDATE packages SET price_monthly_idr = 125000, price_yearly_idr = 1250000 WHERE slug = 'lengkap-sedang' AND price_monthly_idr = 299000 AND price_yearly_idr = 2990000;
UPDATE packages SET price_monthly_idr = 250000, price_yearly_idr = 2500000 WHERE slug = 'lengkap-besar' AND price_monthly_idr = 599000 AND price_yearly_idr = 5990000;
