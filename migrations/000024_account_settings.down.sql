ALTER TABLE invoices DROP COLUMN buyer;
DROP TABLE billing_profiles;
DROP TABLE user_avatars;
ALTER TABLE users
  DROP COLUMN avatar_key,
  DROP COLUMN session_version,
  DROP COLUMN email_reminders,
  DROP COLUMN email_tickets,
  DROP COLUMN deleted_at;
