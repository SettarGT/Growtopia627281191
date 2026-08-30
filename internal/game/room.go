package game

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// SessionRef is the game core's view of a connected client. The server
// package implements it; the game package never imports transport code,
// which keeps the simulation independent from the network layer.
type SessionRef interface {
	ID() uint32
	UserID() int64
	Username() string
	Token() string
	Send(b []byte) bool // non-blocking enqueue to the outbound queue
	Kick(code byte, msg string)
	Kind() string // "ws" or "udp"
	// Part 5 (TDD §3): RBAC rolu və cihaz kimliyi — admin əmrləri,
	// audit log və ban üçün oyun nüvəsinin bilməsi lazımdır.
	Role() byte
	HWID() string
	// SetRoom — dünya keçidində sessiyanın room göstəricisini yenidən
	// bağlayır (TDD Part 4 §6): yeni paketlər yeni otağa yönlənir.
	SetRoom(r *Room)
}

// Options configures the world simulation.
type Options struct {
	SimRate       int
	SnapshotEvery int
	SaveInterval  time.Duration
	UnloadAfter   time.Duration
	AOIRadius     float64 // pixels
	ItemsFile     string  // item DB JSON (boş = kod daxilindəki standart baza)
}

// Drop physics/lifecycle constants (TDD Part 2 §4).
const (
	DropSize        = 12.0 // px, half = 6
	DropGravity     = 1400.0
	DropMaxFall     = 500.0
	MagnetRadius    = 40.0 // "1 blokluğuna yaxınlaşdıqda" — maqnit effekt
	PickupRadius    = 22.0
	DropDespawn     = time.Hour  // 1 saat sonra avtomatik silinir
	MaxDropsInWorld = 200        // yaddaş qoruması: ən köhnə drop silinir
	dropIDBase      = 0x40000000 // drop id-lər sessiya id-lərindən ayrılır

	invSaveInterval = 5 * time.Second
	hazardCooldown  = 600 * time.Millisecond
	hazardKnockback = -520.0 // vy impulse
	hazardDamage    = 5
)

// Manager owns all loaded worlds. Each world runs in its own goroutine
// (actor model): all world state is owned by exactly one goroutine, so
// there are no locks on the hot path and multiple worlds scale across
// CPU cores naturally.
type Manager struct {
	opts  Options
	store store.Worlds
	inv   store.Inventory // may be nil (RAM-only inventories)
	db    *ItemDB         // item database (TDD Part 3 §1)
	rng   *rand.Rand      // server-side RNG (TDD Part 3 §5, anti-manipulation)
	log   *slog.Logger

	mu    sync.RWMutex
	rooms map[string]*Room
	wg    sync.WaitGroup

	// observability (atomics, safe from any goroutine)
	savesTotal      atomic.Int64
	lastSaveMs      atomic.Int64
	lastSaveRaw     atomic.Int64
	lastSaveBlob    atomic.Int64
	lastSaveAtUnix  atomic.Int64
	dropsSpawned    atomic.Int64
	dropsPicked     atomic.Int64
	placesAccepted  atomic.Int64
	placesRejected  atomic.Int64
	punchesRejected atomic.Int64
	plantsPlanted   atomic.Int64
	plantsSpliced   atomic.Int64
	plantsHarvested atomic.Int64

	// Part 4
	locksPlaced   atomic.Int64
	locksBroken   atomic.Int64
	tradesDone    atomic.Int64
	tradesFailed  atomic.Int64
	chatsSeen     atomic.Int64
	broadcasts    atomic.Int64
	worldSwitches atomic.Int64

	// presence — bütün onlayn oyunçular (userID → ad+dünya); /find üçün
	presenceMu sync.Mutex
	presence   map[int64]presenceEnt

	// --- Part 5 (TDD §1-§5): anti-bot, RBAC, audit, maintenance ---
	users   store.Users       // admin əmrləri üçün (nil ola bilər)
	bans    store.HWIDBans    // /ban: cihaz banı (nil ola bilər)
	auditWr store.AuditWriter // audit log sink (nil = yalnız RAM ring)
	antibot AntiBotConfig
	mutedMu sync.Mutex
	muted   map[int64]time.Time // userID → mute bitmə vaxtı
	maint   atomic.Bool         // texniki fasilə rejimi

	captchasIssued atomic.Int64
	botSuspects    atomic.Int64
	wealthAlerts   atomic.Int64
	mutesIssued    atomic.Int64
	ipBans         atomic.Int64 // server layı bildirir (IPGuard)

	auditMu   sync.Mutex
	auditRing []store.AuditEntry

	// sessIdx — bütün onlayn sessiyaların thread-safe reyestri
	// (admin əmrləri başqa otaqlardan çağırılır; Room daxili vəziyyətə
	// yalnız öz aktyoru toxuna bilər — buna görə ayrıca mutexlu index).
	sessMu  sync.Mutex
	sessIdx map[uint32]*sessInfo
}

// sessInfo — onlayn sessiyanın surəti (cross-room oxunuş üçün).
type sessInfo struct {
	Ref       SessionRef
	UserID    int64
	Name      string
	World     string
	Role      byte
	Invisible bool
}

// presenceEnt — onlayn oyunçunun qeydi (/find komandası).
type presenceEnt struct {
	Name   string
	World  string
	UserID int64
}

// NewManager creates the world manager.
func NewManager(st store.Worlds, inv store.Inventory, log *slog.Logger, opts Options) *Manager {
	if opts.SimRate <= 0 {
		opts.SimRate = 30
	}
	if opts.SnapshotEvery <= 0 {
		opts.SnapshotEvery = 1
	}
	if opts.AOIRadius <= 0 {
		opts.AOIRadius = 48 * TileSize
	}
	db := DefaultItemDB()
	if opts.ItemsFile != "" {
		if loaded, err := LoadItemDBFile(opts.ItemsFile); err != nil {
			log.Warn("items faylı yüklənə bilmədi, standart baza istifadə olunur",
				"file", opts.ItemsFile, "err", err)
		} else {
			db = loaded
			log.Info("item database yükləndi", "file", opts.ItemsFile,
				"items", len(db.items), "splices", len(db.splices), "slots", db.MaxSlots())
		}
	}
	return &Manager{opts: opts, store: st, inv: inv, db: db, log: log,
		rng:      rand.New(rand.NewSource(time.Now().UnixNano() ^ int64(os.Getpid()))),
		rooms:    map[string]*Room{},
		presence: map[int64]presenceEnt{},
		muted:    map[int64]time.Time{},
		antibot:  DefaultAntiBotConfig(),
		sessIdx:  map[uint32]*sessInfo{}}
}

// ItemDB returns the loaded item database (for /items.json serving).
func (m *Manager) ItemDB() *ItemDB { return m.db }

// PlantStats reports plant lifecycle counters.
func (m *Manager) PlantStats() (planted, spliced, harvested int64) {
	return m.plantsPlanted.Load(), m.plantsSpliced.Load(), m.plantsHarvested.Load()
}

// Part4Stats reports lock/trade/chat/world-switch counters (TDD Part 4).
func (m *Manager) Part4Stats() (locksPlaced, locksBroken, tradesDone, tradesFailed, chats, broadcasts, worldSwitches int64) {
	return m.locksPlaced.Load(), m.locksBroken.Load(), m.tradesDone.Load(),
		m.tradesFailed.Load(), m.chatsSeen.Load(), m.broadcasts.Load(), m.worldSwitches.Load()
}

// ErrMaintenance — texniki fasilə rejimi aktivdir.
var ErrMaintenance = errors.New("texniki fasilə rejimi aktivdir")

// sessRegister / sessUnregister / sessUpdate — cross-room sessiya reyestri.
func (m *Manager) sessRegister(info *sessInfo) {
	m.sessMu.Lock()
	m.sessIdx[info.Ref.ID()] = info
	m.sessMu.Unlock()
}

func (m *Manager) sessUnregister(id uint32) {
	m.sessMu.Lock()
	delete(m.sessIdx, id)
	m.sessMu.Unlock()
}

// sessUpdateWorld — dünya keçidində reyestri yeniləyir.
func (m *Manager) sessUpdateWorld(id uint32, world string) {
	m.sessMu.Lock()
	if info, ok := m.sessIdx[id]; ok {
		info.World = world
	}
	m.sessMu.Unlock()
}

// sessSetInvisible — /invisible rejistrə də düşür (/find gizlətsin deyə).
func (m *Manager) sessSetInvisible(id uint32, on bool) {
	m.sessMu.Lock()
	if info, ok := m.sessIdx[id]; ok {
		info.Invisible = on
	}
	m.sessMu.Unlock()
}

// RoomInfo is a point-in-time copy of room status for observability.
type RoomInfo struct {
	Name      string `json:"name"`
	Players   int    `json:"players"`
	Drops     int    `json:"drops"`
	Revision  int64  `json:"revision"`
	Dirty     bool   `json:"dirty"`
	Tick      uint32 `json:"tick"`
	LastSave  string `json:"last_save"`
	WorldSize string `json:"world_size"`
}

