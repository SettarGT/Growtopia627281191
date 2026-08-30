package server

import (
	"sync"
	"sync/atomic"
	"time"
)

// stats holds global server counters. Cumulative counters are atomic;
// derived per-second rates are sampled by backgroundLoop once a second.
type stats struct {
	// cumulative
	packetsIn     atomic.Uint64
	packetsOut    atomic.Uint64
	bytesIn       atomic.Uint64
	bytesOut      atomic.Uint64
	loginsOK      atomic.Uint64
	loginsFail    atomic.Uint64
	kicksRate     atomic.Uint64
	kicksProtocol atomic.Uint64
	kicksOther    atomic.Uint64
	malformed     atomic.Uint64
	spoofed       atomic.Uint64
	dropped       atomic.Uint64

	// sampled rates (published as atomics)
	lastPpsIn  atomic.Int64
	lastPpsOut atomic.Int64
	lastKBsIn  atomic.Int64
	lastKBsOut atomic.Int64

	mu      sync.Mutex
	history []rateSample // last 120 seconds, for the status sparkline

	sampleMu   sync.Mutex
	lastTotals totalsSnapshot
}

type totalsSnapshot struct {
	t          time.Time
	packetsIn  uint64
	packetsOut uint64
	bytesIn    uint64
	bytesOut   uint64
}

type rateSample struct {
	T        time.Time `json:"t"`
	PpsIn    int64     `json:"ppsin"`
	PpsOut   int64     `json:"ppsout"`
	KBsIn    float64   `json:"kbsin"`
	KBsOut   float64   `json:"kbsout"`
	Sessions int       `json:"sessions"`
}

func (st *stats) sample(sessions int) {
	now := time.Now()

	st.sampleMu.Lock()
	prev := st.lastTotals
	secs := now.Sub(prev.t).Seconds()
	if secs < 0.5 {
		st.sampleMu.Unlock()
		return
	}
	cur := totalsSnapshot{
		t:          now,
		packetsIn:  st.packetsIn.Load(),
		packetsOut: st.packetsOut.Load(),
		bytesIn:    st.bytesIn.Load(),
		bytesOut:   st.bytesOut.Load(),
	}
	st.lastTotals = cur
	st.sampleMu.Unlock()

	s := rateSample{
		T:        now,
		PpsIn:    int64(float64(cur.packetsIn-prev.packetsIn) / secs),
		PpsOut:   int64(float64(cur.packetsOut-prev.packetsOut) / secs),
		KBsIn:    float64(cur.bytesIn-prev.bytesIn) / secs / 1024,
		KBsOut:   float64(cur.bytesOut-prev.bytesOut) / secs / 1024,
		Sessions: sessions,
	}
	st.lastPpsIn.Store(s.PpsIn)
	st.lastPpsOut.Store(s.PpsOut)
	st.lastKBsIn.Store(int64(s.KBsIn))
	st.lastKBsOut.Store(int64(s.KBsOut))

	st.mu.Lock()
	st.history = append(st.history, s)
	if len(st.history) > 120 {
		st.history = st.history[len(st.history)-120:]
	}
	st.mu.Unlock()
}

func (st *stats) historyCopy() []rateSample {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]rateSample, len(st.history))
	copy(out, st.history)
	return out
}

// StatusJSON is the payload of GET /status.json.
type StatusJSON struct {
	Uptime         string            `json:"uptime"`
	Sessions       int               `json:"sessions"`
	OnlinePresence int               `json:"online_presence"`
	Storage        string            `json:"storage"`
	PpsIn          int64             `json:"ppsin"`
	PpsOut         int64             `json:"ppsout"`
	KBsIn          float64           `json:"kbsin"`
	KBsOut         float64           `json:"kbsout"`
	PacketsIn      uint64            `json:"packets_in_total"`
	PacketsOut     uint64            `json:"packets_out_total"`
	LoginsOK       uint64            `json:"logins_ok"`
	LoginsFail     uint64            `json:"logins_fail"`
	Kicks          map[string]uint64 `json:"kicks"`
	Malformed      uint64            `json:"malformed_packets"`
	Spoofed        uint64            `json:"spoofed_packets"`
	DroppedUDP     uint64            `json:"dropped_udp"`
	Worlds         []worldInfo       `json:"worlds"`
	Saves          saveInfo          `json:"saves"`
	Drops          dropInfo          `json:"drops"`
	Plants         plantInfo         `json:"plants"`
	Part4          part4Info         `json:"part4"`
	Part5          part5Info         `json:"part5"`
	SessionList    []SessionView     `json:"session_list"`
	RecentLogs     []string          `json:"recent_logs"`
	Runtime        runtimeInfo       `json:"runtime"`
	History        []rateSample      `json:"history"`
}

type worldInfo struct {
	Name      string `json:"name"`
	Players   int    `json:"players"`
	Drops     int    `json:"drops"`
	Revision  int64  `json:"revision"`
	Dirty     bool   `json:"dirty"`
	Tick      uint32 `json:"tick"`
	LastSave  string `json:"last_save"`
	WorldSize string `json:"world_size"`
}

type dropInfo struct {
	Spawned         int64 `json:"spawned"`
	Picked          int64 `json:"picked"`
	PlacesOK        int64 `json:"places_ok"`
	PlacesRejected  int64 `json:"places_rejected"`
	PunchesRejected int64 `json:"punches_rejected"`
}

type plantInfo struct {
	Planted   int64 `json:"planted"`
	Spliced   int64 `json:"spliced"`
	Harvested int64 `json:"harvested"`
}

type part5Info struct {
	Maintenance  bool        `json:"maintenance"`
	Captchas     int64       `json:"captchas_issued"`
	BotSuspects  int64       `json:"bot_suspects"`
	WealthAlerts int64       `json:"wealth_alerts"`
	Mutes        int64       `json:"mutes"`
	IPBansTotal  int64       `json:"ip_bans_total"`
	IPBansActive int         `json:"ip_bans_active"`
	ClientHash   string      `json:"client_hash_enabled"`
	RecentAudit  []auditView `json:"recent_audit"`
}

type auditView struct {
	TS      string `json:"ts"`
	Event   string `json:"event"`
	Actor   string `json:"actor"`
	Target  string `json:"target"`
	ItemID  int    `json:"item_id"`
	Count   int    `json:"count"`
	IP      string `json:"ip"`
	HWID    string `json:"hwid"`
	Details string `json:"details"`
}

type part4Info struct {
	LocksPlaced   int64 `json:"locks_placed"`
	LocksBroken   int64 `json:"locks_broken"`
	TradesDone    int64 `json:"trades_done"`
	TradesFailed  int64 `json:"trades_failed"`
	Chats         int64 `json:"chats"`
	Broadcasts    int64 `json:"broadcasts"`
	WorldSwitches int64 `json:"world_switches"`
}

type saveInfo struct {
	Total     int64 `json:"total"`
	LastMs    int64 `json:"last_ms"`
	RawBytes  int64 `json:"raw_bytes"`
	BlobBytes int64 `json:"blob_bytes"`
}

type runtimeInfo struct {
	GoVersion  string `json:"go_version"`
	Goroutines int    `json:"goroutines"`
	HeapMB     uint64 `json:"heap_mb"`
	NumCPU     int    `json:"num_cpu"`
}
