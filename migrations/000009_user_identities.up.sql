-- Google accounts that may sign in to a user. A user without a password has an
-- empty password_hash, which never matches.
CREATE TABLE user_identities (
  provider   ENUM('google') NOT NULL,
  -- The provider's permanent account ID. Email addresses can change hands.
  subject    VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  user_id    BIGINT UNSIGNED NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (provider, subject),
  UNIQUE KEY uq_user_identities_user (user_id, provider),
  CONSTRAINT fk_user_identities_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
