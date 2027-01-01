-- migrate:up
ALTER TABLE flavor_versions ADD COLUMN image_id UUID;

-- migrate:down

