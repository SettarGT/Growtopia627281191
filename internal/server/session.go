package server

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/settargt/gtcore/internal/game"
	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/ratelimit"
)

// Session is one authenticated client connection, transport-agnostic:
// WebSocket (browser test client) and UDP (native clients / bots) both
// produce the same Session and the same binary packets.
type Session struct {
	id       uint32
	userID   int64
	username string
	hwid     string
	token    string
	kind     string // "ws" | "udp"
	addr     string
	role     byte // Part 5: RBAC (auth nəticəsindən)

	authed        atomic.Bool
	loginInFlight atomic.Bool
	closed        atomic.Bool
	closeOnce     sync.Once

	// room — hazırkı otaq (dünya keçidində dəyişir, atomik oxu/yaz;
	// TDD Part 4 §6 World Router)
	room atomic.Pointer[game.Room]

	out    chan []byte
	done   chan struct{}
	bucket *ratelimit.Bucket
	srv    *Server

	// per-session counters (atomic)
	packetsIn  atomic.Uint64
	bytesIn    atomic.Uint64
	packetsOut atomic.Uint64
	bytesOut   atomic.Uint64
	drops      atomic.Uint64
	lastSeen   atomic.Int64 // unix nanos
	loginAt    time.Time
}

// ID implements game.SessionRef.
func (s *Session) ID() uint32 { return s.id }

// SetRoom implements game.SessionRef (world switch rebind).
func (s *Session) SetRoom(r *game.Room) { s.room.Store(r) }

// Room returns the current room (nil before join).
func (s *Session) Room() *game.Room { return s.room.Load() }

// Username implements game.SessionRef.
func (s *Session) Username() string { return s.username }

// Role implements game.SessionRef (Part 5 RBAC).
func (s *Session) Role() byte { return s.role }

// HWID implements game.SessionRef (Part 5: ban/audit üçün).
func (s *Session) HWID() string { return s.hwid }

// RemoteIP — audit log üçün IP hissəsi.
func (s *Session) RemoteIP() string { return IPOf(s.addr) }

// UserID implements game.SessionRef.
func (s *Session) UserID() int64 { return s.userID }

// Token implements game.SessionRef.
func (s *Session) Token() string { return s.token }

// Kind implements game.SessionRef.
func (s *Session) Kind() string { return s.kind }

// Send enqueues a packet for the outbound writer (non-blocking).
// A full queue means the client cannot keep up with its own snapshots —
// we drop rather than block the simulation actor. The done channel (never
// the out channel) signals shutdown, so concurrent Send calls can never
// panic on a closed channel.
func (s *Session) Send(b []byte) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	select {
	case s.out <- b:
		return true
	case <-s.done:
		return false
	default:
		s.drops.Add(1)
		return false
	}
}

// Kick implements game.SessionRef: deliver the reason, then disconnect.
func (s *Session) Kick(code byte, msg string) {
	s.Send(protocol.Kick{Code: code, Msg: msg}.Encode())
	time.AfterFunc(250*time.Millisecond, s.Close)
}

// Close tears the session down exactly once: stops the outbound pump,
// unregisters from the server and leaves the world.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.done)
		s.srv.removeSession(s)
	})
}

// Touch records packet activity (idle timeout bookkeeping).
func (s *Session) Touch() { s.lastSeen.Store(time.Now().UnixNano()) }

// SessionView is a JSON-friendly snapshot for /status.json.
type SessionView struct {
	ID         uint32 `json:"id"`
	Username   string `json:"username"`
	Transport  string `json:"transport"`
	Addr       string `json:"addr"`
	HWID       string `json:"hwid"`
	PacketsIn  uint64 `json:"packets_in"`
	PacketsOut uint64 `json:"packets_out"`
	BytesIn    uint64 `json:"bytes_in"`
	BytesOut   uint64 `json:"bytes_out"`
	Drops      uint64 `json:"drops"`
	PingMs     int64  `json:"-"`
	Since      string `json:"since"`
}