// Snapshot returns status of all loaded worlds (lock-free per room).
func (m *Manager) Snapshot() []RoomInfo {
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()

	out := make([]RoomInfo, 0, len(rooms))
	for _, r := range rooms {
		out = append(out, r.info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SaveStats reports (total saves, last duration ms, raw bytes, blob bytes).
func (m *Manager) SaveStats() (int64, int64, int64, int64) {
	return m.savesTotal.Load(), m.lastSaveMs.Load(), m.lastSaveRaw.Load(), m.lastSaveBlob.Load()
}

// DropStats reports (spawned total, picked total, places ok, places rejected).
func (m *Manager) DropStats() (int64, int64, int64, int64, int64) {
	return m.dropsSpawned.Load(), m.dropsPicked.Load(), m.placesAccepted.Load(), m.placesRejected.Load(), m.punchesRejected.Load()
}

// Join loads (or creates) a world and enqueues a join for the session.
func (m *Manager) Join(worldName string, sess SessionRef) (*Room, error) {
	// Part 5 (TDD §5): texniki fasilə rejimində yalnız Moderator+ daxil ola bilər.
	if m.maint.Load() && sess.Role() < protocol.RoleModerator {
		return nil, ErrMaintenance
	}
	for attempt := 0; attempt < 2; attempt++ {
		m.mu.Lock()
		room := m.rooms[worldName]
		if room == nil {
			world, err := m.loadWorld(worldName)
			if err != nil {
				m.mu.Unlock()
				return nil, err
			}
			room = newRoom(m, world)
			m.rooms[worldName] = room
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				room.Run()
			}()
			m.log.Info("world loaded", "world", worldName, "revision", world.Revision,
				"tiles", world.W*world.H, "layers", LayerCount)
		}
		m.mu.Unlock()

		if room.push(event{kind: evJoin, sess: sess}) {
			return room, nil
		}
		// room stopped between lookup and push: drop it and retry
		m.mu.Lock()
		if m.rooms[worldName] == room {
			delete(m.rooms, worldName)
		}
		m.mu.Unlock()
	}
	return nil, ErrRoomClosed
}

// Leave enqueues a leave for a session already inside a room.
func (m *Manager) Leave(room *Room, sess SessionRef) {
	if room == nil {
		return
	}
	room.push(event{kind: evLeave, sess: sess})
}

// PushInput routes a movement-intent packet into the owning room actor.
func (m *Manager) PushInput(room *Room, sess SessionRef, in protocol.Input) {
	if room == nil {
		return
	}
	room.push(event{kind: evInput, sess: sess, input: in})
}

// PushPunch routes a punch intent into the owning room actor.
func (m *Manager) PushPunch(room *Room, sess SessionRef, p protocol.Punch) {
	if room == nil {
		return
	}
	room.push(event{kind: evPunch, sess: sess, punch: p})
}

// PushPlace routes a placement intent into the owning room actor.
func (m *Manager) PushPlace(room *Room, sess SessionRef, p protocol.Place) {
	if room == nil {
		return
	}
	room.push(event{kind: evPlace, sess: sess, place: p})
}

// PushDropItem routes an item-drop intent into the owning room actor.
func (m *Manager) PushDropItem(room *Room, sess SessionRef, d protocol.DropItem) {
	if room == nil {
		return
	}
	room.push(event{kind: evDropItem, sess: sess, dropItem: d})
}

// --- Part 4: yeni paketlərin room actor-una yönləndirilməsi ---

// PushChat routes a chat message / command into the room actor.
func (m *Manager) PushChat(room *Room, sess SessionRef, p protocol.Chat) {
	if room == nil {
		return
	}
	room.push(event{kind: evChat, sess: sess, p4: p})
}

// PushTradeReq routes a trade invite/accept into the room actor.
func (m *Manager) PushTradeReq(room *Room, sess SessionRef, p protocol.TradeReq) {
	if room == nil {
		return
	}
	room.push(event{kind: evTradeReq, sess: sess, p4: p})
}

// PushTradeOffer routes a trade offer change into the room actor.
func (m *Manager) PushTradeOffer(room *Room, sess SessionRef, p protocol.TradeOffer) {
	if room == nil {
		return
	}
	room.push(event{kind: evTradeOffer, sess: sess, p4: p})
}

// PushTradeAccept routes a trade acceptance into the room actor.
func (m *Manager) PushTradeAccept(room *Room, sess SessionRef, p protocol.TradeAccept) {
	if room == nil {
		return
	}
	room.push(event{kind: evTradeAccept, sess: sess, p4: p})
}

// PushTradeCancel routes a trade cancellation into the room actor.
func (m *Manager) PushTradeCancel(room *Room, sess SessionRef, p protocol.TradeCancel) {
	if room == nil {
		return
	}
	room.push(event{kind: evTradeCancel, sess: sess, p4: p})
}

// PushLockManage routes a lock access-list change into the room actor.
func (m *Manager) PushLockManage(room *Room, sess SessionRef, p protocol.LockManage) {
	if room == nil {
		return
	}
	room.push(event{kind: evLockManage, sess: sess, p4: p})
}

// PushDoorSet routes a door attribute change into the room actor.
func (m *Manager) PushDoorSet(room *Room, sess SessionRef, p protocol.DoorSet) {
	if room == nil {
		return
	}
	room.push(event{kind: evDoorSet, sess: sess, p4: p})
}

// PushDoorEnter routes a door traversal into the room actor.
func (m *Manager) PushDoorEnter(room *Room, sess SessionRef, p protocol.DoorEnter) {
	if room == nil {
		return
	}
	room.push(event{kind: evDoorEnter, sess: sess, p4: p})
}

// PushSwitchWorld routes a world-switch request into the room actor.
func (m *Manager) PushSwitchWorld(room *Room, sess SessionRef, p protocol.SwitchWorld) {
	if room == nil {
		return
	}
	room.push(event{kind: evSwitchWorld, sess: sess, p4: p})
}

// PushStoreBuy routes a store purchase into the room actor.
func (m *Manager) PushStoreBuy(room *Room, sess SessionRef, p protocol.StoreBuy) {
	if room == nil {
		return
	}
	room.push(event{kind: evStoreBuy, sess: sess, p4: p})
}

// PushCompress routes a currency compress into the room actor.
func (m *Manager) PushCompress(room *Room, sess SessionRef, p protocol.Compress) {
	if room == nil {
		return
	}
	room.push(event{kind: evCompress, sess: sess, p4: p})
}

// Flush asks every loaded room to persist immediately (admin endpoint).
func (m *Manager) Flush() {
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		r.push(event{kind: evFlush})
	}
}

// Shutdown stops all rooms (each performs a final synchronous save).
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.rooms = map[string]*Room{}
	m.mu.Unlock()
	for _, r := range rooms {
		r.push(event{kind: evStop})
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		m.log.Warn("world shutdown timed out")
	}
}

func (m *Manager) loadWorld(name string) (*World, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec, found, err := m.store.LoadWorld(ctx, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return NewDefaultWorld(name, m.db), nil
	}
	world, err := DecodeBlob(name, rec.Data, m.db)
	if err != nil {
		m.log.Error("world blob corrupt, regenerating", "world", name, "err", err)
		return NewDefaultWorld(name, m.db), nil
	}
	world.Revision = rec.Revision
	world.EnsureDoor()
	return world, nil
}

