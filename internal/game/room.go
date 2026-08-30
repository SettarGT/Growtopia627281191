package game

import (
	"context"
	"log/slog"
	"math"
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
	Username() string
	Token() string
	Send(b []byte) bool // non-blocking enqueue to the outbound queue
	Kick(code byte, msg string)
	Kind() string // "ws" or "udp"
}

// Options configures the world simulation.
type Options struct {
	SimRate       int
	SnapshotEvery int
	SaveInterval  time.Duration
	UnloadAfter   time.Duration
	AOIRadius     float64 // pixels
}

// Manager owns all loaded worlds. Each world runs in its own goroutine
// (actor model): all world state is owned by exactly one goroutine, so
// there are no locks on the hot path and multiple worlds scale across
// CPU cores naturally.
type Manager struct {
	opts  Options
	store store.Worlds
	log   *slog.Logger

	mu    sync.RWMutex
	rooms map[string]*Room
	wg    sync.WaitGroup

	// observability (atomics, safe from any goroutine)
	savesTotal     atomic.Int64
	lastSaveMs     atomic.Int64
	lastSaveRaw    atomic.Int64
	lastSaveBlob   atomic.Int64
	lastSaveAtUnix atomic.Int64
}

// NewManager creates the world manager.
func NewManager(st store.Worlds, log *slog.Logger, opts Options) *Manager {
	if opts.SimRate <= 0 {
		opts.SimRate = 30
	}
	if opts.SnapshotEvery <= 0 {
		opts.SnapshotEvery = 1
	}
	if opts.AOIRadius <= 0 {
		opts.AOIRadius = 48 * TileSize
	}
	return &Manager{opts: opts, store: st, log: log, rooms: map[string]*Room{}}
}

// RoomInfo is a point-in-time copy of room status for observability.
type RoomInfo struct {
	Name      string `json:"name"`
	Players   int    `json:"players"`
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

// Join loads (or creates) a world and enqueues a join for the session.
func (m *Manager) Join(worldName string, sess SessionRef) (*Room, error) {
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
				"tiles", world.W*world.H)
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

// Flush asks every loaded room to persist immediately (async, non-blocking
// for players). Used by the admin "save now" endpoint.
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
		return NewDefaultWorld(name), nil
	}
	world, err := DecodeBlob(name, rec.Data)
	if err != nil {
		m.log.Error("world blob corrupt, regenerating", "world", name, "err", err)
		return NewDefaultWorld(name), nil
	}
	world.Revision = rec.Revision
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
	evFlush
	evStop
)

type event struct {
	kind  evKind
	sess  SessionRef
	input protocol.Input
	punch protocol.Punch
}

type playerEnt struct {
	name      string
	state     PlayerState
	queue     []protocol.Input // pending inputs to simulate
	lastMask  byte
	lastSeq   uint32
	lastPunch time.Time
}

type dmgEntry struct {
	hits int
	last time.Time
}

// Room is one loaded world actor. All fields below `mu` are owned by the
// actor goroutine — no locks needed on the simulation path.
type Room struct {
	name  string
	world *World
	mgr   *Manager
	log   *slog.Logger

	sessions map[uint32]SessionRef
	players  map[uint32]*playerEnt
	damage   map[int]dmgEntry

	dirty       bool
	lastSaveAt  time.Time
	emptySince  time.Time
	tick        uint32
	simDT       float64
	events      chan event
	stoppedFlag atomic.Bool

	// status atomics (read by /status.json handler)
	statPlayers  atomic.Int32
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
		name:      world.Name,
		world:     world,
		mgr:       m,
		log:       m.log.With("world", world.Name),
		sessions:  map[uint32]SessionRef{},
		players:   map[uint32]*playerEnt{},
		damage:    map[int]dmgEntry{},
		lastSaveAt: time.Now(),
		simDT:     1.0 / float64(m.opts.SimRate),
		events:    make(chan event, 1024),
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
			if r.tick%uint32(r.mgr.opts.SnapshotEvery) == 0 {
				r.sendSnapshots()
			}
			r.decayDamage()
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
		r.join(ev.sess)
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
	case evFlush:
		r.forceSave()
		return false
	case evStop:
		r.maybeSave(true)
		r.stoppedFlag.Store(true)
		r.log.Info("world unloaded", "players", len(r.players), "revision", r.world.Revision)
		return true
	}
	return false
}

