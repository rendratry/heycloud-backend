-- Discount codes. How often a voucher was used is counted from invoices, so
-- there is no counter that could drift.
CREATE TABLE vouchers (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  code              VARCHAR(32)  NOT NULL,
  -- Only shown to superadmins.
  note              VARCHAR(200) NOT NULL DEFAULT '',
  discount_type     ENUM('percent','fixed') NOT NULL,
  -- Percent, or rupiah.
  discount_value    BIGINT UNSIGNED NOT NULL,
  max_discount_idr  BIGINT UNSIGNED NULL,
  min_order_idr     BIGINT UNSIGNED NOT NULL DEFAULT 0,
  -- JSON list of products. Empty means every product.
  products          JSON NOT NULL,
  -- NULL means both cycles.
  billing_cycle     ENUM('monthly','yearly') NULL,
  -- NULL means unlimited.
  max_uses          INT UNSIGNED NULL,
  max_uses_per_user INT UNSIGNED NULL,
  starts_at         BIGINT NULL,
  ends_at           BIGINT NULL,
  is_active         BOOLEAN NOT NULL DEFAULT TRUE,
  created_at        BIGINT NOT NULL,
  updated_at        BIGINT NOT NULL,
  UNIQUE KEY uq_vouchers_code (code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- amount_idr stays what the client pays: subtotal_idr - discount_idr.
ALTER TABLE invoices
  ADD COLUMN subtotal_idr BIGINT UNSIGNED NOT NULL DEFAULT 0 AFTER description,
  ADD COLUMN discount_idr BIGINT UNSIGNED NOT NULL DEFAULT 0 AFTER subtotal_idr,
  ADD COLUMN voucher_id   BIGINT UNSIGNED NULL AFTER amount_idr,
  -- The code as it was when ordering.
  ADD COLUMN voucher_code VARCHAR(32) NULL AFTER voucher_id,
  ADD KEY idx_invoices_voucher (voucher_id, status, user_id),
  ADD CONSTRAINT fk_invoices_voucher FOREIGN KEY (voucher_id) REFERENCES vouchers (id);

UPDATE invoices SET subtotal_idr = amount_idr;
