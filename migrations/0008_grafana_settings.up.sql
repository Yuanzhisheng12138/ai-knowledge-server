CREATE TABLE grafana_settings (
    id SMALLINT PRIMARY KEY CHECK (id = 1),
    allowed_hosts JSONB NOT NULL CHECK (jsonb_typeof(allowed_hosts) = 'array')
);