func (m *Manager) roomDone(r *Room) {
	m.mu.Lock()
	if m.rooms[r.name] == r {
		delete(m.rooms, r.name)
	}
	m.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Room actor
// ---------------------------------------------------------------------------

type evKind int

const (
	evJoin evKind = iota
	evLeave
	evInput
	evPunch
	evPlace
	evDropItem
	evFlush
	evStop
	// --- Part 4 (TDD §4-§7) ---
	evChat
	evTradeReq
	evTradeOffer
	evTradeAccept
	evTradeCancel
	evLockManage
	evDoorSet
	evDoorEnter
	evSwitchWorld
	evStoreBuy
	evCompress
	evBroadcast
	// --- Part 5 (TDD §1, §4) ---
	evCaptchaAnswer
	evStaffAlert
	evMaintenance
	evSetRole
)

type event struct {
	kind     evKind
	sess     SessionRef
	input    protocol.Input
	punch    protocol.Punch
	place    protocol.Place
	dropItem protocol.DropItem
	p4       any    // Part 4 paketi (typed protocol struct)
	spawnAt  string // evJoin üçün: hədəf qapı id (dünya keçidində)
	raw      []byte // evBroadcast üçün: hazır paket
	role     byte   // Part 5: evSetRole üçün yeni rol
}

type playerEnt struct {
	name      string
	userID    int64
	state     PlayerState
	queue     []protocol.Input // pending inputs to simulate
	lastMask  byte
	lastSeq   uint32
	lastPunch time.Time
	lastPlace time.Time
	lastChat  time.Time // Part 4 §5: chat spam filtri

	inv      *Inventory // slotlu inventar (actor-owned, atomik əməliyyatlar)
	invDirty bool
	invFound bool // had a persisted inventory

	lastHazard time.Time
	joinedAt   time.Time

	// --- Part 5 (TDD §1, §3): anti-bot izi + RBAC ---
	role           byte
	invisible      bool      // moderator gizli izləmə rejimi
	frozenUntil    time.Time // bot-suspect: captcha bitənədək input dondurulur
	captchaCode    string
	captchaExpires time.Time
	lastPunchAt    time.Time // interval analiz (auto-clicker)
	lastPunchDelta int64     // ms dəqiqliyində interval (TDD: "eyni ms interval")
	sameDeltaCount int
	farmTx, farmTy int // auto-farm izləmə: eyni xanada dalbadal əməliyyat
	farmSince      time.Time
	wealthAlerted  map[uint16]bool // hər item üçün təkrar xəbərdarlıq almmasın
}

type dropEnt struct {
	id        uint32
	item      uint16
	count     uint16
	x, y      float64
	vx, vy    float64
	spawnedAt time.Time
	// noFitUntil: inventarı dolu oyunçu üçün pickup backoff —
	// hər tick yenidən cəhd edib "Inventory Full" spam etməmək üçün.
	noFitUntil time.Time
}

type dmgEntry struct {
	hits    int
	lastHit time.Time
}

// Room is one loaded world actor. All fields below are owned by the actor
// goroutine — no locks needed on the simulation path.
type Room struct {
	name  string
	world *World
	mgr   *Manager
	log   *slog.Logger

	sessions map[uint32]SessionRef
	players  map[uint32]*playerEnt
	damage   map[int]dmgEntry // key: (layer<<28)|(y*W+x) — bounded by W,H ≤ 512
	drops    map[uint32]*dropEnt

	// --- Part 4 (actor-owned) ---
	trades       map[uint32]*tradeState // iştirakçı entity → aktiv ticarət
	tradeInvites map[uint32]tradeInvite // hədəf entity → gözləyən dəvət

	dirty       bool
	lastSaveAt  time.Time
	emptySince  time.Time
	tick        uint32
	simDT       float64
	nextDropID  uint32
	events      chan event
	stoppedFlag atomic.Bool
	lastInvSave time.Time

	// status atomics (read by /status.json handler)
	statPlayers  atomic.Int32
	statDrops    atomic.Int32
	statTick     atomic.Uint32
	statDirty    atomic.Bool
	statRev      atomic.Int64
	statLastSave atomic.Int64
}

// ErrRoomClosed is returned when a world is shutting down.
var ErrRoomClosed = ErrClosed{}

// ErrClosed marks a room as closed.
type ErrClosed struct{}

func (ErrClosed) Error() string { return "game: room closed" }

func newRoom(m *Manager, world *World) *Room {
	return &Room{
		name:         world.Name,
		world:        world,
		mgr:          m,
		log:          m.log.With("world", world.Name),
		sessions:     map[uint32]SessionRef{},
		players:      map[uint32]*playerEnt{},
		damage:       map[int]dmgEntry{},
		drops:        map[uint32]*dropEnt{},
		trades:       map[uint32]*tradeState{},
		tradeInvites: map[uint32]tradeInvite{},
		lastSaveAt:   time.Now(),
		simDT:        1.0 / float64(m.opts.SimRate),
		nextDropID:   dropIDBase,
		events:       make(chan event, 1024),
	}
}

// push enqueues an event for the actor; kicks the session if saturated.
func (r *Room) push(ev event) bool {
	if r.stoppedFlag.Load() {
		return false
	}
	select {
	case r.events <- ev:
		return true
	default:
		if ev.sess != nil {
			ev.sess.Kick(protocol.FailRateLimit, "serverhadə: event queue doludur")
		}
		return true
	}
}

// Run is the actor loop: it owns the world state exclusively.
func (r *Room) Run() {
	interval := time.Second / time.Duration(r.mgr.opts.SimRate)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		// drain everything queued so far (non-blocking)
		for drained := false; !drained; {
			select {
			case ev := <-r.events:
				if r.handle(ev) {
					return
				}
			default:
				drained = true
			}
		}

		select {
		case ev := <-r.events:
			if r.handle(ev) {
				return
			}
		case <-ticker.C:
			r.tick++
			r.statTick.Store(r.tick)
			r.simulate()
			r.simulateDrops()
			r.decayDamage()
			r.maybeSaveInventories()
			if r.tick%uint32(r.mgr.opts.SnapshotEvery) == 0 {
				r.sendSnapshots()
			}
			r.maybeSave(false)
			if r.maybeUnload() {
				return
			}
		}
	}
}

// handle processes one event; returns true when the room must stop.
func (r *Room) handle(ev event) bool {
	switch ev.kind {
	case evJoin:
		r.joinAt(ev.sess, ev.spawnAt)
		return false
	case evLeave:
		r.remove(ev.sess.ID())
		return false
	case evInput:
		pl := r.players[ev.sess.ID()]
		if pl == nil {
			return false
		}
		if ev.input.Seq <= pl.lastSeq {
			return false // stale or replayed input
		}
		if len(pl.queue) >= 64 {
			pl.queue = pl.queue[:0] // hopelessly behind; drop backlog
		}
		pl.queue = append(pl.queue, ev.input)
		return false
	case evPunch:
		r.punch(ev.sess, ev.punch)
		return false
	case evPlace:
		r.place(ev.sess, ev.place)
		return false
	case evDropItem:
		r.dropItem(ev.sess, ev.dropItem)
		return false
	// --- Part 4 ---
	case evChat:
		if c, ok := ev.p4.(protocol.Chat); ok {
			r.chat(ev.sess, c)
		}
		return false
	case evTradeReq:
		if p, ok := ev.p4.(protocol.TradeReq); ok {
			r.tradeReq(ev.sess, p)
		}
		return false
	case evTradeOffer:
		if p, ok := ev.p4.(protocol.TradeOffer); ok {
			r.tradeOffer(ev.sess, p)
		}
		return false
	case evTradeAccept:
		if p, ok := ev.p4.(protocol.TradeAccept); ok {
			r.tradeAccept(ev.sess, p)
		}
		return false
	case evTradeCancel:
		if p, ok := ev.p4.(protocol.TradeCancel); ok {
			r.tradeCancel(ev.sess, p)
		}
		return false
	case evLockManage:
		if p, ok := ev.p4.(protocol.LockManage); ok {
			r.lockManage(ev.sess, p)
		}
		return false
	case evDoorSet:
		if p, ok := ev.p4.(protocol.DoorSet); ok {
			r.doorSet(ev.sess, p)
		}
		return false
	case evDoorEnter:
		if p, ok := ev.p4.(protocol.DoorEnter); ok {
			r.doorEnter(ev.sess, p)
		}
		return false
	case evSwitchWorld:
		if p, ok := ev.p4.(protocol.SwitchWorld); ok {
			r.switchWorld(ev.sess, p)
		}
		return false
	case evStoreBuy:
		if p, ok := ev.p4.(protocol.StoreBuy); ok {
			r.storeBuy(ev.sess, p)
		}
		return false
	case evCompress:
		if p, ok := ev.p4.(protocol.Compress); ok {
			r.compress(ev.sess, p)
		}
		return false
	case evBroadcast:
		for _, s := range r.sessions {
			s.Send(ev.raw)
		}
		return false
	// --- Part 5 ---
	case evCaptchaAnswer:
		if p, ok := ev.p4.(protocol.CaptchaAnswer); ok {
			r.captchaAnswer(ev.sess, p)
		}
		return false
	case evStaffAlert:
		// yalnız Moderator+ rollarına görünən sistem mesajı
		for id, s := range r.sessions {
			if pl := r.players[id]; pl != nil && pl.role >= protocol.RoleModerator {
				s.Send(ev.raw)
			}
		}
		return false
	case evMaintenance:
		r.maintenanceKick()
		return false
	case evSetRole:
		if pl := r.players[ev.sess.ID()]; pl != nil {
			pl.role = ev.role
		}
		return false
	case evFlush:
		r.forceSave()
		return false
	case evStop:
		r.maybeSave(true)
		r.saveAllInventories()
		r.stoppedFlag.Store(true)
		r.log.Info("world unloaded", "players", len(r.players), "revision", r.world.Revision)
		return true
	}
	return false
}

// ---------------------------------------------------------------- join/leave

func (r *Room) join(sess SessionRef) {
	r.joinAt(sess, "")
}

