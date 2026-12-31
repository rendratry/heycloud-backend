-- What an order's services cost per term, one row per package. A paid upgrade
-- replaces a row, and renewals add them up. On an upgrade invoice the row is
-- the new package.
CREATE TABLE order_items (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  invoice_id  BIGINT UNSIGNED NOT NULL,
  product     ENUM('landing_page','backend','database','bundle') NOT NULL,
  -- NULL only for bundles from before this table whose package was changed.
  package_id  BIGINT UNSIGNED NULL,
  -- On upgrades: the package that was in use when the price was calculated.
  replaces_id BIGINT UNSIGNED NULL,
  name        VARCHAR(255) NOT NULL,
  -- Per billing cycle, without voucher.
  price_idr   BIGINT UNSIGNED NOT NULL,
  UNIQUE KEY uq_order_items_product (invoice_id, product),
  CONSTRAINT fk_order_items_invoice FOREIGN KEY (invoice_id) REFERENCES invoices (id),
  CONSTRAINT fk_order_items_package FOREIGN KEY (package_id) REFERENCES packages (id),
  CONSTRAINT fk_order_items_replaces FOREIGN KEY (replaces_id) REFERENCES packages (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- A website and an application on one order are a bundle.
INSERT INTO order_items (invoice_id, product, package_id, name, price_idr)
SELECT i.id, 'bundle',
    (SELECT MIN(b.id) FROM packages b WHERE b.product = 'bundle' AND b.bundle_landing_page_id = s.package_id
      AND b.bundle_backend_id = a.package_id AND b.bundle_database_id = c.package_id),
    i.description, i.subtotal_idr
  FROM invoices i
  JOIN deployments s ON s.invoice_id = i.id
  JOIN packages sp ON sp.id = s.package_id AND sp.product = 'landing_page'
  JOIN deployments a ON a.invoice_id = i.id
  JOIN packages ap ON ap.id = a.package_id AND ap.product = 'backend'
  LEFT JOIN client_databases c ON c.invoice_id = i.id
  WHERE i.renewal_of IS NULL;

-- A database that was ordered together with its backend gets its list price,
-- and the backend the rest.
INSERT INTO order_items (invoice_id, product, package_id, name, price_idr)
SELECT i.id, 'database', c.package_id, p.name,
    IF(EXISTS (SELECT 1 FROM deployments d WHERE d.invoice_id = i.id),
      LEAST(i.subtotal_idr, IF(i.billing_cycle = 'yearly', p.price_yearly_idr, p.price_monthly_idr)), i.subtotal_idr)
  FROM invoices i
  JOIN client_databases c ON c.invoice_id = i.id
  JOIN packages p ON p.id = c.package_id
  WHERE i.renewal_of IS NULL AND NOT EXISTS (SELECT 1 FROM order_items x WHERE x.invoice_id = i.id);

INSERT INTO order_items (invoice_id, product, package_id, name, price_idr)
SELECT i.id, p.product, d.package_id, p.name,
    i.subtotal_idr - COALESCE((SELECT x.price_idr FROM order_items x WHERE x.invoice_id = i.id AND x.product = 'database'), 0)
  FROM invoices i
  JOIN deployments d ON d.invoice_id = i.id
  JOIN packages p ON p.id = d.package_id
  WHERE i.renewal_of IS NULL AND NOT EXISTS (SELECT 1 FROM order_items x WHERE x.invoice_id = i.id AND x.product = 'bundle');

ALTER TABLE invoices
  -- Set on upgrades: the order whose services get a bigger package.
  ADD COLUMN upgrade_of BIGINT UNSIGNED NULL AFTER renewal_of,
  ADD KEY idx_invoices_upgrade (upgrade_of, status),
  ADD CONSTRAINT fk_invoices_upgrade FOREIGN KEY (upgrade_of) REFERENCES invoices (id);

ALTER TABLE deployments
  -- Set from a paid upgrade until it is deployed: the package that still runs.
  ADD COLUMN resized_from BIGINT UNSIGNED NULL AFTER package_id,
  ADD CONSTRAINT fk_deployments_resized_from FOREIGN KEY (resized_from) REFERENCES packages (id);
