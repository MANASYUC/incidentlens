-- Alerts: one message per incident event and address, delivered with retries.

-- The addresses alerts go to. The address itself is a secret, so only a hash
-- of it, its kind and its host are kept. The worker writes a row for each
-- one it is configured with.
CREATE TABLE alert_targets (
    target_id      TEXT PRIMARY KEY,
    kind           TEXT NOT NULL CHECK (kind IN ('slack', 'discord', 'webhook')),
    host           TEXT NOT NULL,
    active         BOOLEAN NOT NULL DEFAULT true,
    added_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- A new address is told about what happens from now on, not about the past.
    after_event_id BIGINT NOT NULL
);

CREATE TABLE alerts (
    alert_id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Sent with the message, and the same on every attempt, so a receiver
    -- can tell a repeat from a new one.
    message_id       UUID NOT NULL DEFAULT gen_random_uuid(),
    target_id        TEXT NOT NULL REFERENCES alert_targets (target_id) ON DELETE CASCADE,
    kind             TEXT NOT NULL CHECK (kind IN ('opened', 'resolved', 'closed', 'test')),
    -- Both are null for a test message.
    event_id         BIGINT REFERENCES incident_events (event_id) ON DELETE CASCADE,
    incident_id      BIGINT REFERENCES incidents (incident_id) ON DELETE CASCADE,
    state            TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sent', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    available_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token      UUID,
    lease_expires_at TIMESTAMPTZ,
    error            TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at          TIMESTAMPTZ,
    CHECK ((kind = 'test') = (event_id IS NULL)),
    CHECK ((event_id IS NULL) = (incident_id IS NULL)),
    UNIQUE (event_id, target_id)
);
CREATE INDEX alerts_pending_idx ON alerts (target_id, available_at) WHERE state = 'pending';
CREATE INDEX alerts_incident_idx ON alerts (incident_id);
CREATE INDEX incident_events_recorded_idx ON incident_events (recorded_at);
