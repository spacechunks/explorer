-- migrate:up
ALTER TABLE minecraft_versions ADD COLUMN server_flavor_id UUID NOT NULL;

-- migrate:down

