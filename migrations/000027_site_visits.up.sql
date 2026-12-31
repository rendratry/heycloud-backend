-- Visitors per service and day. The servers count them and only keep a week.
CREATE TABLE site_visits (
  deployment_id BIGINT UNSIGNED NOT NULL,
  -- Midnight in Jakarta.
  day           BIGINT NOT NULL,
  -- A service that moves is counted by two servers on that day. No foreign key,
  -- because the visitors stay when the server is removed.
  vps_node_id   BIGINT UNSIGNED NOT NULL,
  visitors      BIGINT NOT NULL,
  page_views    BIGINT NOT NULL,
  PRIMARY KEY (deployment_id, day, vps_node_id),
  CONSTRAINT fk_site_visits_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
