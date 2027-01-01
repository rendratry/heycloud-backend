-- Without its limits this voucher would be free for everyone.
UPDATE vouchers SET is_active = FALSE WHERE new_user_days IS NOT NULL OR smallest_only;
ALTER TABLE vouchers DROP COLUMN smallest_only, DROP COLUMN new_user_days;