// joinAt — join, amma spawn hədəfi ilə: spawnDoorID boşdursa əsas qapı,
// doludursa hədəf dünyada Door_ID-si uyğun gələn qapının yanı (TDD Part 4 §6).
func (r *Room) joinAt(sess SessionRef, spawnDoorID string) {
	id := sess.ID()
	if _, exists := r.sessions[id]; exists {
		return
	}

	// spawn at the main door with a small deterministic offset
	spawnX, spawnY := r.world.DoorSpawn()
	if spawnDoorID != "" {
		// qapı id-yə görə spawn: hədəf qapının yanı
		for key, d := range r.world.Doors {
			if d.DoorID == spawnDoorID {
				dx, dy := float64(key%r.world.W), float64(key/r.world.W)
				spawnX = dx*TileSize + TileSize/2
				spawnY = dy*TileSize - PlayerH/2 - 2
				break
			}
		}
	}
	spawnX += float64(int(id)%7-3) * 8.0
	if spawnX < TileSize {
		spawnX = TileSize
	}
	pl := &playerEnt{
		name:     sess.Username(),
		userID:   sess.UserID(),
		state:    PlayerState{X: spawnX, Y: spawnY, FacingRight: true},
		joinedAt: time.Now(),
		role:     sess.Role(), // Part 5: RBAC (badge, /spawnitem və s.)
	}
	r.sessions[id] = sess
	r.players[id] = pl
	r.emptySince = time.Time{}

	// Part 5: cross-room reyestr (admin əmrləri, /find)
	r.mgr.sessRegister(&sessInfo{Ref: sess, UserID: pl.userID, Name: pl.name,
		World: r.name, Role: pl.role})

	r.statPlayers.Store(int32(len(r.players)))
	r.statRev.Store(r.world.Revision)

	// send the login acknowledgment and the compressed world blob
	ok := protocol.LoginOK{
		SessionID:     id,
		PlayerID:      id,
		Token:         sess.Token(),
		SpawnX:        int16(math.Round(pl.state.X)),
		SpawnY:        int16(math.Round(pl.state.Y)),
		WorldName:     r.name,
		WorldW:        uint16(r.world.W),
		WorldH:        uint16(r.world.H),
		SimRate:       uint16(r.mgr.opts.SimRate),
		SnapshotEvery: uint16(r.mgr.opts.SnapshotEvery),
		Role:          pl.role, // Part 5
	}
	sess.Send(ok.Encode())
	if wd, err := r.world.WorldDataPacket(); err == nil {
		sess.Send(wd.Encode())
	} else {
		r.log.Error("world blob encode failed", "err", err)
	}

	// inventory: load from the store (v3 slotlu format; köhnə map formatı
	// da miqrasiya ilə oxunur), ya da starter kit ver
	pl.inv = NewInventory(r.mgr.db.MaxSlots())
	if r.mgr.inv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		raw, err := r.mgr.inv.LoadInventory(ctx, sess.UserID())
		cancel()
		if err != nil {
			r.log.Warn("inventory load failed", "err", err, "user", pl.name)
		} else if raw != "" {
			if saved, err := DecodeInventoryJSON(raw); err != nil {
				r.log.Warn("inventory JSON corrupt, starter kit verilir", "err", err, "user", pl.name)
			} else if saved != nil {
				saved.cap = r.mgr.db.MaxSlots()
				pl.inv = saved
				pl.invFound = true
			}
		}
	}
	if pl.inv.Empty() && !pl.invFound {
		for id, count := range r.mgr.db.StarterKit() {
			pl.inv.AddItem(r.mgr.db, id, count)
		}
		pl.invDirty = true
	}
	r.sendInventory(sess, pl)

	// mövcud bitkilər (TDD Part 3 §3): klient böyümə mərhələsini
	// timestamp-lardan ÖZÜ hesablayır — serverdə taymer yoxdur
	now := time.Now()
	for key, plant := range r.world.Plants {
		x, y := key%r.world.W, key/r.world.W
		sess.Send(plantPacket(x, y, plant, now, 0))
	}

	// existing floating items
	for _, d := range r.drops {
		sess.Send(protocol.DropSpawn{DropID: d.id, ItemID: d.item, Count: byte(d.count),
			X: int16(math.Round(d.x)), Y: int16(math.Round(d.y))}.Encode())
	}

	// mövcud kilidlər (TDD Part 4 §1): klient sahə rəngləməsi üçün
	r.sendLockInfos(sess)

	// presence qeydi (TDD Part 4 §5: /find)
	r.mgr.presenceSet(pl.userID, pl.name, r.name)

	r.log.Info("player joined", "user", pl.name, "entity", id, "transport", sess.Kind(),
		"players", len(r.players))
}

func (r *Room) remove(id uint32) {
	if _, ok := r.sessions[id]; ok {
		delete(r.sessions, id)
	}
	if pl, ok := r.players[id]; ok {
		// Part 4: aktiv ticarət/dəvətlər təmizlənir — tərəfdaş rollback alır
		r.cancelTradeFor(id, protocol.TradePartnerLeft)
		r.clearInvitesFor(id)
		r.saveInventory(pl, id)
		delete(r.players, id)
		r.mgr.presenceDel(pl.userID)
		r.mgr.sessUnregister(id)
		r.log.Info("player left", "user", pl.name, "entity", id, "players", len(r.players))
	}
	r.statPlayers.Store(int32(len(r.players)))
	if len(r.sessions) == 0 {
		r.emptySince = time.Now()
	}
}

// detach — save-inventory-siz çıxarış (dünya keçidində: save əvvəl sync edilib).
func (r *Room) detach(id uint32) {
	if _, ok := r.sessions[id]; ok {
		delete(r.sessions, id)
	}
	if pl, ok := r.players[id]; ok {
		r.cancelTradeFor(id, protocol.TradePartnerLeft)
		r.clearInvitesFor(id)
		delete(r.players, id)
		r.mgr.presenceDel(pl.userID)
		r.mgr.sessUnregister(id)
	}
	r.statPlayers.Store(int32(len(r.players)))
	if len(r.sessions) == 0 {
		r.emptySince = time.Now()
	}
}

// ---------------------------------------------------------------- simulation

// simulate advances every player by one fixed tick using only input intent.
// It also runs the hazard (lava) check and the unstuck safety net.
func (r *Room) simulate() {
	now := time.Now()
	for id, pl := range r.players {
		// --- Part 5: captcha vaxtı bitibsə → bot şübhəsi ilə atılır ---
		if pl.captchaExpires.After(time.Time{}) && now.After(pl.captchaExpires) {
			pl.captchaExpires = time.Time{} // təkrar atılmasın
			if s, ok := r.sessions[id]; ok {
				r.captchaTimeout(s, pl)
			} else {
				r.mgr.audit(store.AuditEntry{Event: "captcha_timeout", Actor: pl.name,
					Details: "sessiya artıq yoxdur"})
			}
		}
		// --- Part 5: dondurulmuş (bot-suspect) oyunçunun inputu sıfırlanır ---
		frozen := pl.frozenUntil.After(now)
		if frozen {
			pl.queue = pl.queue[:0]
			pl.lastMask = 0
		}
		consumed := 0
		for len(pl.queue) > 0 {
			// normally one input per tick; catch up to 4 when backlogged
			if consumed >= 1 && !(len(pl.queue) > 4 && consumed < 4) {
				break
			}
			in := pl.queue[0]
			pl.queue = pl.queue[1:]
			pl.lastMask = in.Mask
			pl.lastSeq = in.Seq
			pl.state.Step(in.Mask, r.world, r.simDT)
			consumed++
		}
		if consumed == 0 {
			// no fresh input arrived in time: keep holding the last keys
			pl.state.Step(pl.lastMask, r.world, r.simDT)
		}
		r.hazardCheck(id, pl, now)
		r.unstuck(id, pl)
	}
}

// hazardCheck applies lava damage + knockback when the player overlaps a
// hazard tile (server-authoritative: the client cannot dodge this).
func (r *Room) hazardCheck(id uint32, pl *playerEnt, now time.Time) {
	if now.Sub(pl.lastHazard) < hazardCooldown {
		return
	}
	const hw, hh = PlayerW / 2, PlayerH / 2
	tx0 := int((pl.state.X - hw) / TileSize)
	tx1 := int((pl.state.X + hw) / TileSize)
	ty0 := int((pl.state.Y - hh) / TileSize)
	ty1 := int((pl.state.Y + hh) / TileSize)
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			if r.mgr.db.TileHazard(r.world.Tile(tx, ty)) {
				pl.lastHazard = now
				// knockback: server-side impulse away from the hazard
				pl.state.VY = hazardKnockback
				pl.state.VX = (pl.state.X - (float64(tx)*TileSize + TileSize/2)) * 6.0
				if pl.state.VX > 260 {
					pl.state.VX = 260
				}
				if pl.state.VX < -260 {
					pl.state.VX = -260
				}
				eff := protocol.PlayerEffect{EntityID: id, Effect: 1, Value: hazardDamage}.Encode()
				for _, s := range r.sessions {
					s.Send(eff)
				}
				r.log.Debug("hazard hit", "user", pl.name, "tile", tx, " ", ty, "damage", hazardDamage)
				return
			}
		}
	}
}

// unstuck is the fly-hack / placement-glitch safety net: if a player body
// ever ends up embedded in solid blocks, the server ejects it upwards to
// the nearest free spot (or respawns it at the door).
func (r *Room) unstuck(id uint32, pl *playerEnt) {
	const hw, hh = PlayerW / 2, PlayerH / 2
	if !rectSolid(r.world, pl.state.X, pl.state.Y, hw, hh) {
		return
	}
	r.log.Warn("unstuck: player embedded in solid blocks", "entity", id, "user", pl.name)
	for i := 0; i < 12; i++ {
		pl.state.Y -= TileSize
		if !rectSolid(r.world, pl.state.X, pl.state.Y, hw, hh) {
			pl.state.VY = 0
			return
		}
	}
	pl.state.X, pl.state.Y = r.world.DoorSpawn()
	pl.state.VX, pl.state.VY = 0, 0
}

