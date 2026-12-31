ALTER TABLE client_databases
  -- Days that the client paid to keep daily backups. 0 without the add-on.
  ADD COLUMN backup_days SMALLINT UNSIGNED NOT NULL DEFAULT 0 AFTER restore_request;
