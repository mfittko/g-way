-- +goose Up
-- Migration 00005 kept the old constraint, because MODIFY COLUMN does not remove a CHECK.
-- MySQL therefore refused audit events with the outcomes 'denied' and 'error'.
-- MySQL has no DROP CHECK IF EXISTS, and the constraint is missing after a rollback of this migration.
SET @old_check = (SELECT COUNT(*) FROM information_schema.TABLE_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events' AND CONSTRAINT_NAME = 'audit_events_chk_1');
SET @drop_check = IF(@old_check > 0, 'ALTER TABLE audit_events DROP CHECK audit_events_chk_1', 'DO 0');
PREPARE drop_check FROM @drop_check;
EXECUTE drop_check;
DEALLOCATE PREPARE drop_check;

-- +goose Down
-- Nothing to restore: the old constraint was an error, and stored events can have the other outcomes.
DO 0;
