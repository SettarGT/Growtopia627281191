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
	inv   map[int64]map[byte]uint16 // userID -> item stacks

	presenceMu sync.Mutex
	online     map[int64]string // userID -> world
}

type banRow struct {
	Reason   string    `json:"reason"`
	BannedBy string    `json:"banned_by"`
	At       time.Time `json:"at"`
}

type userRow struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"password_hash"`
	CreatedAt    time.Time `json:"created_at"`
	LastLoginAt  time.Time `json:"last_login_at"`
	LastHWID     string    `json:"last_hwid"`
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
		inv:    map[int64]map[byte]uint16{},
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
			u := User(r)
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

func (fs *FileStore) persistUsers() {
	rows := make([]userRow, 0, len(fs.users))
	for _, u := range fs.users {
		rows = append(rows, userRow(u))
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

// LoadInventory reads the persisted item stacks of an account.
func (fs *FileStore) LoadInventory(_ context.Context, userID int64) (map[byte]uint16, error) {
	fs.invMu.Lock()
	defer fs.invMu.Unlock()
	inv, ok := fs.inv[userID]
	if !ok {
		return nil, nil
	}
	out := make(map[byte]uint16, len(inv))
	for k, v := range inv {
		out[k] = v
	}
	return out, nil
}

// SaveInventory persists the item stacks of an account.
func (fs *FileStore) SaveInventory(_ context.Context, userID int64, inv map[byte]uint16) error {
	fs.invMu.Lock()
	cp := make(map[byte]uint16, len(inv))
	for k, v := range inv {
		cp[k] = v
	}
	fs.inv[userID] = cp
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
