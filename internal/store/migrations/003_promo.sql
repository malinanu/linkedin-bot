-- Promo posts: a recurring product spotlight (Trunc). promo_angle records which angle a post used,
-- so the rotation can pick the least recently used one.
ALTER TABLE posts DROP CONSTRAINT IF EXISTS posts_kind_check;
ALTER TABLE posts ADD CONSTRAINT posts_kind_check CHECK (kind IN ('project', 'news', 'poll', 'promo'));
ALTER TABLE posts ADD COLUMN IF NOT EXISTS promo_angle TEXT;
