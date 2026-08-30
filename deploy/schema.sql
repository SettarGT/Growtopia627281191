-- GT CORE — PostgreSQL sxemi (gameserver avtomatik tətbiq edir,
-- burada yalnız istinad üçün saxlanılır)

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL,
    username_lc   TEXT NOT NULL UNIQUE,      -- case-insensitive unikallıq
    password_hash TEXT NOT NULL,             -- Argon2id PHC sətri
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at TIMESTAMPTZ,
    last_hwid     TEXT                       -- cihaz əlaqəsi (ban üçün)
);
CREATE INDEX IF NOT EXISTS idx_users_hwid ON users(last_hwid);

CREATE TABLE IF NOT EXISTS hwid_bans (
    hwid      TEXT PRIMARY KEY,              -- CIHAZ identifikatoru
    reason    TEXT NOT NULL DEFAULT '',
    banned_by TEXT NOT NULL DEFAULT '',
    banned_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS worlds (
    name       TEXT PRIMARY KEY,
    owner_id   BIGINT,
    data       BYTEA NOT NULL,               -- zlib blob: [u16 w][u16 h][tiles]
    revision   BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
