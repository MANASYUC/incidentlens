DROP TABLE service_versions;
DROP TABLE exceptions;
ALTER TABLE spans DROP COLUMN status_message, DROP COLUMN version;
