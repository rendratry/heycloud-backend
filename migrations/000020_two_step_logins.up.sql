-- The second login step. Superadmins and admins without a row have to set it up at
-- the next login. Clients may do without.
CREATE TABLE two_step_logins (
  user_id                  BIGINT UNSIGNED NOT NULL PRIMARY KEY,
  encrypted_secret         VARCHAR(255) NOT NULL,
  -- JSON array of the codes that were not used yet.
  encrypted_recovery_codes VARCHAR(1000) NOT NULL,
  -- The 30 second period of the last accepted code, so that none works twice.
  last_period              BIGINT NOT NULL,
  -- Wrong codes in a row, and when the next one may be tried after too many.
  failed_attempts          INT UNSIGNED NOT NULL DEFAULT 0,
  locked_until             BIGINT NOT NULL DEFAULT 0,
  created_at               BIGINT NOT NULL,
  updated_at               BIGINT NOT NULL,
  CONSTRAINT fk_two_step_logins_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
