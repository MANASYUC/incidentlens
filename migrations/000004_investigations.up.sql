-- Phase 6: AI investigations as durable jobs, separate from telemetry
-- processing so a slow model never stalls ingestion.
CREATE TABLE investigations (
    investigation_id BIGSERIAL PRIMARY KEY,
    incident_id      BIGINT NOT NULL REFERENCES incidents (incident_id) ON DELETE CASCADE,
    state            TEXT NOT NULL DEFAULT 'pending'
                     CHECK (state IN ('pending', 'running', 'succeeded', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    max_attempts     INTEGER NOT NULL DEFAULT 3,
    available_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token      UUID,
    lease_expires_at TIMESTAMPTZ,
    model            TEXT NOT NULL,
    -- The exact evidence bundle the model was given, so a report can be
    -- checked later even after telemetry is pruned.
    evidence         JSONB,
    report           JSONB,
    -- Validation results: problems make a report fail; warnings do not.
    problems         JSONB,
    warnings         JSONB,
    error            TEXT,
    input_tokens     INTEGER,
    output_tokens    INTEGER,
    duration_ms      INTEGER,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ
);
CREATE INDEX investigations_pending_idx ON investigations (available_at) WHERE state = 'pending';
CREATE INDEX investigations_lease_idx ON investigations (lease_expires_at) WHERE state = 'running';
CREATE INDEX investigations_incident_idx ON investigations (incident_id, created_at DESC);
-- At most one queued or running investigation per incident.
CREATE UNIQUE INDEX investigations_one_active_idx ON investigations (incident_id) WHERE state IN ('pending', 'running');
