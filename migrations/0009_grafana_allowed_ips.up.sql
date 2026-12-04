ALTER TABLE grafana_settings
    ADD COLUMN allowed_ips JSONB NOT NULL DEFAULT '[]'::jsonb
    CHECK (jsonb_typeof(allowed_ips) = 'array');