// simulateDrops advances floating items: gravity, tile collision, the
// magnet pull toward nearby players and pickup. Runs fully inside the
// actor — the server alone decides WHO picked the item (anti-dupe).
func (r *Room) simulateDrops() {
	if len(r.drops) == 0 {
		return
	}
	const half = DropSize / 2
	dt := r.simDT
	now := time.Now()

	// despawn expired drops (and enforce the world drop cap)
	for id, d := range r.drops {
		if now.Sub(d.spawnedAt) > DropDespawn {
			r.broadcastDropRemove(id)
			delete(r.drops, id)
		}
	}
	if len(r.drops) > MaxDropsInWorld {
		type aged struct {
			id uint32
			at time.Time
		}
		list := make([]aged, 0, len(r.drops))
		for id, d := range r.drops {
			list = append(list, aged{id, d.spawnedAt})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
		extra := len(r.drops) - MaxDropsInWorld
		for i := 0; i < extra; i++ {
			r.broadcastDropRemove(list[i].id)
			delete(r.drops, list[i].id)
		}
	}

	for id, d := range r.drops {
		// sonuncu pickup uğursuzdursa (inventar dolu) müvəqqəti keç —
		// item yerində qalır, oyunçu xəbərdarlığı təkrar-təkrar gəlmir
		if now.Before(d.noFitUntil) {
			continue
		}
		// --- magnet: the closest player within MagnetRadius pulls the item ---
		var bestID uint32
		var bestX, bestY, bestDist float64
		found := false
		for pid, pl := range r.players {
			dx := pl.state.X - d.x
			dy := pl.state.Y - d.y
			dist := math.Sqrt(dx*dx + dy*dy)
			if dist < MagnetRadius && (!found || dist < bestDist) {
				found = true
				bestID, bestX, bestY, bestDist = pid, pl.state.X, pl.state.Y, dist
			}
		}

		if found {
			// --- pickup: server decides the single winner ---
			if bestDist < PickupRadius {
				r.pickup(bestID, id, d)
				continue
			}
			// magnet acceleration toward the player
			inv := 1.0 / math.Max(bestDist, 1)
			d.vx += (bestX - d.x) * inv * 1600 * dt
			d.vy += (bestY - d.y) * inv * 1600 * dt
			limit := 300.0
			spd := math.Sqrt(d.vx*d.vx + d.vy*d.vy)
			if spd > limit {
				d.vx = d.vx / spd * limit
				d.vy = d.vy / spd * limit
			}
		} else {
			// --- gravity ---
			d.vy += DropGravity * dt
			if d.vy > DropMaxFall {
				d.vy = DropMaxFall
			}
		}

		// --- integrate X with tile collision ---
		dx := d.vx * dt
		d.x += dx
		if dropBlocked(r.world, d.x, d.y, half) {
			if dx > 0 {
				d.x = math.Floor((d.x+half)/TileSize)*TileSize - half - 0.01
			} else if dx < 0 {
				d.x = (math.Floor((d.x-half)/TileSize)+1)*TileSize + half + 0.01
			}
			if dropBlocked(r.world, d.x, d.y, half) {
				d.x -= dx
			}
			d.vx = 0
		}

		// --- integrate Y with tile collision ---
		dy := d.vy * dt
		d.y += dy
		if dropBlocked(r.world, d.x, d.y, half) {
			if dy > 0 {
				d.y = math.Floor((d.y+half)/TileSize)*TileSize - half - 0.01
			} else if dy < 0 {
				d.y = (math.Floor((d.y-half)/TileSize)+1)*TileSize + half + 0.01
			}
			if dropBlocked(r.world, d.x, d.y, half) {
				d.y -= dy
			}
			d.vy = 0
			// ground friction
			if d.vx > 0 {
				d.vx = math.Max(0, d.vx-300*dt)
			} else if d.vx < 0 {
				d.vx = math.Min(0, d.vx+300*dt)
			}
		}
	}
	r.statDrops.Store(int32(len(r.drops)))
}

// dropBlocked reports whether the small drop AABB overlaps a solid tile.
func dropBlocked(w CollisionWorld, x, y, half float64) bool {
	tx0 := int((x - half) / TileSize)
	tx1 := int((x + half) / TileSize)
	ty0 := int((y - half) / TileSize)
	ty1 := int((y + half) / TileSize)
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			if w.SolidAt(tx, ty) {
				return true
			}
		}
	}
	return false
}

// pickup awards a floating item to exactly one player and tells everyone
// else the item is gone (dupe prevention: the loser sees DropRemove).
func (r *Room) pickup(playerID, dropID uint32, d *dropEnt) {
	pl := r.players[playerID]
	if pl == nil {
		return
	}
	if pl.inv == nil {
		pl.inv = NewInventory(r.mgr.db.MaxSlots())
	}
	// ATOMİK əlavə: nə qədər yer varsa o qədər girir (TDD §2 overflow).
	added, leftover := pl.inv.AddItem(r.mgr.db, d.item, d.count)
	if added == 0 {
		// inventar DOLUDUR: item yerində qalır, oyunçuya xəbərdarlıq gedir
		d.noFitUntil = time.Now().Add(3 * time.Second)
		if sess := r.sessions[playerID]; sess != nil {
			sess.Send(protocol.Notify{Code: protocol.NotifyInvFull}.Encode())
		}
		return
	}
	pl.invDirty = true
	if leftover > 0 {
		// bir hissəsi yerləşdi, qalan hissə YERDƏ qalır
		d.count = leftover
		d.noFitUntil = time.Now().Add(3 * time.Second)
		if sess := r.sessions[playerID]; sess != nil {
			sess.Send(protocol.Notify{Code: protocol.NotifyInvFull}.Encode())
		}
	} else {
		r.broadcastDropRemove(dropID)
		delete(r.drops, dropID)
	}
	r.mgr.dropsPicked.Add(1)
	sess := r.sessions[playerID]
	if sess != nil {
		r.sendInventory(sess, pl)
		// Part 5 (TDD §4): "kim nə götürdü" audit qeydi
		r.auditFor(sess, "pickup", "", int(d.item), int(added), "")
	}
	r.log.Debug("item picked up", "user", pl.name, "item", r.mgr.db.ItemName(d.item),
		"count", added, "drop", dropID)
}

func (r *Room) broadcastDropRemove(dropID uint32) {
	pkt := protocol.DropRemove{DropID: dropID}.Encode()
	for _, s := range r.sessions {
		s.Send(pkt)
	}
}

// ---------------------------------------------------------------- punch/place

// tileKey packs (layer, x, y) into a map key.
func tileKey(layer byte, x, y int) int {
	return int(layer)<<28 | y<<10 | x
}

// inReach applies the TDD rule: only tiles inside a 5×5 square around the
// player's tile may be punched/placed (Chebyshev distance ≤ 2).
func inReach(playerX, playerY float64, tx, ty int) bool {
	ptx := int(playerX / TileSize)
	pty := int(playerY / TileSize)
	dx := ptx - tx
	if dx < 0 {
		dx = -dx
	}
	dy := pty - ty
	if dy < 0 {
		dy = -dy
	}
	return dx <= 2 && dy <= 2
}

