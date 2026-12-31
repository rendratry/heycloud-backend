ALTER TABLE deployments
  DROP FOREIGN KEY fk_deployments_update_upload,
  DROP COLUMN update_upload_id,
  DROP COLUMN update_error,
  DROP COLUMN update_state;
