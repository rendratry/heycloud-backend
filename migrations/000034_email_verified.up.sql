-- When the client proved that their current address is theirs. NULL means never.
ALTER TABLE users ADD COLUMN email_verified_at BIGINT NULL AFTER email;
