-- Admins are staff who may only use the console features named in permissions.
ALTER TABLE users
  MODIFY COLUMN role ENUM('client','superadmin','admin') NOT NULL DEFAULT 'client',
  ADD COLUMN permissions JSON NOT NULL DEFAULT (JSON_ARRAY()) AFTER role,
  ADD COLUMN is_active   BOOLEAN NOT NULL DEFAULT TRUE AFTER permissions;