// punch validates a block punch: cooldown, reach (5×5), layer, block
// durability. Everything is computed from server-owned positions.
func (r *Room) punch(sess SessionRef, p protocol.Punch) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	now := time.Now()
	// Part 5 (TDD §1): interval + auto-farm analizi cooldown-dan asılı olmayaraq
	r.antibotOnPunch(sess, pl, int(p.TileX), int(p.TileY), now)
	if now.Sub(pl.lastPunch) < PunchCooldownNs {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	if !r.world.InBounds(tx, ty) {
		return
	}
	layer := p.Layer
	if layer >= LayerCount {
		return
	}
	// --- TDD Part 3 §5: bu xanada AĞAC varsa → harvest yolu ---
	// (bitkilər fg məkanında yaşayır; tam böyüübüsə ANINDA qırılır)
	if plant := r.world.PlantAt(tx, ty); plant != nil && layer == LayerFG {
		if !inReach(pl.state.X, pl.state.Y, tx, ty) {
			pl.lastPunch = now
			r.mgr.punchesRejected.Add(1)
			return
		}
		// TDD Part 4 §1: bitki kilid sahəsindədir → icazə zənciri
		if !r.canBuild(pl, tx, ty) {
			pl.lastPunch = now
			r.denyTile(sess, tx, ty)
			return
		}
		pl.lastPunch = now
		r.harvest(sess, pl, tx, ty, plant)
		return
	}

	block := r.world.LayerTile(layer, tx, ty)
	hits := r.mgr.db.TileHits(block)

	// --- TDD Part 4 §1: kilid blokunun ÖZ tile-ına vurulub? ---
	if layer == LayerFG {
		if l := r.world.LockAtTile(tx, ty); l != nil {
			if !inReach(pl.state.X, pl.state.Y, tx, ty) {
				pl.lastPunch = now
				r.mgr.punchesRejected.Add(1)
				return
			}
			pl.lastPunch = now
			r.punchLock(sess, pl, tx, ty, l)
			return
		}
	}

	// --- TDD Part 4 §6: əsas qapıya vurulub? → dünya keçid paneli ---
	if block == BlockDoor && layer == LayerOverlay {
		sess.Send(protocol.DoorInfo{TileX: p.TileX, TileY: p.TileY}.Encode())
		pl.lastPunch = now
		return
	}

	// reach + breakability: any violation → reject with the current tile
	// so the client's prediction rolls back (the block "reappears")
	if !inReach(pl.state.X, pl.state.Y, tx, ty) || !r.mgr.db.TileKnown(block) || hits <= 0 {
		pl.lastPunch = now
		r.mgr.punchesRejected.Add(1)
		sess.Send(protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: layer, BlockID: block}.Encode())
		return
	}

	// --- TDD Part 4 §1: O(1) icazə zənciri — kilid sahəsindəmi? ---
	if !r.canBuild(pl, tx, ty) {
		pl.lastPunch = now
		r.denyTile(sess, tx, ty)
		return
	}

	pl.lastPunch = now
	key := tileKey(layer, tx, ty)
	entry := r.damage[key]
	if now.Sub(entry.lastHit) > DamageReset {
		entry = dmgEntry{}
	}
	entry.hits++
	entry.lastHit = now

	if entry.hits >= hits {
		// --- break ---
		delete(r.damage, key)
		r.world.SetLayerTile(layer, tx, ty, BlockAir)
		// qapı bloku qırıldı → atributları da sil (TDD Part 4 §6)
		if r.world.DoorAt(tx, ty) != nil && r.world.LayerTile(LayerFG, tx, ty) == BlockAir {
			r.world.SetDoorAttr(tx, ty, nil)
			r.dirty = true
		}
		r.dirty = true
		r.statDirty.Store(true)
		r.statRev.Store(r.world.Revision)
		bu := protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: layer, BlockID: BlockAir}.Encode()
		for _, s := range r.sessions {
			s.Send(bu)
		}

		// --- spawn the floating item ---
		if r.mgr.db.TileDropSelf(block) {
			r.spawnDrop(uint16(block) /* item id == block id */, 1,
				float64(tx)*TileSize+TileSize/2, float64(ty)*TileSize+TileSize/2-2)
		}
		r.log.Debug("block broken", "by", pl.name, "tx", tx, "ty", ty, "layer", layer)
	} else {
		// --- partial damage: broadcast crack state ---
		r.damage[key] = entry
		dmg := byte(entry.hits * 100 / hits)
		td := protocol.TileDamage{TileX: p.TileX, TileY: p.TileY, Layer: layer, Damage: dmg}.Encode()
		for _, s := range r.sessions {
			s.Send(td)
		}
	}
}

// ---------------------------------------------------------------------------
// Plants: əkmə, calaq, harvest (TDD Part 3 §3-§5)
// ---------------------------------------------------------------------------

// plantPacket builds the S2CPlantUpdate for a plant state.
func plantPacket(tx, ty int, p *Plant, now time.Time, flags byte) []byte {
	return protocol.PlantUpdate{
		TileX:      uint16(tx),
		TileY:      uint16(ty),
		ItemID:     p.Item,
		NowSec:     uint32(now.Unix()),
		HarvestSec: uint32(p.HarvestAt.Unix()),
		Flags:      flags,
	}.Encode()
}

// plantRemovedPacket builds the removal S2CPlantUpdate (ItemID = 0).
func plantRemovedPacket(tx, ty int, now time.Time, flags byte) []byte {
	return protocol.PlantUpdate{
		TileX:  uint16(tx),
		TileY:  uint16(ty),
		ItemID: 0,
		NowSec: uint32(now.Unix()),
		Flags:  flags,
	}.Encode()
}

// notify sends a toast notification to one session.
func notify(sess SessionRef, code byte) {
	if sess != nil {
		sess.Send(protocol.Notify{Code: code}.Encode())
	}
}

// plantOrSplice handles a seed placement (TDD Part 3 §3 + §4): boş xanaya
// əkmə, ya da üzərində toxum olan xanada CALAQ.
func (r *Room) plantOrSplice(sess SessionRef, pl *playerEnt, tx, ty int, seed uint16) {
	now := time.Now()

	// bu xanada artıq bitki var? → CALAQ YOXLAMASI (TDD §4)
	if existing := r.world.PlantAt(tx, ty); existing != nil {
		// tam böyümüş ağaca calaq olunmaz
		if existing.Grown(now) {
			notify(sess, protocol.NotifyAlreadyGrowing)
			r.mgr.placesRejected.Add(1)
			return
		}
		target := r.mgr.db.SpliceTarget(existing.Item, seed)
		if target == 0 {
			// birləşmirlər: ikinci toxum inventarda QALIR
			notify(sess, protocol.NotifySeedsDontMix)
			r.mgr.placesRejected.Add(1)
			return
		}
		// atomik çıxarış: toxum inventardan silinir
		if !pl.inv.RemoveItem(seed, 1) {
			return
		}
		pl.invDirty = true
		// mövcud toxum silinir, yerinə hədəf toxum əkilir (təzə taymerlə)
		grow := time.Duration(r.mgr.db.GrowSeconds(target)) * time.Second
		np := &Plant{Item: target, PlantedAt: now, HarvestAt: now.Add(grow)}
		r.world.SetPlant(tx, ty, np)
		r.dirty = true
		r.mgr.placesAccepted.Add(1)
		r.mgr.plantsSpliced.Add(1)

		pkt := plantPacket(tx, ty, np, now, protocol.PlantFlagSplice)
		for _, s := range r.sessions {
			s.Send(pkt)
		}
		notify(sess, protocol.NotifySpliced)
		r.sendInventory(sess, pl)
		r.log.Info("seeds spliced", "by", pl.name,
			"a", r.mgr.db.ItemName(existing.Item), "b", r.mgr.db.ItemName(seed),
			"target", r.mgr.db.ItemName(target), "tx", tx, "ty", ty)
		return
	}

	// --- yeni əkmə (TDD §3): fg boş, altında qatı blok, overlay boş ---
	if r.world.Tile(tx, ty) != BlockAir {
		notify(sess, protocol.NotifyNoGround)
		r.mgr.placesRejected.Add(1)
		return
	}
	if r.world.LayerTile(LayerOverlay, tx, ty) != BlockAir {
		notify(sess, protocol.NotifyNoGround)
		r.mgr.placesRejected.Add(1)
		return
	}
	if !r.world.SolidAt(tx, ty+1) {
		notify(sess, protocol.NotifyNoGround)
		r.mgr.placesRejected.Add(1)
		return
	}

	if !pl.inv.RemoveItem(seed, 1) {
		return
	}
	pl.invDirty = true
	grow := time.Duration(r.mgr.db.GrowSeconds(seed)) * time.Second
	np := &Plant{Item: seed, PlantedAt: now, HarvestAt: now.Add(grow)}
	r.world.SetPlant(tx, ty, np)
	r.dirty = true
	r.mgr.placesAccepted.Add(1)
	r.mgr.plantsPlanted.Add(1)

	pkt := plantPacket(tx, ty, np, now, 0)
	for _, s := range r.sessions {
		s.Send(pkt)
	}
	notify(sess, protocol.NotifyPlanted)
	r.sendInventory(sess, pl)
	r.log.Debug("seed planted", "by", pl.name, "seed", r.mgr.db.ItemName(seed), "tx", tx, "ty", ty)
}

// harvest breaks a plant (TDD Part 3 §5): tam böyüübüsə RNG drop-lar,
// böyüməmişsə toxum geri qaytarılır.
func (r *Room) harvest(sess SessionRef, pl *playerEnt, tx, ty int, plant *Plant) {
	now := time.Now()
	r.world.SetPlant(tx, ty, nil)
	r.dirty = true

	if !plant.Grown(now) {
		// böyüməmiş ağac: toxum geri düşür (cəza yoxdur)
		r.spawnDrop(plant.Item, 1,
			float64(tx)*TileSize+TileSize/2, float64(ty)*TileSize+TileSize/2-2)
		rm := plantRemovedPacket(tx, ty, now, 0)
		for _, s := range r.sessions {
			s.Send(rm)
		}
		return
	}

	// --- tam böyüb: RNG drop-ları (TDD §5, tamamilə server tərəfli) ---
	drops := rollHarvest(r.mgr.db, plant.Item, r.mgr.rng)
	for i := range drops {
		// kiçik yatay paylanma ki, drop-lar üst-üstə düşməsin
		offX := (i%2)*10 - 5
		offY := (i/2)*8 - 4
		r.spawnDrop(drops[i].item, drops[i].count,
			float64(tx)*TileSize+TileSize/2+float64(offX),
			float64(ty)*TileSize+TileSize/2+float64(offY)-4)
	}
	r.mgr.plantsHarvested.Add(1)

	rm := plantRemovedPacket(tx, ty, now, protocol.PlantFlagHarvest)
	for _, s := range r.sessions {
		s.Send(rm)
	}
	notify(sess, protocol.NotifyHarvested)
	r.log.Info("tree harvested", "by", pl.name, "seed", r.mgr.db.ItemName(plant.Item),
		"drops", len(drops), "tx", tx, "ty", ty)
}

