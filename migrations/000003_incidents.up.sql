-- Phase 5: service health, incidents and demo scenario ground truth.

-- Detector state per service. last_window_start is the newest metric window
-- already evaluated, so each window is judged exactly once.
CREATE TABLE service_health (
    service_id            INTEGER PRIMARY KEY REFERENCES services (service_id),
    state                 TEXT NOT NULL DEFAULT 'healthy'
                          CHECK (state IN ('healthy', 'degraded', 'no_data')),
    reason                TEXT,
    consecutive_unhealthy INTEGER NOT NULL DEFAULT 0,
    consecutive_healthy   INTEGER NOT NULL DEFAULT 0,
    last_window_start     TIMESTAMPTZ,
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE incidents (
    incident_id   BIGSERIAL PRIMARY KEY,
    -- environment:service:rule. At most one unresolved incident per
    -- fingerprint, so a persisting problem updates one incident instead of
    -- paging again every 30 seconds.
    fingerprint   TEXT NOT NULL,
    service_id    INTEGER NOT NULL REFERENCES services (service_id),
    status        TEXT NOT NULL CHECK (status IN ('open', 'recovering', 'resolved')),
    title         TEXT NOT NULL,
    opened_at     TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    resolved_at   TIMESTAMPTZ,
    -- First and last metric windows that were unhealthy.
    first_window  TIMESTAMPTZ NOT NULL,
    last_window   TIMESTAMPTZ NOT NULL,
    peak_error_rate DOUBLE PRECISION NOT NULL DEFAULT 0,
    peak_p95_ms     DOUBLE PRECISION
);
CREATE UNIQUE INDEX incidents_one_active_idx ON incidents (fingerprint) WHERE status <> 'resolved';
CREATE INDEX incidents_status_opened_idx ON incidents (status, opened_at DESC);

CREATE TABLE incident_events (
    event_id    BIGSERIAL PRIMARY KEY,
    incident_id BIGINT NOT NULL REFERENCES incidents (incident_id) ON DELETE CASCADE,
    recorded_at TIMESTAMPTZ NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('opened', 'unhealthy', 'recovering', 'reopened', 'resolved')),
    message     TEXT NOT NULL,
    window_start TIMESTAMPTZ,
    request_count INTEGER,
    error_rate  DOUBLE PRECISION,
    p95_ms      DOUBLE PRECISION
);
CREATE INDEX incident_events_incident_idx ON incident_events (incident_id, recorded_at);

-- Ground truth for demo scenarios. Used to evaluate detection and AI
-- reports; never shown to the AI investigator.
CREATE TABLE scenario_runs (
    run_id      BIGSERIAL PRIMARY KEY,
    scenario    TEXT NOT NULL,
    params      JSONB NOT NULL,
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    ends_at     TIMESTAMPTZ NOT NULL,
    stopped_at  TIMESTAMPTZ
);
CREATE INDEX scenario_runs_started_idx ON scenario_runs (started_at DESC);
