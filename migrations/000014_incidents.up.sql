-- Times during which a server or a website did not answer.
CREATE TABLE incidents (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  vps_node_id   BIGINT UNSIGNED NOT NULL,
  -- NULL when the whole server is down.
  deployment_id BIGINT UNSIGNED NULL,
  reason        VARCHAR(500) NOT NULL,
  started_at    BIGINT NOT NULL,
  ended_at      BIGINT NULL,
  -- FALSE when it ended because we stopped watching, for example after a suspension.
  is_recovered  BOOLEAN NOT NULL DEFAULT FALSE,
  KEY idx_incidents_ended (ended_at),
  CONSTRAINT fk_incidents_node FOREIGN KEY (vps_node_id) REFERENCES vps_nodes (id) ON DELETE CASCADE,
  CONSTRAINT fk_incidents_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
