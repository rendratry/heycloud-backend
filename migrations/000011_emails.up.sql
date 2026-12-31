-- Emails waiting to be sent, and a record of those that were. They are written
-- in the transaction that causes them and sent in the background.
CREATE TABLE emails (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  -- Names the event. A second email with the same key is dropped.
  dedupe_key        VARCHAR(190) CHARACTER SET ascii COLLATE ascii_bin NULL,
  recipient         VARCHAR(190) NOT NULL,
  subject           VARCHAR(255) NOT NULL,
  -- Encrypted, because it can hold a password reset link. Removed at the end.
  encrypted_content MEDIUMTEXT NULL,
  status            ENUM('queued','sent','failed') NOT NULL DEFAULT 'queued',
  attempts          INT UNSIGNED NOT NULL DEFAULT 0,
  next_attempt_at   BIGINT NOT NULL,
  -- Not worth sending after this.
  expires_at        BIGINT NOT NULL,
  last_error        VARCHAR(500) NOT NULL DEFAULT '',
  sent_at           BIGINT NULL,
  created_at        BIGINT NOT NULL,
  UNIQUE KEY uq_emails_dedupe (dedupe_key),
  KEY idx_emails_due (status, next_attempt_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
