-- New nodes are prepared over SSH before they receive sites.
ALTER TABLE vps_nodes
  -- none: added before automatic setup existed, and prepared by hand.
  ADD COLUMN setup_status ENUM('none','queued','running','ready','failed') NOT NULL DEFAULT 'queued' AFTER status,
  ADD COLUMN setup_error  VARCHAR(1000) NOT NULL DEFAULT '' AFTER setup_status,
  -- Whether sites can be placed here. A failed repeat of the setup keeps it.
  ADD COLUMN is_prepared  BOOLEAN NOT NULL DEFAULT FALSE AFTER setup_error;

UPDATE vps_nodes SET setup_status = 'none', is_prepared = TRUE;

CREATE TABLE node_logs (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  vps_node_id BIGINT UNSIGNED NOT NULL,
  level       ENUM('info','warn','error') NOT NULL DEFAULT 'info',
  message     TEXT NOT NULL,
  created_at  BIGINT NOT NULL,
  KEY idx_node_logs_node (vps_node_id, id),
  CONSTRAINT fk_node_logs_node FOREIGN KEY (vps_node_id) REFERENCES vps_nodes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
