-- Daily backups of a database that its client can download and restore. For this
-- kind the amount is the number of days that they are kept.
ALTER TABLE addons MODIFY kind ENUM('storage','database_backup') NOT NULL;
ALTER TABLE order_items
  MODIFY product ENUM('landing_page','backend','database','bundle','landing_page_storage','backend_storage','database_backup') NOT NULL;

ALTER TABLE client_databases
  -- Days that the client paid to keep daily backups. 0 without the add-on.
  ADD COLUMN backup_days SMALLINT UNSIGNED NOT NULL DEFAULT 0 AFTER restore_request,
  -- Set when the client gave the add-on back: the end of the term it was paid for.
  ADD COLUMN backup_ends_at BIGINT NULL AFTER backup_days;

ALTER TABLE invoices
  -- What a client paid above the price, because the payment gateway takes no
  -- smaller amount. On a purchase it is part of that payment, on an order it is
  -- what the next renewals still have to give back.
  ADD COLUMN credit_idr BIGINT UNSIGNED NOT NULL DEFAULT 0 AFTER amount_idr;
