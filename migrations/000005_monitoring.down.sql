DROP TABLE node_logs;
ALTER TABLE vps_nodes
  DROP COLUMN is_prepared,
  DROP COLUMN setup_error,
  DROP COLUMN setup_status;
