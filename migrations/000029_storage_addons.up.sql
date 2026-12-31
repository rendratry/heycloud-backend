-- What clients can buy on top of a package, for one service. The superadmin sets
-- the sizes and prices. A new kind of add-on is one more value of kind.
CREATE TABLE addons (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  kind              ENUM('storage') NOT NULL,
  -- For storage: GB.
  amount            INT UNSIGNED NOT NULL,
  price_monthly_idr BIGINT UNSIGNED NOT NULL,
  price_yearly_idr  BIGINT UNSIGNED NOT NULL,
  is_active         BOOLEAN NOT NULL DEFAULT TRUE,
  created_at        BIGINT NOT NULL,
  updated_at        BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- An order holds the add-ons of one kind for one service as one row with an own
-- product, however often the client bought more.
ALTER TABLE order_items
  MODIFY product ENUM('landing_page','backend','database','bundle','landing_page_storage','backend_storage') NOT NULL,
  ADD COLUMN addon_id BIGINT UNSIGNED NULL AFTER replaces_id,
  ADD COLUMN amount INT UNSIGNED NOT NULL DEFAULT 0 AFTER addon_id,
  -- The client gives the add-on back at the next renewal.
  ADD COLUMN ends BOOLEAN NOT NULL DEFAULT FALSE AFTER amount,
  ADD CONSTRAINT fk_order_items_addon FOREIGN KEY (addon_id) REFERENCES addons (id);

ALTER TABLE deployments
  -- What the package offered before the superadmin lowered it. The larger of
  -- this and the package counts.
  ADD COLUMN storage_gb INT UNSIGNED NOT NULL DEFAULT 0 AFTER resized_from,
  ADD COLUMN extra_storage_gb INT UNSIGNED NOT NULL DEFAULT 0 AFTER storage_gb,
  -- The client gave the extra storage back, and paid for it until then.
  ADD COLUMN extra_storage_ends_at BIGINT NULL AFTER extra_storage_gb,
  -- The limit that the node enforces now. 0 means unknown.
  ADD COLUMN files_limit_mb INT UNSIGNED NOT NULL DEFAULT 0 AFTER files_node_id;

-- Photos on landing pages. The files are in UPLOAD_DIR/photos.
CREATE TABLE site_photos (
  name          VARCHAR(40) NOT NULL PRIMARY KEY,
  deployment_id BIGINT UNSIGNED NOT NULL,
  size_bytes    BIGINT UNSIGNED NOT NULL,
  created_at    BIGINT NOT NULL,
  KEY idx_site_photos_deployment (deployment_id, created_at),
  CONSTRAINT fk_site_photos_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

UPDATE packages SET features = JSON_SET(features, '$.storage_gb', 1)
  WHERE product = 'landing_page' AND COALESCE(features->'$.storage_gb', 0) = 0;

-- The price list shows the storage from the setting now, so the lines that were
-- typed for it go away.
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', 'Penyimpanan berkas % GB', NULL, '$.items')))
  WHERE product = 'backend' AND JSON_SEARCH(features, 'one', 'Penyimpanan berkas % GB', NULL, '$.items') IS NOT NULL;
UPDATE packages SET features = JSON_REMOVE(features, JSON_UNQUOTE(JSON_SEARCH(features, 'one', '% GB file storage', NULL, '$.items_en')))
  WHERE product = 'backend' AND JSON_SEARCH(features, 'one', '% GB file storage', NULL, '$.items_en') IS NOT NULL;

-- The photo fields of the built-in templates take uploads. Links still work.
UPDATE site_templates SET fields = REPLACE(REPLACE(REPLACE(
    REGEXP_REPLACE(CAST(fields AS CHAR), '("key": "photo_url", "hint": "[^"]*", "type": )"url"', '$1"image"'),
    '"Tautan foto utama"', '"Foto utama"'), '"Tautan foto"', '"Foto"'),
    '"Alamat gambar yang diawali https://. Boleh dikosongkan."', '"Boleh dikosongkan."');
