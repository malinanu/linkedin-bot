-- Manual posts (added by hand, from a preview, or rescheduled) don't occupy a schedule slot:
-- they can be at any minute and never block or replace the regular slots.
ALTER TABLE posts ADD COLUMN IF NOT EXISTS manual BOOLEAN NOT NULL DEFAULT false;
DROP INDEX IF EXISTS posts_slot_uq;
CREATE UNIQUE INDEX posts_slot_uq ON posts (kind, scheduled_at) WHERE NOT manual;
