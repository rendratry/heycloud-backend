ALTER TABLE deployments DROP FOREIGN KEY fk_deployments_resized_from, DROP COLUMN resized_from;
ALTER TABLE invoices DROP FOREIGN KEY fk_invoices_upgrade, DROP KEY idx_invoices_upgrade, DROP COLUMN upgrade_of;
DROP TABLE order_items;
