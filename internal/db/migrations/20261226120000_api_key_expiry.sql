-- migrate:up
-- When an agent key stops working; NULL = never. Device keys have none: a
-- phone is unpaired instead.
ALTER TABLE api_keys ADD COLUMN expires_at DATETIME;

-- migrate:down
ALTER TABLE api_keys DROP COLUMN expires_at;
