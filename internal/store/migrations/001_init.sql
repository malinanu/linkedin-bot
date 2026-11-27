CREATE TABLE IF NOT EXISTS linkedin_account (
    id            SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    access_token  TEXT        NOT NULL, -- AES-GCM sealed
    expires_at    TIMESTAMPTZ NOT NULL,
    person_urn    TEXT        NOT NULL,
    display_name  TEXT        NOT NULL DEFAULT '',
    scopes        TEXT        NOT NULL DEFAULT '',
    connected_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS oauth_states (
    state      TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS posts (
    id            BIGSERIAL PRIMARY KEY,
    kind          TEXT        NOT NULL CHECK (kind IN ('project', 'news', 'poll')),
    status        TEXT        NOT NULL CHECK (status IN ('draft', 'approved', 'published', 'failed', 'skipped', 'expired')),
    scheduled_at  TIMESTAMPTZ NOT NULL,
    body          TEXT        NOT NULL DEFAULT '',
    hashtags      JSONB       NOT NULL DEFAULT '[]',
    project_id    TEXT,
    image_file    TEXT,
    image_alt     TEXT        NOT NULL DEFAULT '',
    article_url   TEXT,
    article_title TEXT        NOT NULL DEFAULT '',
    article_desc  TEXT        NOT NULL DEFAULT '',
    poll_question TEXT        NOT NULL DEFAULT '',
    poll_options  JSONB       NOT NULL DEFAULT '[]',
    poll_duration TEXT        NOT NULL DEFAULT '',
    linkedin_urn  TEXT,
    note          TEXT        NOT NULL DEFAULT '',
    attempts      INT         NOT NULL DEFAULT 0,
    publish_now   BOOLEAN     NOT NULL DEFAULT false,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at  TIMESTAMPTZ
);

-- One row per slot keeps planning idempotent across restarts.
CREATE UNIQUE INDEX IF NOT EXISTS posts_slot_uq ON posts (kind, scheduled_at);
CREATE INDEX IF NOT EXISTS posts_status_sched_idx ON posts (status, scheduled_at);

CREATE TABLE IF NOT EXISTS news_seen (
    url     TEXT PRIMARY KEY,
    seen_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS alerts_sent (
    key     TEXT PRIMARY KEY,
    sent_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
