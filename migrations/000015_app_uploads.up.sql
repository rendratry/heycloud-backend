-- Projects that clients uploaded as a ZIP. Only approved ones get a row.
CREATE TABLE app_uploads (
  id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id        BIGINT UNSIGNED NOT NULL,
  -- The client's name for the ZIP, only for display.
  file_name      VARCHAR(200) NOT NULL,
  -- The repacked project in UPLOAD_DIR, and what it must still look like.
  storage_name   VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  sha256         CHAR(64) CHARACTER SET ascii NOT NULL,
  -- The detected tech stack, see internal/projectzip/detect.go.
  kind           VARCHAR(20) CHARACTER SET ascii NOT NULL,
  file_count     INT UNSIGNED NOT NULL,
  unpacked_bytes BIGINT UNSIGNED NOT NULL,
  -- JSON list of folders that were left out.
  skipped        JSON NOT NULL,
  created_at     BIGINT NOT NULL,
  UNIQUE KEY uq_app_uploads_storage_name (storage_name),
  KEY idx_app_uploads_user (user_id),
  CONSTRAINT fk_app_uploads_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- zip_app: built on the node from an upload.
ALTER TABLE deployments
  MODIFY template_type ENUM('company_profile','product_catalog','static_site','docker_app','page','git_app','zip_app') NOT NULL,
  ADD COLUMN upload_id BIGINT UNSIGNED NULL AFTER repo_or_image,
  ADD CONSTRAINT fk_deployments_upload FOREIGN KEY (upload_id) REFERENCES app_uploads (id);
