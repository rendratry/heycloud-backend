ALTER TABLE users
  -- Names the profile photo in user_avatars. NULL without one.
  ADD COLUMN avatar_key      VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
  -- Part of every session. Raising it signs the user out everywhere.
  ADD COLUMN session_version INT UNSIGNED NOT NULL DEFAULT 0,
  -- Emails the client can do without. All others are always sent.
  ADD COLUMN email_reminders BOOLEAN NOT NULL DEFAULT TRUE,
  ADD COLUMN email_tickets   BOOLEAN NOT NULL DEFAULT TRUE,
  -- The row stays for the invoices, without personal data.
  ADD COLUMN deleted_at      BIGINT NULL;

-- Photos are re-encoded to a small JPEG, so they fit in the database and its backups.
CREATE TABLE user_avatars (
  -- Random, because whoever knows it can see the photo.
  avatar_key VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  user_id    BIGINT UNSIGNED NOT NULL,
  jpeg       MEDIUMBLOB NOT NULL,
  created_at BIGINT NOT NULL,
  UNIQUE KEY uq_user_avatars_user (user_id),
  CONSTRAINT fk_user_avatars_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- What a client wants on invoices besides the name and email of the account.
CREATE TABLE billing_profiles (
  user_id    BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  company    VARCHAR(120) NOT NULL DEFAULT '',
  address    VARCHAR(300) NOT NULL DEFAULT '',
  -- NPWP or NIK, digits only.
  tax_id     VARCHAR(16) NOT NULL DEFAULT '',
  updated_at BIGINT NOT NULL,
  CONSTRAINT fk_billing_profiles_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Who a paid invoice was billed to, see domain.Buyer. Later changes of the
-- account, or its deletion, must not rewrite a paid invoice.
ALTER TABLE invoices ADD COLUMN buyer JSON NULL;
UPDATE invoices i JOIN users u ON u.id = i.user_id
  SET i.buyer = JSON_OBJECT('name', u.name, 'email', u.email, 'company', '', 'address', '', 'tax_id', '')
  WHERE i.status = 'paid';
