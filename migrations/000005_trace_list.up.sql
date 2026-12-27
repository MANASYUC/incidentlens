-- Phase 7: finding failing traces must not mean reading every healthy one.
-- Errors are a small share of spans, so a partial index stays small.
CREATE INDEX spans_error_time_idx ON spans (start_time) WHERE status = 'error';
