-- Updates of client applications. The old version keeps running meanwhile, so
-- the status stays active and the update has a state of its own.
ALTER TABLE deployments
  ADD COLUMN update_state ENUM('none','queued','running','failed') NOT NULL DEFAULT 'none',
  -- Why the last update failed, in Indonesian for the client.
  ADD COLUMN update_error VARCHAR(500) NULL,
  -- The ZIP of an unfinished update. It becomes upload_id once it runs.
  ADD COLUMN update_upload_id BIGINT UNSIGNED NULL,
  ADD CONSTRAINT fk_deployments_update_upload FOREIGN KEY (update_upload_id) REFERENCES app_uploads (id);
