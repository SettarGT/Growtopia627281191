package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// schema is applied automatically at boot (idempotent).
const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            BIGSERIAL PRIMARY KEY,
	username      TEXT NOT NULL,
	username_lc   TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
	last_login_at TIMESTAMPTZ,
	last_hwid     TEXT,
	inventory     TEXT NOT NULL DEFAULT ''
);
ALTER TABLE users ADD COLUMN IF NOT EXISTS inventory TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_users_hwid ON users(last_hwid);

CREATE TABLE IF NOT EXISTS hwid_bans (
	hwid      TEXT PRIMARY KEY,
	reason    TEXT NOT NULL DEFAULT '',
	banned_by TEXT NOT NULL DEFAULT '',
	banned_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS worlds (
	name       TEXT PRIMARY KEY,
	owner_id   BIGINT,
	data       BYTEA NOT NULL,
	revision   BIGINT NOT NULL DEFAULT 1,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
`

// PGStore implements Users, HWIDBans and Worlds on PostgreSQL.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore opens a connection pool and applies the schema.
func NewPGStore(ctx context.Context, databaseURL string) (*PGStore, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: bad DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 16
	cfg.MinConns = 2
	cfg.MaxConnLifetime = time.Hour
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: postgres connect: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: postgres ping: %w", err)
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: schema migrate: %w", err)
	}
	return &PGStore{pool: pool}, nil
}

// Close closes the pool.
func (p *PGStore) Close() { p.pool.Close() }

func mapUserErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ---- Users ----

// CreateUser inserts an account; usernames are unique case-insensitively.
func (p *PGStore) CreateUser(ctx context.Context, username, passwordHash string) (User, error) {
	row := p.pool.QueryRow(ctx,
		`INSERT INTO users (username, username_lc, password_hash)
		 VALUES ($1, lower($1), $2)
		 RETURNING id, username, password_hash, created_at`,
		username, passwordHash)
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return User{}, ErrUsernameTaken
		}
		return User{}, err
	}
	return u, nil
}

// UserByName looks up an account by (case-insensitive) name.
func (p *PGStore) UserByName(ctx context.Context, username string) (User, error) {
	row := p.pool.QueryRow(ctx,
		`SELECT id, username, password_hash, created_at, last_login_at, last_hwid
		 FROM users WHERE username_lc = lower($1)`, username)
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt, &u.LastLoginAt, &u.LastHWID)
	return u, mapUserErr(err)
}

// UserByID looks up an account by id.
func (p *PGStore) UserByID(ctx context.Context, id int64) (User, error) {
	row := p.pool.QueryRow(ctx,
		`SELECT id, username, password_hash, created_at, last_login_at, last_hwid
		 FROM users WHERE id = $1`, id)
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt, &u.LastLoginAt, &u.LastHWID)
	return u, mapUserErr(err)
}

// TouchLogin records the last login time and the device used.
func (p *PGStore) TouchLogin(ctx context.Context, id int64, hwid string, at time.Time) error {
	_, err := p.pool.Exec(ctx,
		`UPDATE users SET last_login_at = $2, last_hwid = $3 WHERE id = $1`, id, at, hwid)
	return err
}

// HWIDOfUser returns the last device id used by a username (for admin bans).
func (p *PGStore) HWIDOfUser(ctx context.Context, username string) (string, error) {
	row := p.pool.QueryRow(ctx, `SELECT last_hwid FROM users WHERE username_lc = lower($1)`, username)
	var hwid *string
	if err := row.Scan(&hwid); err != nil {
		return "", mapUserErr(err)
	}
	if hwid == nil {
		return "", nil
	}
	return *hwid, nil
}

// ---- Inventory ----

// LoadInventory reads the persisted item stacks of an account.
func (p *PGStore) LoadInventory(ctx context.Context, userID int64) (map[byte]uint16, error) {
	row := p.pool.QueryRow(ctx, `SELECT inventory FROM users WHERE id = $1`, userID)
	var raw *string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if raw == nil || *raw == "" {
		return nil, nil
	}
	return decodeInventoryJSON(*raw)
}

// SaveInventory upserts the item stacks of an account.
func (p *PGStore) SaveInventory(ctx context.Context, userID int64, inv map[byte]uint16) error {
	raw, err := encodeInventoryJSON(inv)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `UPDATE users SET inventory = $2 WHERE id = $1`, userID, raw)
	return err
}

// ---- HWIDBans ----

// BannedHWID reports whether a device is banned and why.
func (p *PGStore) BannedHWID(ctx context.Context, hwid string) (string, bool, error) {
	row := p.pool.QueryRow(ctx, `SELECT reason FROM hwid_bans WHERE hwid = $1`, hwid)
	var reason string
	err := row.Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return reason, true, nil
}

// BanHWID blocks a device from connecting with any account.
func (p *PGStore) BanHWID(ctx context.Context, hwid, reason, by string) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO hwid_bans (hwid, reason, banned_by) VALUES ($1, $2, $3)
		ON CONFLICT (hwid) DO UPDATE SET reason = $2, banned_by = $3, banned_at = now()`,
		hwid, reason, by)
	return err
}

// UnbanHWID removes a device ban.
func (p *PGStore) UnbanHWID(ctx context.Context, hwid string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM hwid_bans WHERE hwid = $1`, hwid)
	return err
}

// ---- Worlds: one world = one row = one zlib blob ----

// LoadWorld loads the compressed tile blob of a world.
func (p *PGStore) LoadWorld(ctx context.Context, name string) (WorldRecord, bool, error) {
	row := p.pool.QueryRow(ctx,
		`SELECT data, revision, updated_at FROM worlds WHERE name = $1`, name)
	var rec WorldRecord
	rec.Name = name
	err := row.Scan(&rec.Data, &rec.Revision, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorldRecord{}, false, nil
	}
	if err != nil {
		return WorldRecord{}, false, err
	}
	return rec, true, nil
}

// SaveWorld upserts the compressed tile blob of a world.
func (p *PGStore) SaveWorld(ctx context.Context, rec WorldRecord) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO worlds (name, data, revision, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (name) DO UPDATE
		  SET data = $2, revision = $3, updated_at = $4`,
		rec.Name, rec.Data, rec.Revision, rec.UpdatedAt)
	return err
}
