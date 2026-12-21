-- Phase 3: durable ingestion queue, raw telemetry and derived metrics.

CREATE TABLE services (
    service_id    SERIAL PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One row per accepted batch. batch_id is UNIQUE, so a client retrying the
-- same batch cannot enqueue it twice. The worker claims rows with
-- FOR UPDATE SKIP LOCKED and holds a lease (lease_token + lease_expires_at).
CREATE TABLE telemetry_jobs (
    job_id           BIGSERIAL PRIMARY KEY,
    batch_id         TEXT NOT NULL UNIQUE,
    payload          JSONB,
    item_count       INTEGER NOT NULL,
    state            TEXT NOT NULL DEFAULT 'pending'
                     CHECK (state IN ('pending', 'running', 'done', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    max_attempts     INTEGER NOT NULL DEFAULT 5,
    available_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token      UUID,
    lease_expires_at TIMESTAMPTZ,
    last_error       TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at     TIMESTAMPTZ
);
-- Partial indexes keep the claim query fast no matter how many done rows exist.
CREATE INDEX telemetry_jobs_pending_idx ON telemetry_jobs (available_at) WHERE state = 'pending';
CREATE INDEX telemetry_jobs_lease_idx   ON telemetry_jobs (lease_expires_at) WHERE state = 'running';
CREATE INDEX telemetry_jobs_done_idx    ON telemetry_jobs (completed_at) WHERE state = 'done';

-- No foreign key from a span to its parent: parents may arrive later, or never.
CREATE TABLE spans (
    trace_id       TEXT NOT NULL,
    span_id        TEXT NOT NULL,
    parent_span_id TEXT,
    service_id     INTEGER NOT NULL REFERENCES services (service_id),
    operation      TEXT NOT NULL,
    kind           TEXT NOT NULL,
    start_time     TIMESTAMPTZ NOT NULL,
    end_time       TIMESTAMPTZ NOT NULL,
    duration_ms    DOUBLE PRECISION GENERATED ALWAYS AS
                   (EXTRACT(EPOCH FROM (end_time - start_time)) * 1000) STORED,
    status         TEXT NOT NULL,
    http_status    INTEGER,
    peer_service   TEXT,
    attributes     JSONB,
    PRIMARY KEY (trace_id, span_id)
);
CREATE INDEX spans_service_time_idx ON spans (service_id, start_time);
CREATE INDEX spans_time_idx         ON spans (start_time);

CREATE TABLE logs (
    event_id    TEXT PRIMARY KEY,
    recorded_at TIMESTAMPTZ NOT NULL,
    service_id  INTEGER NOT NULL REFERENCES services (service_id),
    level       TEXT NOT NULL,
    message     TEXT NOT NULL,
    trace_id    TEXT,
    span_id     TEXT,
    attributes  JSONB
);
CREATE INDEX logs_service_time_idx ON logs (service_id, recorded_at);
CREATE INDEX logs_time_idx         ON logs (recorded_at);
CREATE INDEX logs_trace_idx        ON logs (trace_id) WHERE trace_id IS NOT NULL;

-- Derived from server spans in fixed 30-second windows. Recomputed from raw
-- spans whenever a window receives data, so a retried batch cannot inflate it.
CREATE TABLE metric_windows (
    service_id    INTEGER NOT NULL REFERENCES services (service_id),
    window_start  TIMESTAMPTZ NOT NULL,
    request_count INTEGER NOT NULL,
    error_count   INTEGER NOT NULL,
    p50_ms        DOUBLE PRECISION,
    p95_ms        DOUBLE PRECISION,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (service_id, window_start)
);
CREATE INDEX metric_windows_time_idx ON metric_windows (window_start);
