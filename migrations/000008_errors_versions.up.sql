-- Errors with their stack traces, and which version of a service was running
-- (ADR 0012).

ALTER TABLE spans
    ADD COLUMN version        TEXT, -- service.version of the sender
    ADD COLUMN status_message TEXT;

-- One row per error the code recorded, from a span event or a log record.
-- source_id is the evidence ID of that span or log.
CREATE TABLE exceptions (
    source_id   TEXT NOT NULL,
    seq         SMALLINT NOT NULL, -- a span can record several
    recorded_at TIMESTAMPTZ NOT NULL,
    service_id  INTEGER NOT NULL REFERENCES services (service_id),
    trace_id    TEXT,
    span_id     TEXT,
    type        TEXT NOT NULL,
    message     TEXT NOT NULL,
    stacktrace  TEXT NOT NULL,
    PRIMARY KEY (source_id, seq)
);
CREATE INDEX exceptions_service_time_idx ON exceptions (service_id, recorded_at);
CREATE INDEX exceptions_time_idx         ON exceptions (recorded_at);
CREATE INDEX exceptions_trace_idx        ON exceptions (trace_id) WHERE trace_id IS NOT NULL;

-- When each version of a service began to run, and when it was last seen. A
-- version that comes back after another one replaced it (a rollback) gets a
-- second row.
CREATE TABLE service_versions (
    service_id INTEGER NOT NULL REFERENCES services (service_id),
    version    TEXT NOT NULL,
    since      TIMESTAMPTZ NOT NULL,
    last_seen  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (service_id, version, since)
);
