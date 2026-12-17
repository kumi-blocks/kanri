-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- reason: the audit facts go to Kiroku through the outbox (ADR 23 section 13); no running binary, nor the rollback one, reads audit_log
-- squawk-ignore ban-drop-table
DROP TABLE audit_log;
