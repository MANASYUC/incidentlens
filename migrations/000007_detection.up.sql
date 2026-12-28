-- Detection that also covers quiet, late and silent services (ADR 0011).

-- The detector's verdict on each window. judged_rev is the updated_at of the
-- version that was judged: when late spans change the window, the two differ
-- and the detector judges it again.
ALTER TABLE metric_windows
    ADD COLUMN verdict        TEXT CHECK (verdict IN ('healthy', 'unhealthy', 'insufficient')),
    ADD COLUMN verdict_reason TEXT,
    ADD COLUMN judged_rev     TIMESTAMPTZ;

ALTER TABLE service_health DROP CONSTRAINT service_health_state_check;
ALTER TABLE service_health
    ADD CONSTRAINT service_health_state_check CHECK (state IN ('healthy', 'degraded', 'low_traffic', 'no_data')),
    -- Until this time the detector waits longer before judging this service,
    -- because its requests have recently finished late.
    ADD COLUMN late_until TIMESTAMPTZ;

-- 'health': errors or latency. 'silence': the service stopped reporting.
ALTER TABLE incidents ADD COLUMN kind TEXT NOT NULL DEFAULT 'health' CHECK (kind IN ('health', 'silence'));

ALTER TABLE incident_events DROP CONSTRAINT incident_events_kind_check;
ALTER TABLE incident_events
    ADD CONSTRAINT incident_events_kind_check
    CHECK (kind IN ('opened', 'unhealthy', 'recovering', 'reopened', 'silent', 'resolved', 'closed'));

-- The evidence-only report as it stood when the incident ended, so it can
-- still be read after the telemetry behind it has expired.
CREATE TABLE incident_reports (
    incident_id BIGINT PRIMARY KEY REFERENCES incidents (incident_id) ON DELETE CASCADE,
    report      JSONB NOT NULL,
    evidence    JSONB NOT NULL,
    saved_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
