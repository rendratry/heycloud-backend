-- Folders of an application that outlive its container.
ALTER TABLE deployments
  -- JSON list of the folders the client added to the automatic ones.
  ADD COLUMN storage_folders JSON NULL AFTER encrypted_env,
  -- Where the files live. Differs from the backend's node during a migration,
  -- and is null while there are none.
  ADD COLUMN files_node_id BIGINT UNSIGNED NULL AFTER storage_folders,
  ADD COLUMN files_used_mb INT UNSIGNED NOT NULL DEFAULT 0 AFTER files_node_id,
  -- JSON list of the folders that are kept, as last seen on the node.
  ADD COLUMN files_folders JSON NULL AFTER files_used_mb,
  ADD COLUMN files_checked_at BIGINT NULL AFTER files_folders,
  ADD COLUMN files_created_at BIGINT NULL AFTER files_checked_at,
  -- Set from the request of a restore until its files are in place.
  ADD COLUMN files_restore JSON NULL AFTER files_created_at,
  ADD CONSTRAINT fk_deployments_files_node FOREIGN KEY (files_node_id) REFERENCES vps_nodes (id);

-- Backends had no storage. The seeded ones get the sizes of the databases.
UPDATE packages SET
  features = JSON_ARRAY_APPEND(JSON_SET(features, '$.storage_gb', ELT(FIELD(slug, 'backend-kecil', 'backend-sedang', 'backend-besar'), 1, 5, 20)),
    '$.items', CONCAT('Penyimpanan berkas ', ELT(FIELD(slug, 'backend-kecil', 'backend-sedang', 'backend-besar'), 1, 5, 20), ' GB'))
  WHERE product = 'backend' AND slug IN ('backend-kecil', 'backend-sedang', 'backend-besar') AND COALESCE(features->'$.storage_gb', 0) = 0;
UPDATE packages SET features = JSON_SET(features, '$.storage_gb', 1)
  WHERE product = 'backend' AND COALESCE(features->'$.storage_gb', 0) = 0;

-- Backups now belong to a deployment and hold its database or its files.
ALTER TABLE database_backups
  ADD COLUMN deployment_id BIGINT UNSIGNED NULL AFTER id,
  ADD COLUMN content ENUM('database','files') NOT NULL DEFAULT 'database' AFTER deployment_id,
  -- State of the files, to skip a backup when nothing changed.
  ADD COLUMN fingerprint VARCHAR(100) NOT NULL DEFAULT '' AFTER size_bytes,
  -- When the files were last found to be the same as in this backup.
  ADD COLUMN unchanged_at BIGINT NULL AFTER finished_at;
UPDATE database_backups k JOIN client_databases b ON b.id = k.client_database_id SET k.deployment_id = b.deployment_id;
ALTER TABLE database_backups
  DROP FOREIGN KEY fk_database_backups_database,
  DROP KEY idx_database_backups_database,
  DROP COLUMN client_database_id,
  MODIFY deployment_id BIGINT UNSIGNED NOT NULL,
  ADD KEY idx_backups_deployment (deployment_id, content, status, id),
  ADD CONSTRAINT fk_backups_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  RENAME TO backups;
