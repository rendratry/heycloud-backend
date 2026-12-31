-- Encrypted copies of client databases, kept in S3-compatible storage.
CREATE TABLE database_backups (
  id                 BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  client_database_id BIGINT UNSIGNED NOT NULL,
  -- before_restore: what a restore replaced.
  kind               ENUM('scheduled','manual','before_restore') NOT NULL,
  status             ENUM('queued','running','ready','failed') NOT NULL DEFAULT 'queued',
  storage_key        VARCHAR(255) NOT NULL DEFAULT '',
  size_bytes         BIGINT UNSIGNED NOT NULL DEFAULT 0,
  error              VARCHAR(1000) NOT NULL DEFAULT '',
  started_at         BIGINT NULL,
  finished_at        BIGINT NULL,
  created_at         BIGINT NOT NULL,
  KEY idx_database_backups_database (client_database_id, status, id),
  KEY idx_database_backups_status (status, created_at),
  CONSTRAINT fk_database_backups_database FOREIGN KEY (client_database_id) REFERENCES client_databases (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

ALTER TABLE client_databases
  -- Set from the request of a restore until its data is in place.
  ADD COLUMN restore_request JSON NULL;

ALTER TABLE deployment_logs
  MODIFY action ENUM('provision','restart','suspend','unsuspend','migrate','health_check','backup','restore') NOT NULL;
