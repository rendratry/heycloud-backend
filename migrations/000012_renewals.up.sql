ALTER TABLE invoices
  -- Set on renewals: the order whose services get another term.
  ADD COLUMN renewal_of BIGINT UNSIGNED NULL AFTER deployment_id,
  -- The term this invoice pays for. An unpaid renewal starts where the current
  -- term ends; the final dates are set when the money arrives.
  ADD COLUMN period_start BIGINT NULL AFTER billing_cycle,
  ADD COLUMN period_end BIGINT NULL AFTER period_start,
  -- When payment_url stops working. NULL means at due_at.
  ADD COLUMN payment_expires_at BIGINT NULL AFTER payment_url,
  -- The last reminder that was sent, see domain.RenewalNotice.
  ADD COLUMN renewal_notice TINYINT UNSIGNED NOT NULL DEFAULT 0,
  ADD KEY idx_invoices_renewal (renewal_of, period_start),
  ADD CONSTRAINT fk_invoices_renewal FOREIGN KEY (renewal_of) REFERENCES invoices (id);

ALTER TABLE deployments
  -- Suspended because a renewal was not paid. Paying lifts only this kind of
  -- suspension, never one by an admin.
  ADD COLUMN suspended_unpaid BOOLEAN NOT NULL DEFAULT FALSE AFTER status,
  ADD KEY idx_deployments_expiry (expires_at);
