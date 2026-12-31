-- Services that look like they mine cryptocurrency, for staff to decide on.
CREATE TABLE mining_cases (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  deployment_id BIGINT UNSIGNED NOT NULL,
  -- certain: a known miner or pool was seen. suspected: it only behaves like one.
  level         ENUM('suspected','certain') NOT NULL,
  -- [{"kind": "...", "detail": "...", "count": 0}], see domain.MiningSignal.
  signals       JSON NOT NULL,
  status        ENUM('open','suspended','safe') NOT NULL DEFAULT 'open',
  detected_at   BIGINT NOT NULL,
  last_seen_at  BIGINT NOT NULL,
  resolved_at   BIGINT NULL,
  -- Who decided.
  resolved_by   BIGINT UNSIGNED NULL,
  -- At most one open case per service.
  open_deployment_id BIGINT UNSIGNED GENERATED ALWAYS AS (IF(status = 'open', deployment_id, NULL)) VIRTUAL,
  UNIQUE KEY uq_mining_cases_open (open_deployment_id),
  KEY idx_mining_cases_status (status, resolved_at),
  KEY idx_mining_cases_deployment (deployment_id),
  CONSTRAINT fk_mining_cases_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  CONSTRAINT fk_mining_cases_user FOREIGN KEY (resolved_by) REFERENCES users (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

ALTER TABLE deployments
  -- Suspended by staff because it mined. Only staff can lift this.
  ADD COLUMN suspended_mining BOOLEAN NOT NULL DEFAULT FALSE AFTER suspended_unpaid;
