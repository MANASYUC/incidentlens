-- Phase 7: which metric windows need recomputing. A batch adds a row per
-- window it touched, in the transaction that stores its spans, and the
-- metrics loop consumes them about once a second. There is no unique key on
-- purpose: batches never wait on each other here, and a mark made while a
-- recompute is running is a separate row that the next pass picks up.
CREATE TABLE stale_windows (
    service_id   INTEGER NOT NULL REFERENCES services (service_id),
    window_start TIMESTAMPTZ NOT NULL
);
