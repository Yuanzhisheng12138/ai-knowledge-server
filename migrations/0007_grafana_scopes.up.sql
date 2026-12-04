CREATE TABLE knowledge_base_grafana_scopes (
    id UUID PRIMARY KEY,
    knowledge_base_id UUID NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    dashboard_url TEXT NOT NULL,
    UNIQUE (knowledge_base_id, dashboard_url)
);