func (r *Room) join(sess SessionRef) {
	id := sess.ID()
	if _, exists := r.sessions[id]; exists {
		return
	}

	// spawn near the middle of the map with a small deterministic offset
	col := r.world.W/2 + int(id)%15 - 7
	if col < 1 {
		col = 1
	}
	if col > r.world.W-2 {
		col = r.world.W - 2
	}
	pl := &playerEnt{
		name: sess.Username(),
		state: PlayerState{
			X:           float64(col)*TileSize + TileSize/2,
			Y:           r.world.SurfaceY(col),
			FacingRight: true,
		},
	}
	r.sessions[id] = sess
	r.players[id] = pl
	r.emptySince = time.Time{}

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
	}
	sess.Send(ok.Encode())
	if wd, err := r.world.WorldDataPacket(); err == nil {
		sess.Send(wd.Encode())
	} else {
		r.log.Error("world blob encode failed", "err", err)
	}

	r.log.Info("player joined", "user", pl.name, "entity", id, "transport", sess.Kind(),
		"players", len(r.players))
}

func (r *Room) remove(id uint32) {
	if _, ok := r.sessions[id]; ok {
		delete(r.sessions, id)
	}
	if pl, ok := r.players[id]; ok {
		delete(r.players, id)
		r.log.Info("player left", "user", pl.name, "entity", id, "players", len(r.players))
	}
	r.statPlayers.Store(int32(len(r.players)))
	if len(r.sessions) == 0 {
		r.emptySince = time.Now()
	}
}

// simulate advances every player by one fixed tick using only input intent.
func (r *Room) simulate() {
	for _, pl := range r.players {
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
	}
}

// sendSnapshots broadcasts the authoritative state to every session.
func (r *Room) sendSnapshots() {
	if len(r.sessions) == 0 {
		return
	}
	// build the entity list once per tick
	ents := make([]protocol.Entity, 0, len(r.players))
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
		for i := range ents {
			e := &ents[i]
			if e.ID == id {
				continue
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

// punch validates a block punch: cooldown, reach, breakability, damage.
// Everything is computed from the server-owned player position — a hacked
// client cannot punch blocks it is not standing next to.
func (r *Room) punch(sess SessionRef, p protocol.Punch) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	now := time.Now()
	if now.Sub(pl.lastPunch) < PunchCooldownNs {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	if !r.world.InBounds(tx, ty) {
		return
	}
	block := r.world.Tile(tx, ty)

	// reach check: player center to tile center
	px, py := pl.state.X, pl.state.Y
	cx := float64(tx)*TileSize + TileSize/2
	cy := float64(ty)*TileSize + TileSize/2
	reach := 4.5 * TileSize
	dist := math.Sqrt((px-cx)*(px-cx) + (py-cy)*(py-cy))

	if dist > reach || !Breakable(block) {
		// rejected: tell the puncher the tile is unchanged so its
		// prediction rolls back (the block "reappears")
		pl.lastPunch = now
		sess.Send(protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, BlockID: block}.Encode())
		return
	}

	pl.lastPunch = now
	key := ty*r.world.W + tx
	entry := r.damage[key]
	if now.Sub(entry.last) > DamageDecay {
		entry = dmgEntry{}
	}
	entry.hits++
	entry.last = now

	if entry.hits >= PunchesToBreak {
		delete(r.damage, key)
		r.world.SetTile(tx, ty, BlockAir)
		r.dirty = true
		r.statDirty.Store(true)
		r.statRev.Store(r.world.Revision)
		// broadcast the confirmed break to everyone in the world
		bu := protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, BlockID: BlockAir}.Encode()
		for _, s := range r.sessions {
			s.Send(bu)
		}
		r.log.Debug("block broken", "by", pl.name, "tile", key)
	} else {
		r.damage[key] = entry
	}
}

// decayDamage forgets stale block damage so half-punched blocks regenerate.
func (r *Room) decayDamage() {
	if len(r.damage) == 0 {
		return
	}
	now := time.Now()
	for k, e := range r.damage {
		if now.Sub(e.last) > DamageDecay {
			delete(r.damage, k)
		}
	}
}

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
	tiles := tilesCopy(r.world)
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
		world := &World{Name: name, W: wW, H: wH, Tiles: tiles}
		blob, err := world.EncodeBlob()
		if err != nil {
			log.Error("world save encode failed", "err", err)
			return
		}
		raw := 4 + len(tiles)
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

func tilesCopy(w *World) []byte {
	out := make([]byte, len(w.Tiles))
	copy(out, w.Tiles)
	return out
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
		Revision:  r.statRev.Load(),
		Dirty:     r.statDirty.Load(),
		Tick:      r.statTick.Load(),
		LastSave:  formatUnix(r.statLastSave.Load()),
		WorldSize: itoa(r.world.W) + "x" + itoa(r.world.H),
	}
}

func encodeTiles(name string, tiles []byte, w, h int) (blob []byte, raw int, err error) {
	world := &World{Name: name, W: w, H: h, Tiles: tiles}
	blob, err = world.EncodeBlob()
	return blob, 4 + len(tiles), err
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
