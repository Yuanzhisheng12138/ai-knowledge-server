CREATE TABLE knowledge_base_grafana_mini_dashboards (
    id UUID PRIMARY KEY,
    knowledge_base_id UUID NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    name VARCHAR(64) NOT NULL,
    dashboard_url TEXT NOT NULL,
    panels JSONB NOT NULL,
    keywords JSONB NOT NULL,
    UNIQUE (knowledge_base_id, name)
);
