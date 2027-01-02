-- Running services that move to another node without going offline.
CREATE TABLE deployment_moves (
  id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  deployment_id   BIGINT UNSIGNED NOT NULL,
  -- NULL once a node of a finished move was deleted.
  from_node_id    BIGINT UNSIGNED NULL,
  to_node_id      BIGINT UNSIGNED NULL,
  -- queued, copying: the old node serves, and the move can be cancelled.
  -- switching: visitors wait for the last changes. reverting: back to the old node.
  -- opening: the new node has the service, and must let visitors in.
  -- relaying: the new node serves, and the old one forwards and keeps its copy.
  status          ENUM('queued','copying','switching','reverting','opening','relaying','done','failed','cancelled') NOT NULL DEFAULT 'queued',
  -- One move per service at a time.
  open_deployment_id BIGINT UNSIGNED AS (IF(status IN ('done','failed','cancelled'), NULL, deployment_id)) STORED,
  requested_by    BIGINT UNSIGNED NULL,
  -- FALSE gives up when the pause would take more than a few minutes.
  allow_long_pause BOOLEAN NOT NULL DEFAULT FALSE,
  cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
  -- Ends the forwarding without waiting for keep_until.
  finish_requested BOOLEAN NOT NULL DEFAULT FALSE,
  -- A custom domain still has the address of the old node.
  domain_on_old   BOOLEAN NOT NULL DEFAULT FALSE,
  error_code      VARCHAR(40) NOT NULL DEFAULT '',
  error           VARCHAR(1000) NOT NULL DEFAULT '',
  size_mb         INT UNSIGNED NULL,
  estimate_ms     BIGINT UNSIGNED NULL,
  pause_ms        BIGINT UNSIGNED NULL,
  started_at      BIGINT NULL,
  switched_at     BIGINT NULL,
  -- The old copy stays at least until then. NULL until the old node forwards visitors.
  keep_until      BIGINT NULL,
  finished_at     BIGINT NULL,
  created_at      BIGINT NOT NULL,
  updated_at      BIGINT NOT NULL,
  UNIQUE KEY uq_deployment_moves_open (open_deployment_id),
  KEY idx_deployment_moves_deployment (deployment_id, id),
  KEY idx_deployment_moves_status (status),
  CONSTRAINT fk_deployment_moves_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  CONSTRAINT fk_deployment_moves_from FOREIGN KEY (from_node_id) REFERENCES vps_nodes (id) ON DELETE SET NULL,
  CONSTRAINT fk_deployment_moves_to FOREIGN KEY (to_node_id) REFERENCES vps_nodes (id) ON DELETE SET NULL,
  CONSTRAINT fk_deployment_moves_user FOREIGN KEY (requested_by) REFERENCES users (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
