DROP TABLE incident_reports;
DELETE FROM incident_events WHERE kind IN ('silent', 'closed');
ALTER TABLE incident_events DROP CONSTRAINT incident_events_kind_check;
ALTER TABLE incident_events
    ADD CONSTRAINT incident_events_kind_check
    CHECK (kind IN ('opened', 'unhealthy', 'recovering', 'reopened', 'resolved'));
DELETE FROM incidents WHERE kind = 'silence';
ALTER TABLE incidents DROP COLUMN kind;
ALTER TABLE service_health DROP COLUMN late_until;
UPDATE service_health SET state = 'healthy' WHERE state = 'low_traffic';
ALTER TABLE service_health DROP CONSTRAINT service_health_state_check;
ALTER TABLE service_health
    ADD CONSTRAINT service_health_state_check CHECK (state IN ('healthy', 'degraded', 'no_data'));
ALTER TABLE metric_windows DROP COLUMN verdict, DROP COLUMN verdict_reason, DROP COLUMN judged_rev;
