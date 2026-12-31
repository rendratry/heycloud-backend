ALTER TABLE invoices
  DROP FOREIGN KEY fk_invoices_voucher,
  DROP KEY idx_invoices_voucher,
  DROP COLUMN voucher_code,
  DROP COLUMN voucher_id,
  DROP COLUMN discount_idr,
  DROP COLUMN subtotal_idr;

DROP TABLE vouchers;
