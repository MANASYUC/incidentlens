-- First migration: proves the migration pipeline works end to end.
-- Real telemetry tables (spans, logs, jobs queue) arrive in Phase 3.
CREATE TABLE app_info (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO app_info (key, value) VALUES ('schema_owner', 'incidentlens');
