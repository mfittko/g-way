-- +goose Up
-- Migration 00005 kept the old constraint, because MODIFY COLUMN does not remove a CHECK.
-- MySQL therefore refused audit events with the outcomes 'denied' and 'error'.
-- Each rollback of 00005 added one more, so this drops every CHECK with a generated name (audit_events_chk_<number>).
-- None exists after a rollback of this migration. The statement then does nothing.
SET @drop_check = (SELECT IFNULL(
        CONCAT('ALTER TABLE audit_events ', GROUP_CONCAT('DROP CHECK ', CONSTRAINT_NAME SEPARATOR ', ')), 'DO 0')
    FROM information_schema.TABLE_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events' AND CONSTRAINT_TYPE = 'CHECK'
        AND CONSTRAINT_NAME REGEXP '^audit_events_chk_[0-9]+$');
PREPARE drop_check FROM @drop_check;
EXECUTE drop_check;
DEALLOCATE PREPARE drop_check;

-- +goose Down
-- Nothing to restore: the old constraint was an error, and stored events can have the other outcomes.
DO 0;
