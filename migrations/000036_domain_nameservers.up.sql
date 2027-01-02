ALTER TABLE domains
  -- The client's own nameservers, separated by commas. Empty while the DNS is
  -- managed here.
  ADD COLUMN nameservers VARCHAR(1100) NOT NULL DEFAULT '' AFTER records,
  -- What the registrar had set before that, for the way back.
  ADD COLUMN own_nameservers VARCHAR(1100) NOT NULL DEFAULT '' AFTER nameservers;
