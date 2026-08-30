package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FileStore is the zero-dependency dev fallback used when DATABASE_URL and
// REDIS_ADDR are not configured. It keeps the same semantics as the
// PostgreSQL implementation (users, HWID bans, world blobs) but persists
// to plain files under DataDir so a developer can run the full stack with
// a single binary and no external services.
type FileStore struct {
	dir string
	mu  sync.RWMutex

	users  map[string]User // key: lowercase username
	byID   map[int64]User
	nextID int64

	bans map[string]banRow

	invMu sync.Mutex
	inv   map[int64]string // userID -> inventory JSON

	presenceMu sync.Mutex
	online     map[int64]string // userID -> world

	// Part 5: audit log (JSONL faylı + son qeydlərin RAM nüsxəsi)
	auditMu   sync.Mutex
	auditRing []AuditEntry
}

type banRow struct {
	Reason   string    `json:"reason"`
	BannedBy string    `json:"banned_by"`
	At       time.Time `json:"at"`
}

type userRow struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	PasswordHash string     `json:"password_hash"`
	CreatedAt    time.Time  `json:"created_at"`
	LastLoginAt  time.Time  `json:"last_login_at"`
	LastHWID     string     `json:"last_hwid"`
	Role         int        `json:"role,omitempty"`
	BannedUntil  *time.Time `json:"banned_until,omitempty"`
	BanReason    string     `json:"ban_reason,omitempty"`
	BanBy        string     `json:"ban_by,omitempty"`
}

// NewFileStore opens (or initializes) the dev store.
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	fs := &FileStore{
		dir:    dir,
		users:  map[string]User{},
		byID:   map[int64]User{},
		nextID: 1,
		bans:   map[string]banRow{},
		inv:    map[int64]string{},
		online: map[int64]string{},
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	return fs, nil
}

func (fs *FileStore) usersPath() string { return filepath.Join(fs.dir, "users.json") }
func (fs *FileStore) bansPath() string  { return filepath.Join(fs.dir, "bans.json") }
func (fs *FileStore) invPath() string   { return filepath.Join(fs.dir, "inventory.json") }
func (fs *FileStore) worldsDir() string { return filepath.Join(fs.dir, "worlds") }

func (fs *FileStore) load() error {
	if b, err := os.ReadFile(fs.usersPath()); err == nil {
		var rows []userRow
		if err := json.Unmarshal(b, &rows); err != nil {
			return err
		}
		for _, r := range rows {
			u := rowToUser(r)
			fs.users[strings.ToLower(r.Username)] = u
			fs.byID[r.ID] = u
			if r.ID >= fs.nextID {
				fs.nextID = r.ID + 1
			}
		}
	}
	if b, err := os.ReadFile(fs.bansPath()); err == nil {
		if err := json.Unmarshal(b, &fs.bans); err != nil {
			return err
		}
	}
	if b, err := os.ReadFile(fs.invPath()); err == nil {
		if err := json.Unmarshal(b, &fs.inv); err != nil {
			return err
		}
	}
	return os.MkdirAll(fs.worldsDir(), 0o755)
}

func userToRow(u User) userRow {
	return userRow{
		ID: u.ID, Username: u.Username, PasswordHash: u.PasswordHash,
		CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt, LastHWID: u.LastHWID,
		Role: u.Role, BannedUntil: u.BannedUntil, BanReason: u.BanReason, BanBy: u.BanBy,
	}
}

func rowToUser(r userRow) User {
	return User{
		ID: r.ID, Username: r.Username, PasswordHash: r.PasswordHash,
		CreatedAt: r.CreatedAt, LastLoginAt: r.LastLoginAt, LastHWID: r.LastHWID,
		Role: r.Role, BannedUntil: r.BannedUntil, BanReason: r.BanReason, BanBy: r.BanBy,
	}
}

