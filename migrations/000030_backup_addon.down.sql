ALTER TABLE invoices DROP COLUMN credit_idr;
ALTER TABLE client_databases DROP COLUMN backup_ends_at, DROP COLUMN backup_days;
DELETE FROM order_items WHERE product = 'database_backup';
DELETE FROM addons WHERE kind = 'database_backup';
ALTER TABLE order_items
  MODIFY product ENUM('landing_page','backend','database','bundle','landing_page_storage','backend_storage') NOT NULL;
ALTER TABLE addons MODIFY kind ENUM('storage') NOT NULL;
