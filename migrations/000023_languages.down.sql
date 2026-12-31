ALTER TABLE order_items DROP COLUMN name_en;
ALTER TABLE invoices DROP COLUMN description_en;
ALTER TABLE packages DROP COLUMN description_en, DROP COLUMN name_en;
ALTER TABLE users DROP COLUMN language;