func (fs *FileStore) persistUsers() {
	rows := make([]userRow, 0, len(fs.users))
	for _, u := range fs.users {
		rows = append(rows, userToRow(u))
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	b, _ := json.MarshalIndent(rows, "", " ")
	_ = os.WriteFile(fs.usersPath(), b, 0o644)
}

func (fs *FileStore) persistBans() {
	b, _ := json.MarshalIndent(fs.bans, "", " ")
	_ = os.WriteFile(fs.bansPath(), b, 0o644)
}

// ---- Users ----

func (fs *FileStore) CreateUser(_ context.Context, username, passwordHash string) (User, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	key := strings.ToLower(username)
	if _, ok := fs.users[key]; ok {
		return User{}, ErrUsernameTaken
	}
	u := User{
		ID:           fs.nextID,
		Username:     username,
		PasswordHash: passwordHash,
		CreatedAt:    time.Now(),
	}
	fs.nextID++
	fs.users[key] = u
	fs.byID[u.ID] = u
	fs.persistUsers()
	return u, nil
}

func (fs *FileStore) UserByName(_ context.Context, username string) (User, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	u, ok := fs.users[strings.ToLower(username)]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

func (fs *FileStore) UserByID(_ context.Context, id int64) (User, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	u, ok := fs.byID[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

// ---- Part 5: RBAC + hesab banı ----

// SetRole updates a user's RBAC role (0 Player .. 4 Developer).
func (fs *FileStore) SetRole(_ context.Context, id int64, role int) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for k, u := range fs.users {
		if u.ID == id {
			u.Role = role
			fs.users[k] = u
			fs.byID[id] = u
			fs.persistUsers()
			return nil
		}
	}
	return ErrNotFound
}

// BanAccount sets an account-level ban with an expiry (zero = permanent).
func (fs *FileStore) BanAccount(_ context.Context, id int64, until time.Time, reason, by string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for k, u := range fs.users {
		if u.ID == id {
			var untilPtr *time.Time
			if !until.IsZero() {
				untilPtr = &until
			}
			u.BannedUntil, u.BanReason, u.BanBy = untilPtr, reason, by
			fs.users[k] = u
			fs.byID[id] = u
			fs.persistUsers()
			return nil
		}
	}
	return ErrNotFound
}

// UnbanAccount clears the account-level ban.
func (fs *FileStore) UnbanAccount(_ context.Context, id int64) error {
	return fs.BanAccount(context.Background(), id, time.Time{}, "", "")
}

// ---- Part 5: audit log ----

func (fs *FileStore) auditPath() string { return filepath.Join(fs.dir, "audit.jsonl") }

// WriteAudit appends one entry to the JSONL audit log and the RAM ring.
func (fs *FileStore) WriteAudit(_ context.Context, e AuditEntry) error {
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	fs.auditMu.Lock()
	defer fs.auditMu.Unlock()
	f, err := os.OpenFile(fs.auditPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	fs.auditRing = append(fs.auditRing, e)
	if len(fs.auditRing) > 500 {
		fs.auditRing = fs.auditRing[len(fs.auditRing)-500:]
	}
	return nil
}

// RecentAudit returns the newest n entries (RAM ring).
func (fs *FileStore) RecentAudit(_ context.Context, limit int) ([]AuditEntry, error) {
	fs.auditMu.Lock()
	defer fs.auditMu.Unlock()
	n := len(fs.auditRing)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]AuditEntry, n)
	copy(out, fs.auditRing[len(fs.auditRing)-n:])
	// ən yeni əvvəldə
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (fs *FileStore) TouchLogin(_ context.Context, id int64, hwid string, at time.Time) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	u, ok := fs.byID[id]
	if !ok {
		return ErrNotFound
	}
	u.LastLoginAt = at
	u.LastHWID = hwid
	fs.byID[id] = u
	fs.users[strings.ToLower(u.Username)] = u
	fs.persistUsers()
	return nil
}

// HWIDOfUser returns the last device id used by a username (admin bans).
func (fs *FileStore) HWIDOfUser(_ context.Context, username string) (string, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	u, ok := fs.users[strings.ToLower(username)]
	if !ok {
		return "", ErrNotFound
	}
	return u.LastHWID, nil
}

// ---- Inventory ----

// LoadInventory reads the persisted inventory JSON of an account.
func (fs *FileStore) LoadInventory(_ context.Context, userID int64) (string, error) {
	fs.invMu.Lock()
	defer fs.invMu.Unlock()
	return fs.inv[userID], nil // yoxdursa "" qaytarır
}

// SaveInventory persists the inventory JSON of an account.
func (fs *FileStore) SaveInventory(_ context.Context, userID int64, raw string) error {
	fs.invMu.Lock()
	fs.inv[userID] = raw
	b, _ := json.MarshalIndent(fs.inv, "", " ")
	fs.invMu.Unlock()
	return os.WriteFile(fs.invPath(), b, 0o644)
}

// ---- HWIDBans ----

func (fs *FileStore) BannedHWID(_ context.Context, hwid string) (string, bool, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	b, ok := fs.bans[hwid]
	return b.Reason, ok, nil
}

func (fs *FileStore) BanHWID(_ context.Context, hwid, reason, by string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.bans[hwid] = banRow{Reason: reason, BannedBy: by, At: time.Now()}
	fs.persistBans()
	return nil
}

func (fs *FileStore) UnbanHWID(_ context.Context, hwid string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	delete(fs.bans, hwid)
	fs.persistBans()
	return nil
}

// ---- Worlds (one file per world, single binary blob) ----

func (fs *FileStore) LoadWorld(_ context.Context, name string) (WorldRecord, bool, error) {
	safe := sanitize(name)
	if safe == "" {
		return WorldRecord{}, false, errors.New("store: bad world name")
	}
	b, err := os.ReadFile(filepath.Join(fs.worldsDir(), safe+".bin"))
	if err != nil {
		if os.IsNotExist(err) {
			return WorldRecord{}, false, nil
		}
		return WorldRecord{}, false, err
	}
	var rec worldFile
	if err := json.Unmarshal(b, &rec); err != nil {
		return WorldRecord{}, false, err
	}
	out := WorldRecord{Name: name, Data: rec.Data, Revision: rec.Revision, UpdatedAt: rec.UpdatedAt}
	return out, true, nil
}

func (fs *FileStore) SaveWorld(_ context.Context, rec WorldRecord) error {
	safe := sanitize(rec.Name)
	if safe == "" {
		return errors.New("store: bad world name")
	}
	b, err := json.Marshal(worldFile{Data: rec.Data, Revision: rec.Revision, UpdatedAt: rec.UpdatedAt})
	if err != nil {
		return err
	}
	tmp := filepath.Join(fs.worldsDir(), safe+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(fs.worldsDir(), safe+".bin"))
}

type worldFile struct {
	Data      []byte    `json:"data"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ---- Presence (in-memory fallback for Redis) ----

// MemPresence implements Presence without Redis (dev mode).
type MemPresence struct {
	mu     sync.Mutex
	online map[int64]string
}

// NewMemPresence creates the in-memory presence layer.
func NewMemPresence() *MemPresence { return &MemPresence{online: map[int64]string{}} }

// SetOnline marks a user online in a world.
func (m *MemPresence) SetOnline(_ context.Context, userID int64, world string) error {
	m.mu.Lock()
	m.online[userID] = world
	m.mu.Unlock()
	return nil
}

// SetOffline marks a user offline.
func (m *MemPresence) SetOffline(_ context.Context, userID int64) error {
	m.mu.Lock()
	delete(m.online, userID)
	m.mu.Unlock()
	return nil
}

// OnlineCount returns the number of online users.
func (m *MemPresence) OnlineCount(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.online), nil
}

func sanitize(name string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteRune(c)
		}
	}
	return b.String()
}
