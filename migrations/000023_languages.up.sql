-- The language of emails and invoices. The website keeps its own copy in a cookie.
ALTER TABLE users ADD COLUMN language CHAR(2) NOT NULL DEFAULT 'id' AFTER role;

-- English copy. Empty falls back to Indonesian. The selling points are in features.
ALTER TABLE packages
    ADD COLUMN name_en VARCHAR(120) NOT NULL DEFAULT '' AFTER name,
    ADD COLUMN description_en VARCHAR(500) NOT NULL DEFAULT '' AFTER description;
ALTER TABLE invoices ADD COLUMN description_en VARCHAR(255) NOT NULL DEFAULT '' AFTER description;
ALTER TABLE order_items ADD COLUMN name_en VARCHAR(255) NOT NULL DEFAULT '' AFTER name;
