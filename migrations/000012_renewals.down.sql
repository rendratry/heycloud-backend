ALTER TABLE deployments DROP KEY idx_deployments_expiry, DROP COLUMN suspended_unpaid;
ALTER TABLE invoices
  DROP FOREIGN KEY fk_invoices_renewal,
  DROP KEY idx_invoices_renewal,
  DROP COLUMN renewal_of,
  DROP COLUMN period_start,
  DROP COLUMN period_end,
  DROP COLUMN payment_expires_at,
  DROP COLUMN renewal_notice;