// harvestDrop is one RNG-rolled drop of a harvest.
type harvestDrop struct {
	item  uint16
	count uint16
}

// rollHarvest — server tərəfli RNG (TDD §5):
//   - 1-4 blok (nadirlik artdıqca azalır),
//   - 35% ehtimal 1 toxum,
//   - gems şansı = 50% + rarity%, say rarity ilə artır.
//
// Klient nə şansı, nə nəticəni bilmir — yalnız düşən paketi görür.
func rollHarvest(db *ItemDB, seed uint16, rng *rand.Rand) []harvestDrop {
	def := db.Get(seed)
	if def == nil || def.Type != TypeSeed {
		return nil
	}
	var out []harvestDrop
	// --- blok drop sayı: rarity ilə tərs mütənasib ---
	maxBlocks := 4
	switch {
	case def.Rarity >= 75:
		maxBlocks = 1
	case def.Rarity >= 50:
		maxBlocks = 2
	case def.Rarity >= 25:
		maxBlocks = 3
	}
	if def.GrowsItem > 0 && db.Known(def.GrowsItem) {
		n := 1 + rng.Intn(maxBlocks)
		out = append(out, harvestDrop{item: def.GrowsItem, count: uint16(n)})
	}
	// --- toxum düşmə ehtimalı: 35% ---
	if rng.Float64() < 0.35 {
		out = append(out, harvestDrop{item: seed, count: 1})
	}
	// --- gems ---
	gemChance := 0.50 + float64(def.Rarity)*0.01
	if gemChance > 0.95 {
		gemChance = 0.95
	}
	if rng.Float64() < gemChance {
		n := 1 + rng.Intn(1+def.Rarity/12)
		out = append(out, harvestDrop{item: ItemGems, count: uint16(n)})
	}
	return out
}

// spawnDrop creates a floating item and broadcasts it.
func (r *Room) spawnDrop(item uint16, count uint16, x, y float64) {
	d := &dropEnt{
		id:        r.nextDropID,
		item:      item,
		count:     count,
		x:         x,
		y:         y,
		vx:        float64((int(r.nextDropID)%5)-2) * 20,
		vy:        -120,
		spawnedAt: time.Now(),
	}
	r.nextDropID++
	r.drops[d.id] = d
	r.mgr.dropsSpawned.Add(1)
	pkt := protocol.DropSpawn{DropID: d.id, ItemID: d.item, Count: byte(d.count),
		X: int16(math.Round(d.x)), Y: int16(math.Round(d.y))}.Encode()
	for _, s := range r.sessions {
		s.Send(pkt)
	}
	r.statDrops.Store(int32(len(r.drops)))
}

// place validates a placement: inventory ownership, reach (5×5), empty
// target tile, and that no player body stands inside the target cell.
func (r *Room) place(sess SessionRef, p protocol.Place) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	now := time.Now()
	// Part 5 (TDD §1): auto-farm izi (place-lər də sayılır)
	r.antibotOnPlace(sess, pl, int(p.TileX), int(p.TileY), now)
	if now.Sub(pl.lastPlace) < PunchCooldownNs {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	layer := p.Layer

	reject := func() {
		pl.lastPlace = now
		r.mgr.placesRejected.Add(1)
		sess.Send(protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: layer,
			BlockID: r.world.LayerTile(layer, tx, ty)}.Encode())
	}

	if !r.world.InBounds(tx, ty) || layer >= LayerCount {
		reject()
		return
	}
	// the item must exist in this player's inventory (server-side truth)
	if !r.mgr.db.Known(p.ItemID) || pl.inv.Count(p.ItemID) <= 0 {
		reject()
		return
	}

	// --- TOXUM: əkmə / calaq yolu (TDD Part 3 §3-§4) ---
	if r.mgr.db.IsSeed(p.ItemID) {
		if !inReach(pl.state.X, pl.state.Y, tx, ty) {
			reject()
			return
		}
		// TDD Part 4 §1: kilid sahəsinə əkmə icazəsi
		if !r.canBuild(pl, tx, ty) {
			pl.lastPlace = now
			r.mgr.placesRejected.Add(1)
			r.denyTile(sess, tx, ty)
			return
		}
		pl.lastPlace = now
		r.plantOrSplice(sess, pl, tx, ty, p.ItemID)
		return
	}

	// --- KİLİD: qoyma yolu (TDD Part 4 §1) ---
	if r.mgr.db.IsLock(p.ItemID) {
		if !inReach(pl.state.X, pl.state.Y, tx, ty) {
			reject()
			return
		}
		pl.lastPlace = now
		r.placeLock(sess, pl, p, tx, ty)
		return
	}

	if !r.mgr.db.IsPlaceable(p.ItemID, layer) {
		reject()
		return
	}
	// reach: same 5×5 rule as punching
	if !inReach(pl.state.X, pl.state.Y, tx, ty) {
		reject()
		return
	}
	// target tile must be free on that layer…
	if r.world.LayerTile(layer, tx, ty) != BlockAir {
		reject()
		return
	}
	// …and for solid foreground blocks also free of the overlay layer and
	// of every player body (no self-entombing, TDD §5)
	if layer == LayerFG {
		if r.world.LayerTile(LayerOverlay, tx, ty) != BlockAir {
			reject()
			return
		}
		if r.mgr.db.IsPlaceable(p.ItemID, LayerFG) && r.mgr.db.Get(p.ItemID).Solid && r.playerOverlapsTile(tx, ty) {
			reject()
			return
		}
	}

	// --- TDD Part 4 §1: O(1) icazə zənciri — kilid sahəsinə qoyma ---
	if !r.canBuild(pl, tx, ty) {
		pl.lastPlace = now
		r.mgr.placesRejected.Add(1)
		r.denyTile(sess, tx, ty)
		return
	}

	pl.lastPlace = now
	r.world.SetLayerTile(layer, tx, ty, byte(p.ItemID))
	// ATOMİK çıxarış — uğursuzsa blok da qoyulmur
	if !pl.inv.RemoveItem(p.ItemID, 1) {
		reject()
		return
	}
	// qapı bloku qoyuldu → sahibi ilə atribut qeydi yaranır (TDD Part 4 §6)
	if p.ItemID == BlockDoorItem {
		r.world.SetDoorAttr(tx, ty, &DoorAttr{OwnerID: pl.userID, OwnerName: pl.name})
	}
	pl.invDirty = true
	r.dirty = true
	r.statDirty.Store(true)
	r.mgr.placesAccepted.Add(1)

	bu := protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: layer, BlockID: byte(p.ItemID)}.Encode()
	for _, s := range r.sessions {
		s.Send(bu)
	}
	r.sendInventory(sess, pl)
	r.log.Debug("block placed", "by", pl.name, "item", r.mgr.db.ItemName(p.ItemID), "tx", tx, "ty", ty, "layer", layer)
}

// playerOverlapsTile reports whether any player body intersects the tile.
func (r *Room) playerOverlapsTile(tx, ty int) bool {
	x0 := float64(tx) * TileSize
	y0 := float64(ty) * TileSize
	x1 := x0 + TileSize
	y1 := y0 + TileSize
	for _, pl := range r.players {
		const hw, hh = PlayerW / 2, PlayerH / 2
		if pl.state.X+hw > x0 && pl.state.X-hw < x1 && pl.state.Y+hh > y0 && pl.state.Y-hh < y1 {
			return true
		}
	}
	return false
}

// dropItem throws items out of the inventory onto the ground.
func (r *Room) dropItem(sess SessionRef, d protocol.DropItem) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	if d.Count < 1 {
		d.Count = 1
	}
	have := pl.inv.Count(d.ItemID)
	if have < uint16(d.Count) {
		return
	}
	toss := uint16(d.Count)
	if toss > 20 {
		toss = 20
	}
	if !pl.inv.RemoveItem(d.ItemID, toss) { // atomik
		return
	}
	pl.invDirty = true

	facing := 1.0
	if !pl.state.FacingRight {
		facing = -1.0
	}
	r.spawnDrop(d.ItemID, toss, pl.state.X+facing*14, pl.state.Y-6)
	r.sendInventory(sess, pl)
	// Part 5 (TDD §4): "kim yerə nə atdı" audit qeydi
	r.auditFor(sess, "drop", "", int(d.ItemID), int(toss), "")
}

// ---------------------------------------------------------------- snapshots

