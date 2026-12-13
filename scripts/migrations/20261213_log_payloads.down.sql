-- 20261213_log_payloads.down.sql
-- Rollback: the payload table only holds diagnostic copies; dropping it does
-- not affect billing, quota or the logs table itself.

DROP TABLE IF EXISTS log_payloads;
