DELETE FROM backups WHERE content = 'files';
ALTER TABLE backups ADD COLUMN client_database_id BIGINT UNSIGNED NULL AFTER id;
UPDATE backups k JOIN client_databases b ON b.live_deployment_id = k.deployment_id SET k.client_database_id = b.id;
DELETE FROM backups WHERE client_database_id IS NULL;
ALTER TABLE backups
  DROP FOREIGN KEY fk_backups_deployment,
  DROP KEY idx_backups_deployment,
  DROP COLUMN deployment_id,
  DROP COLUMN content,
  DROP COLUMN fingerprint,
  DROP COLUMN unchanged_at,
  MODIFY client_database_id BIGINT UNSIGNED NOT NULL,
  ADD KEY idx_database_backups_database (client_database_id, status, id),
  ADD CONSTRAINT fk_database_backups_database FOREIGN KEY (client_database_id) REFERENCES client_databases (id),
  RENAME TO database_backups;
ALTER TABLE deployments
  DROP FOREIGN KEY fk_deployments_files_node,
  DROP COLUMN storage_folders,
  DROP COLUMN files_node_id,
  DROP COLUMN files_used_mb,
  DROP COLUMN files_folders,
  DROP COLUMN files_checked_at,
  DROP COLUMN files_created_at,
  DROP COLUMN files_restore;