// sendSnapshots broadcasts the authoritative state to every session.
// Entities include both players and floating items (drop flag in state).
func (r *Room) sendSnapshots() {
	if len(r.sessions) == 0 {
		return
	}
	// build the entity list once per tick
	ents := make([]protocol.Entity, 0, len(r.players)+len(r.drops))
	for id, pl := range r.players {
		st := byte(0)
		if pl.state.FacingRight {
			st |= protocol.StateFacingRight
		}
		if pl.state.OnGround {
			st |= protocol.StateOnGround
		}
		if pl.state.Moving() {
			st |= protocol.StateMoving
		}
		ents = append(ents, protocol.Entity{
			ID:    id,
			X:     int16(math.Round(pl.state.X)),
			Y:     int16(math.Round(pl.state.Y)),
			State: st,
			Extra: pl.role, // Part 5: oyunçu entity-sində RBAC rolu (badge renderi)
		})
	}
	for id, d := range r.drops {
		// v3: item DropSpawn paketindən gəlir; snapshot yalnız mövqe daşıyır
		ents = append(ents, protocol.Entity{
			ID:    id,
			X:     int16(math.Round(d.x)),
			Y:     int16(math.Round(d.y)),
			State: protocol.StateDrop,
		})
	}

	radiusSq := r.mgr.opts.AOIRadius * r.mgr.opts.AOIRadius
	for id, sess := range r.sessions {
		pl := r.players[id]
		if pl == nil {
			continue
		}
		snap := protocol.Snapshot{
			ServerTick:   r.tick,
			LastInputSeq: pl.lastSeq,
			AckX:         int16(math.Round(pl.state.X)),
			AckY:         int16(math.Round(pl.state.Y)),
			AckVX:        int16(math.Round(pl.state.VX)),
			AckVY:        int16(math.Round(pl.state.VY)),
			Entities:     ents[:0],
		}
		// interest management: only nearby entities, nearest 60 max
		viewerRole := byte(0)
		if pl != nil {
			viewerRole = pl.role
		}
		for i := range ents {
			e := &ents[i]
			if e.ID == id && e.State&protocol.StateDrop == 0 {
				continue // skip self (but drops with own id-range still pass)
			}
			// Part 5: görünməz moderator adi oyunçular üçün yoxdur
			if e.State&protocol.StateDrop == 0 && viewerRole < protocol.RoleModerator {
				if other, ok := r.players[e.ID]; ok && other.invisible {
					continue
				}
			}
			dx := float64(e.X) - pl.state.X
			dy := float64(e.Y) - pl.state.Y
			if dx*dx+dy*dy > radiusSq {
				continue
			}
			snap.Entities = append(snap.Entities, *e)
		}
		if len(snap.Entities) > protocol.MaxEntitiesPerSnapshot {
			sort.Slice(snap.Entities, func(a, b int) bool {
				ea, eb := &snap.Entities[a], &snap.Entities[b]
				da := (float64(ea.X)-pl.state.X)*(float64(ea.X)-pl.state.X) + (float64(ea.Y)-pl.state.Y)*(float64(ea.Y)-pl.state.Y)
				db := (float64(eb.X)-pl.state.X)*(float64(eb.X)-pl.state.X) + (float64(eb.Y)-pl.state.Y)*(float64(eb.Y)-pl.state.Y)
				return da < db
			})
			snap.Entities = snap.Entities[:protocol.MaxEntitiesPerSnapshot]
		}
		sess.Send(snap.Encode())
	}
}

// ---------------------------------------------------------------- inventory

// sendInventory pushes the player's full inventory state to the client.
func (r *Room) sendInventory(sess SessionRef, pl *playerEnt) {
	if pl.inv == nil {
		pl.inv = NewInventory(r.mgr.db.MaxSlots())
	}
	inv := protocol.Inventory{SlotCount: byte(pl.inv.Capacity())}
	for _, s := range pl.inv.Slots() {
		inv.Slots = append(inv.Slots, protocol.InventorySlot{ItemID: s.Item, Count: s.Count})
	}
	sess.Send(inv.Encode())
}

// maybeSaveInventories flushes dirty inventories every few seconds.
func (r *Room) maybeSaveInventories() {
	if time.Since(r.lastInvSave) < invSaveInterval {
		return
	}
	r.lastInvSave = time.Now()
	for id, pl := range r.players {
		if pl.invDirty {
			r.saveInventory(pl, id)
		}
	}
}

func (r *Room) saveAllInventories() {
	for id, pl := range r.players {
		if pl.invDirty {
			r.saveInventory(pl, id)
		}
	}
}

func (r *Room) saveInventory(pl *playerEnt, sessionID uint32) {
	if !pl.invDirty || r.mgr.inv == nil {
		return
	}
	sess := r.sessions[sessionID]
	if sess == nil {
		return
	}
	raw, err := pl.inv.EncodeJSON()
	if err != nil {
		r.log.Warn("inventory encode failed", "err", err)
		return
	}
	uid := sess.UserID()
	mgr := r.mgr
	log := r.log
	mgr.wg.Add(1)
	go func() {
		defer mgr.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := mgr.inv.SaveInventory(ctx, uid, raw); err != nil {
			log.Warn("inventory save failed", "err", err, "uid", uid)
			return
		}
	}()
	pl.invDirty = false
}

// ---------------------------------------------------------------- damage

// decayDamage forgets stale block damage so half-punched blocks regenerate
// (TDD: 5 saniyə sonra 100% bərpa) and broadcasts the reset to everyone.
func (r *Room) decayDamage() {
	if len(r.damage) == 0 {
		return
	}
	now := time.Now()
	for k, e := range r.damage {
		if now.Sub(e.lastHit) > DamageReset {
			layer := byte(k >> 28)
			rest := k & 0x0FFFFFFF
			tx := rest & 0x3FF
			ty := rest >> 10
			td := protocol.TileDamage{TileX: uint16(tx), TileY: uint16(ty), Layer: layer, Damage: 0}.Encode()
			for _, s := range r.sessions {
				s.Send(td)
			}
			delete(r.damage, k)
		}
	}
}

// ---------------------------------------------------------------- save/unload

// maybeSave persists the world asynchronously when it is dirty and the save
// interval elapsed (or force=true for shutdown/unload).
func (r *Room) maybeSave(force bool) {
	if !r.dirty {
		return
	}
	if !force && time.Since(r.lastSaveAt) < r.mgr.opts.SaveInterval {
		return
	}
	r.dirty = false
	r.statDirty.Store(false)
	r.lastSaveAt = time.Now()

	// private snapshot of the grid — the actor keeps simulating while the
	// save runs in the background (async save, game never blocks)
	tiles := make([][]byte, LayerCount)
	for l := 0; l < LayerCount; l++ {
		tiles[l] = make([]byte, len(r.world.Layers[l]))
		copy(tiles[l], r.world.Layers[l])
	}
	rev := r.world.Revision + 1
	r.world.Revision = rev
	r.statRev.Store(rev)
	name := r.name
	wW, wH := r.world.W, r.world.H
	log := r.log

	r.mgr.wg.Add(1)
	go func() {
		defer r.mgr.wg.Done()
		start := time.Now()
		world := &World{Name: name, W: wW, H: wH, Layers: tiles}
		blob, err := world.EncodeBlob()
		if err != nil {
			log.Error("world save encode failed", "err", err)
			return
		}
		raw := 5 + LayerCount*len(tiles[LayerFG])
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = r.mgr.store.SaveWorld(ctx, store.WorldRecord{Name: name, Data: blob, Revision: rev, UpdatedAt: time.Now()})
		ms := time.Since(start).Milliseconds()
		if err != nil {
			log.Error("world save failed", "err", err, "ms", ms)
			r.dirty = true
			r.statDirty.Store(true)
			return
		}
		r.mgr.savesTotal.Add(1)
		r.mgr.lastSaveMs.Store(ms)
		r.mgr.lastSaveRaw.Store(int64(raw))
		r.mgr.lastSaveBlob.Store(int64(len(blob)))
		r.mgr.lastSaveAtUnix.Store(time.Now().Unix())
		r.statLastSave.Store(time.Now().Unix())
		log.Info("world saved", "revision", rev, "raw_bytes", raw,
			"blob_bytes", len(blob), "ratio", fmtRatio(raw, len(blob)), "ms", ms)
	}()
}

// forceSave persists the world now (used by the admin flush endpoint).
func (r *Room) forceSave() {
	r.lastSaveAt = time.Time{}
	r.maybeSave(false)
}

func (r *Room) maybeUnload() bool {
	if len(r.sessions) > 0 {
		r.emptySince = time.Time{}
		return false
	}
	if r.emptySince.IsZero() {
		r.emptySince = time.Now()
		return false
	}
	if time.Since(r.emptySince) < r.mgr.opts.UnloadAfter {
		return false
	}
	r.maybeSave(true)
	r.stoppedFlag.Store(true)
	r.log.Info("world empty, unloaded", "revision", r.world.Revision)
	return true
}

func (r *Room) info() RoomInfo {
	return RoomInfo{
		Name:      r.name,
		Players:   int(r.statPlayers.Load()),
		Drops:     int(r.statDrops.Load()),
		Revision:  r.statRev.Load(),
		Dirty:     r.statDirty.Load(),
		Tick:      r.statTick.Load(),
		LastSave:  formatUnix(r.statLastSave.Load()),
		WorldSize: itoa(r.world.W) + "x" + itoa(r.world.H),
	}
}

func formatUnix(u int64) string {
	if u == 0 {
		return "-"
	}
	return time.Unix(u, 0).Format("15:04:05")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func fmtRatio(raw, blob int) string {
	if raw <= 0 {
		return "-"
	}
	return itoa(int(float64(blob)/float64(raw)*100)) + "%"
}
