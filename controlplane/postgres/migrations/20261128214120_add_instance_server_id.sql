-- migrate:up
ALTER TABLE instances ADD COLUMN server_id UUID UNIQUE;

-- migrate:down

