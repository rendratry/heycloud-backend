-- Domains that clients buy through Hey Cloud. RNA.id registers them.
CREATE TABLE domain_prices (
  tld          VARCHAR(20) NOT NULL PRIMARY KEY,
  -- Per year. Renewals of sold domains follow later changes.
  register_idr BIGINT UNSIGNED NOT NULL,
  renew_idr    BIGINT UNSIGNED NOT NULL,
  is_active    BOOLEAN NOT NULL DEFAULT TRUE,
  position     SMALLINT UNSIGNED NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Placeholders. The superadmin sets the real prices in the console.
INSERT INTO domain_prices (tld, register_idr, renew_idr, position) VALUES
  ('com', 349000, 349000, 1), ('id', 325000, 325000, 2), ('my.id', 55000, 55000, 3),
  ('biz.id', 109000, 109000, 4), ('web.id', 109000, 129000, 5);

CREATE TABLE domains (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id       BIGINT UNSIGNED NOT NULL,
  -- The service it was bought for. It can be used elsewhere later.
  deployment_id BIGINT UNSIGNED NOT NULL,
  invoice_id    BIGINT UNSIGNED NOT NULL,
  name          VARCHAR(253) NOT NULL,
  status        ENUM('pending_payment','registering','active','failed','expired','cancelled') NOT NULL DEFAULT 'pending_payment',
  -- One row per name can be open or in use.
  live_name     VARCHAR(253) AS (IF(status IN ('failed','expired','cancelled'), NULL, name)) STORED,
  price_idr     BIGINT UNSIGNED NOT NULL,
  -- The owner as the registry knows them.
  contact       JSON NOT NULL,
  -- The registrar's own ID.
  reference     VARCHAR(100) NOT NULL DEFAULT '',
  expires_at    BIGINT NULL,
  -- Set once a renewal is paid, until the registrar has carried it out.
  renew_to      BIGINT NULL,
  -- TRUE until the service uses the domain.
  attach        BOOLEAN NOT NULL DEFAULT TRUE,
  -- The records that the registrar has now, such as "@=192.0.2.1,www=192.0.2.1".
  records       TEXT NOT NULL,
  attempts      INT UNSIGNED NOT NULL DEFAULT 0,
  next_try_at   BIGINT NOT NULL DEFAULT 0,
  last_error    VARCHAR(500) NOT NULL DEFAULT '',
  created_at    BIGINT NOT NULL,
  updated_at    BIGINT NOT NULL,
  UNIQUE KEY uq_domains_live_name (live_name),
  KEY idx_domains_user (user_id, id),
  KEY idx_domains_invoice (invoice_id),
  KEY idx_domains_status (status, next_try_at),
  CONSTRAINT fk_domains_user FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT fk_domains_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id),
  CONSTRAINT fk_domains_invoice FOREIGN KEY (invoice_id) REFERENCES invoices (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

ALTER TABLE invoices
  -- Set when the invoice pays for nothing but this domain.
  ADD COLUMN domain_id BIGINT UNSIGNED NULL AFTER upgrade_of,
  ADD CONSTRAINT fk_invoices_domain FOREIGN KEY (domain_id) REFERENCES domains (id);

ALTER TABLE deployments
  -- The custom domain was bought here, so its www name works as well.
  ADD COLUMN domain_www BOOLEAN NOT NULL DEFAULT FALSE AFTER custom_domain;
