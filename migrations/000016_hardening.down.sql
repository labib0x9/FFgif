CREATE TABLE IF NOT EXISTS anon_users (
    id            UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    username      VARCHAR(200)  NOT NULL,
    fullname      VARCHAR(200)  DEFAULT '',
    role          VARCHAR(6)   DEFAULT 'anon',
    created_at    TIMESTAMPTZ   DEFAULT NOW(),
    updated_at    TIMESTAMPTZ   DEFAULT NOW(),
    deleted_at    TIMESTAMPTZ   DEFAULT NOW() + INTERVAL '24 hours'
);

CREATE TABLE IF NOT EXISTS anon_profiles (
    id          SERIAL        PRIMARY KEY,
    user_id UUID          NOT NULL UNIQUE REFERENCES anon_users(id) ON DELETE CASCADE,
    profile_pic TEXT          DEFAULT '',
    created_at  TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ   DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS anon_quota (
    id          SERIAL          PRIMARY KEY,
    user_id     UUID            NOT NULL UNIQUE REFERENCES anon_users(id) ON DELETE CASCADE,
    used_bytes  BIGINT DEFAULT    0,
    total_bytes BIGINT DEFAULT    104857600,
    gif_count   INT    DEFAULT    0,
    gif_limit   INT    DEFAULT    10
);

DROP INDEX IF EXISTS idx_gifs_user_id;
DROP INDEX IF EXISTS friendships_pair_key;
DROP INDEX IF EXISTS users_email_lower_key;

ALTER TABLE quota DROP CONSTRAINT IF EXISTS chk_quota_non_negative;

ALTER TABLE quota
    ALTER COLUMN used_bytes  TYPE INT,
    ALTER COLUMN total_bytes TYPE INT;
