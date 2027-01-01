-- NULL means every client. Otherwise only clients who signed up at most this
-- many days ago, and only one package of the order is discounted.
ALTER TABLE vouchers
  ADD COLUMN new_user_days INT UNSIGNED NULL AFTER billing_cycle,
  -- Only the cheapest size on sale of each product.
  ADD COLUMN smallest_only BOOLEAN NOT NULL DEFAULT FALSE AFTER new_user_days;

-- The first month free: one Landing Page, Backend or Database of the smallest
-- size, ordered within 14 days. Superadmins change or stop it at /admin/vouchers.
INSERT IGNORE INTO vouchers
  (code, note, discount_type, discount_value, products, billing_cycle, new_user_days, smallest_only, max_uses, max_uses_per_user, created_at, updated_at)
VALUES
  ('GRATIS1BULAN', 'Gratis 1 bulan untuk pengguna baru', 'percent', 100, '["landing_page","backend","database"]', 'monthly', 14, TRUE, 100, 1,
   CAST(UNIX_TIMESTAMP(NOW(3)) * 1000 AS SIGNED), CAST(UNIX_TIMESTAMP(NOW(3)) * 1000 AS SIGNED));
