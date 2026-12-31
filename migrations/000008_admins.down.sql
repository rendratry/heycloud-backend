-- Without permissions an admin would be an ordinary client account.
UPDATE users SET role = 'client' WHERE role = 'admin';
ALTER TABLE users
  DROP COLUMN is_active,
  DROP COLUMN permissions,
  MODIFY COLUMN role ENUM('client','superadmin') NOT NULL DEFAULT 'client';
