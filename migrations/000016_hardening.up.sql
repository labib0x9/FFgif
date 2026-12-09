-- Byte counters overflow INT at ~2 GB.
ALTER TABLE quota
    ALTER COLUMN used_bytes  TYPE BIGINT,
    ALTER COLUMN total_bytes TYPE BIGINT;

ALTER TABLE quota
    ADD CONSTRAINT chk_quota_non_negative CHECK (used_bytes >= 0 AND gif_count >= 0);

-- Emails are case-insensitive. Fails if two accounts already differ only
-- by case; merge or rename those first.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_lower_key ON users (lower(email));

-- One friendship per pair, whichever side asked first. Without this,
-- crossed requests (A->B and B->A at once) create two rows.
CREATE UNIQUE INDEX IF NOT EXISTS friendships_pair_key
    ON friendships (LEAST(requester_id, addressee_id), GREATEST(requester_id, addressee_id));

-- Lookups by owner for the gallery and the jobs list.
CREATE INDEX IF NOT EXISTS idx_gifs_user_id ON gifs(user_id);

-- Guest accounts were never wired up.
DROP TABLE IF EXISTS anon_quota;
DROP TABLE IF EXISTS anon_profiles;
DROP TABLE IF EXISTS anon_users;
