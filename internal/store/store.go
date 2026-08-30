// Package store defines the persistence contracts of the gameserver.
//
// Every backend (PostgreSQL, Redis, file-backed dev fallback) implements
// these small interfaces. The game core depends only on the interfaces,
// never on a concrete database driver — this is the seam that will later
// allow splitting Login/World services into separate microservice nodes
// without touching game logic.
package store

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors shared by all implementations.
var (
	ErrUsernameTaken = errors.New("store: username already taken")
	ErrNotFound      = errors.New("store: record not found")
)

// User is an account row.
type User struct {
	ID           int64
	Username     string
	PasswordHash string // Argon2id PHC string
	CreatedAt    time.Time
	LastLoginAt  time.Time
	LastHWID     string

	// --- Part 5 (TDD §3, §4): RBAC rolu + hesab səviyyəli ban ---
	Role        int        // 0 Player, 1 VIP, 2 Moderator, 3 Admin, 4 Developer
	BannedUntil *time.Time // nil = ban yoxdur; keçmiş tarix = müddəti bitib
	BanReason   string
	BanBy       string
}

// Users is the account store (PostgreSQL in production).
type Users interface {
	CreateUser(ctx context.Context, username, passwordHash string) (User, error)
	UserByName(ctx context.Context, username string) (User, error) // username is lowercased by caller
	UserByID(ctx context.Context, id int64) (User, error)
	TouchLogin(ctx context.Context, id int64, hwid string, at time.Time) error
}

// HWIDBans is the device ban store. Banning a HWID blocks the physical
// device from connecting with *any* account, not just one account.
type HWIDBans interface {
	BannedHWID(ctx context.Context, hwid string) (reason string, banned bool, err error)
	BanHWID(ctx context.Context, hwid, reason, bannedBy string) error
	UnbanHWID(ctx context.Context, hwid string) error
}

// WorldRecord is one persisted world. Data is the zlib-compressed binary
// blob of the whole tile grid — a world never occupies more than one row
// and one BYTEA cell in the database.
type WorldRecord struct {
	Name      string
	Data      []byte // zlib blob: u16 width, u16 height, tiles[]
	Revision  int64
	UpdatedAt time.Time
}

// Worlds is the world blob store.
type Worlds interface {
	LoadWorld(ctx context.Context, name string) (WorldRecord, bool, error)
	SaveWorld(ctx context.Context, rec WorldRecord) error
}

// Presence is the volatile "who is online right now" layer (Redis in
// production). It is intentionally best-effort: losing it never loses game
// data, it only loses live session presence.
type Presence interface {
	SetOnline(ctx context.Context, userID int64, world string) error
	SetOffline(ctx context.Context, userID int64) error
	OnlineCount(ctx context.Context) (int, error)
}

// Inventory persists the per-account inventory as an opaque JSON string
// (v3: slot massivi [{"i":id,"c":count},...]; köhnə map formatı da oxunur).
// Format oyun nüvəsinə (game.Inventory) aiddir — store yalnız saxlayır.
type Inventory interface {
	LoadInventory(ctx context.Context, userID int64) (string, error) // "" = never saved
	SaveInventory(ctx context.Context, userID int64, raw string) error
}

// HWIDLookup is implemented by stores that can resolve the last device of
// an account (used by the admin ban endpoint).
type HWIDLookup interface {
	HWIDOfUser(ctx context.Context, username string) (string, error)
}

// ---- Part 5 (TDD §3/§4): RBAC, hesab banı, audit log ----

// RoleSetter is implemented by stores that support live role changes
// (Player/VIP/Moderator/Admin/Developer).
type RoleSetter interface {
	SetRole(ctx context.Context, id int64, role int) error
}

// AccountBanner is implemented by stores that support account-level bans
// (in addition to the HWID bans above).
type AccountBanner interface {
	BanAccount(ctx context.Context, id int64, until time.Time, reason, by string) error
	UnbanAccount(ctx context.Context, id int64) error
}

// AuditEntry is one immutable audit-log record: WHO did WHAT to WHOM,
// with the network identity (IP + HWID) attached (TDD Part 5 §4).
type AuditEntry struct {
	TS      time.Time `json:"ts"`
	Event   string    `json:"event"`   // trade / drop / pickup / store_buy / ban / mute / wealth_alert ...
	Actor   string    `json:"actor"`   // kim etdi
	Target  string    `json:"target"`  // kimə edildi (boş ola bilər)
	ItemID  int       `json:"item_id"` // 0 = item yoxdur
	Count   int       `json:"count"`
	IP      string    `json:"ip"`
	HWID    string    `json:"hwid"`
	Details string    `json:"details"`
}

// AuditWriter is the audit-log sink (PostgreSQL in production, JSONL file
// in dev mode). Best-effort: a failing audit write never blocks gameplay,
// but the entry still lands in the in-memory ring for the admin console.
type AuditWriter interface {
	WriteAudit(ctx context.Context, e AuditEntry) error
	RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error)
}

// CheckUsername validates the username format before any DB access.
func CheckUsername(name string) bool {
	if len(name) < 3 || len(name) > 16 {
		return false
	}
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '_':
		default:
			return false
		}
	}
	return true
}
