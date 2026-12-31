DELETE FROM deployment_logs WHERE action IN ('backup', 'restore');
ALTER TABLE deployment_logs
  MODIFY action ENUM('provision','restart','suspend','unsuspend','migrate','health_check') NOT NULL;
ALTER TABLE client_databases DROP COLUMN restore_request;
DROP TABLE database_backups;
