-- Every *_at column is Unix epoch milliseconds (UTC).

CREATE TABLE users (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name          VARCHAR(120) NOT NULL,
  email         VARCHAR(190) NOT NULL,
  phone         VARCHAR(20)  NOT NULL DEFAULT '',
  password_hash VARCHAR(100) NOT NULL,
  role          ENUM('client','superadmin') NOT NULL DEFAULT 'client',
  created_at    BIGINT NOT NULL,
  updated_at    BIGINT NOT NULL,
  UNIQUE KEY uq_users_email (email),
  KEY idx_users_role (role)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE vps_nodes (
  id                   BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name                 VARCHAR(120) NOT NULL,
  provider             VARCHAR(60)  NOT NULL,
  region               VARCHAR(60)  NOT NULL,
  ip_address           VARCHAR(45)  NOT NULL,
  ssh_port             INT UNSIGNED NOT NULL DEFAULT 22,
  ssh_user             VARCHAR(64)  NOT NULL,
  auth_type            ENUM('ssh_key','password') NOT NULL,
  encrypted_credential TEXT NOT NULL,
  -- Public host key pinned on first successful connection.
  ssh_host_key         TEXT NULL,
  max_deployments      INT UNSIGNED NOT NULL,
  current_deployments  INT UNSIGNED NOT NULL DEFAULT 0,
  cpu_cores            INT UNSIGNED NOT NULL DEFAULT 0,
  ram_mb               INT UNSIGNED NOT NULL DEFAULT 0,
  disk_gb              INT UNSIGNED NOT NULL DEFAULT 0,
  status               ENUM('active','maintenance','offline','full') NOT NULL DEFAULT 'active',
  tags                 JSON NOT NULL,
  last_checked_at      BIGINT NULL,
  created_at           BIGINT NOT NULL,
  updated_at           BIGINT NOT NULL,
  UNIQUE KEY uq_vps_nodes_endpoint (ip_address, ssh_port),
  KEY idx_vps_nodes_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE packages (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  slug              VARCHAR(60)  NOT NULL,
  name              VARCHAR(120) NOT NULL,
  description       VARCHAR(500) NOT NULL DEFAULT '',
  price_monthly_idr BIGINT UNSIGNED NOT NULL,
  price_yearly_idr  BIGINT UNSIGNED NOT NULL,
  features          JSON NOT NULL,
  target_node_tag   VARCHAR(60) NOT NULL DEFAULT '',
  is_active         BOOLEAN NOT NULL DEFAULT TRUE,
  created_at        BIGINT NOT NULL,
  UNIQUE KEY uq_packages_slug (slug)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE deployments (
  id               BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id          BIGINT UNSIGNED NOT NULL,
  package_id       BIGINT UNSIGNED NOT NULL,
  vps_node_id      BIGINT UNSIGNED NULL,
  -- Node still serving the site while a migration is in flight.
  previous_node_id BIGINT UNSIGNED NULL,
  site_name        VARCHAR(120) NOT NULL,
  subdomain        VARCHAR(63)  NULL,
  custom_domain    VARCHAR(253) NULL,
  template_type    ENUM('company_profile','product_catalog','static_site','docker_app') NOT NULL,
  repo_or_image    VARCHAR(300) NOT NULL DEFAULT '',
  container_port   INT UNSIGNED NOT NULL DEFAULT 80,
  -- cancelled: the first invoice was never paid and the hostname was released.
  status           ENUM('pending_payment','queued','provisioning','active','suspended','failed','cancelled') NOT NULL DEFAULT 'pending_payment',
  ssl_status       ENUM('pending','active','failed') NOT NULL DEFAULT 'pending',
  deployed_at      BIGINT NULL,
  expires_at       BIGINT NULL,
  created_at       BIGINT NOT NULL,
  updated_at       BIGINT NOT NULL,
  UNIQUE KEY uq_deployments_subdomain (subdomain),
  UNIQUE KEY uq_deployments_custom_domain (custom_domain),
  KEY idx_deployments_user (user_id, created_at),
  KEY idx_deployments_status (status),
  CONSTRAINT fk_deployments_user FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT fk_deployments_package FOREIGN KEY (package_id) REFERENCES packages (id),
  CONSTRAINT fk_deployments_node FOREIGN KEY (vps_node_id) REFERENCES vps_nodes (id),
  CONSTRAINT fk_deployments_previous_node FOREIGN KEY (previous_node_id) REFERENCES vps_nodes (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE invoices (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  invoice_number    VARCHAR(30) NOT NULL,
  user_id           BIGINT UNSIGNED NOT NULL,
  deployment_id     BIGINT UNSIGNED NOT NULL,
  amount_idr        BIGINT UNSIGNED NOT NULL,
  billing_cycle     ENUM('monthly','yearly') NOT NULL,
  status            ENUM('unpaid','paid','expired','cancelled') NOT NULL DEFAULT 'unpaid',
  payment_provider  VARCHAR(30)  NOT NULL DEFAULT 'ipaymu',
  payment_reference VARCHAR(190) NULL,
  payment_url       VARCHAR(500) NULL,
  paid_at           BIGINT NULL,
  due_at            BIGINT NOT NULL,
  created_at        BIGINT NOT NULL,
  UNIQUE KEY uq_invoices_number (invoice_number),
  KEY idx_invoices_user (user_id, created_at),
  KEY idx_invoices_deployment (deployment_id),
  KEY idx_invoices_status_due (status, due_at),
  CONSTRAINT fk_invoices_user FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT fk_invoices_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- One counter row per year keeps invoice numbers gap-tolerant and race-free.
CREATE TABLE invoice_sequences (
  year        INT UNSIGNED NOT NULL PRIMARY KEY,
  last_number BIGINT UNSIGNED NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE deployment_logs (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  deployment_id     BIGINT UNSIGNED NOT NULL,
  vps_node_id       BIGINT UNSIGNED NULL,
  action            ENUM('provision','restart','suspend','unsuspend','migrate','health_check') NOT NULL,
  level             ENUM('info','warn','error') NOT NULL DEFAULT 'info',
  message           TEXT NOT NULL,
  -- Raw command output and infrastructure details stay superadmin-only.
  is_client_visible BOOLEAN NOT NULL DEFAULT FALSE,
  created_at        BIGINT NOT NULL,
  KEY idx_deployment_logs_deployment (deployment_id, id),
  CONSTRAINT fk_deployment_logs_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  CONSTRAINT fk_deployment_logs_node FOREIGN KEY (vps_node_id) REFERENCES vps_nodes (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
