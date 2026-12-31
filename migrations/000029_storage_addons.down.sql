UPDATE site_templates SET fields = REPLACE(CAST(fields AS CHAR), '"type": "image"', '"type": "url"');
DROP TABLE site_photos;
ALTER TABLE deployments DROP COLUMN files_limit_mb, DROP COLUMN extra_storage_ends_at, DROP COLUMN extra_storage_gb, DROP COLUMN storage_gb;
DELETE FROM order_items WHERE product IN ('landing_page_storage','backend_storage');
ALTER TABLE order_items
  DROP FOREIGN KEY fk_order_items_addon,
  DROP COLUMN ends,
  DROP COLUMN amount,
  DROP COLUMN addon_id,
  MODIFY product ENUM('landing_page','backend','database','bundle') NOT NULL;
DROP TABLE addons;
