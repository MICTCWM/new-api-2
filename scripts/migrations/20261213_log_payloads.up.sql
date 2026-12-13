-- 20261213_log_payloads.up.sql
-- Admin-only storage for untouched upstream error material.
-- The table lives in the primary database, not the log database, so log
-- retention/rotation never destroys the diagnostic snapshot.

CREATE TABLE IF NOT EXISTS log_payloads (
  request_id      VARCHAR(64)  NOT NULL,
  log_id          BIGINT       NOT NULL DEFAULT 0,
  upstream_status BIGINT       NOT NULL DEFAULT 0,
  upstream_code   VARCHAR(128) NOT NULL DEFAULT '',
  body            MEDIUMTEXT,
  headers         MEDIUMTEXT,
  other_snapshot  MEDIUMTEXT,
  created_at      BIGINT       NOT NULL DEFAULT 0,
  PRIMARY KEY (request_id),
  KEY idx_log_payloads_log_id (log_id),
  KEY idx_log_payloads_created_at (created_at)
);
