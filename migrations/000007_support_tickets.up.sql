CREATE TABLE support_tickets (
  id               BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id          BIGINT UNSIGNED NOT NULL,
  -- The service the ticket is about, if any.
  deployment_id    BIGINT UNSIGNED NULL,
  subject          VARCHAR(150) NOT NULL,
  category         ENUM('technical','billing','other') NOT NULL,
  -- open waits for staff, answered waits for the client.
  status           ENUM('open','answered','closed') NOT NULL DEFAULT 'open',
  -- First client message that staff has not answered yet. Only set while open.
  waiting_since    BIGINT NULL,
  -- Staff has replied and the client has not looked yet.
  is_client_unread BOOLEAN NOT NULL DEFAULT FALSE,
  last_message_at  BIGINT NOT NULL,
  created_at       BIGINT NOT NULL,
  updated_at       BIGINT NOT NULL,
  KEY idx_support_tickets_user (user_id, last_message_at),
  KEY idx_support_tickets_status (status, waiting_since),
  CONSTRAINT fk_support_tickets_user FOREIGN KEY (user_id) REFERENCES users (id),
  CONSTRAINT fk_support_tickets_deployment FOREIGN KEY (deployment_id) REFERENCES deployments (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE support_messages (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  ticket_id  BIGINT UNSIGNED NOT NULL,
  user_id    BIGINT UNSIGNED NOT NULL,
  -- Stored, so that a later role change does not rewrite the conversation.
  is_staff   BOOLEAN NOT NULL,
  body       TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  KEY idx_support_messages_ticket (ticket_id, id),
  CONSTRAINT fk_support_messages_ticket FOREIGN KEY (ticket_id) REFERENCES support_tickets (id),
  CONSTRAINT fk_support_messages_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
