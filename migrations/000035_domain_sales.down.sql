ALTER TABLE deployments DROP COLUMN domain_www;
ALTER TABLE invoices DROP FOREIGN KEY fk_invoices_domain, DROP COLUMN domain_id;
DROP TABLE domains;
DROP TABLE domain_prices;
