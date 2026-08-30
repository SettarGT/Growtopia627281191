package server

// IPGuard (TDD Part 5 §1) — şəbəkə səviyyəli qoruma:
//   · eyni IP-dən maksimum N paralel hesab (multi-boxing limiti, standart 3)
//   · saniyədə 30-dan çox ACTION paketi (INPUT/PING istisna — 30Hz sim
//     dizaynına görə) → IP 1 saatlıq bloklanır, bütün sessiyaları atılır
//
// Thread-safe: bütün metodlar mutex altındadır.

import (
	"net"
	"sync"
	"time"
)

// IPGuard tracks per-IP session counts, action-packet rates and bans.
type IPGuard struct {
	mu        sync.Mutex
	sessions  map[string]int             // ip -> live session count
	windows   map[string][]time.Time     // ip -> recent action packet times
	bans      map[string]time.Time       // ip -> banned until
	maxSess   int                        // multi-boxing limiti
	actionPPS float64                    // action packet limiti (saniyə)
	banDur    time.Duration              // blok müddəti
	onBan     func(ip string, count int) // ban baş verəndə (log/kick hook)
	totalBans int
}

// NewIPGuard creates the guard with the given limits.
func NewIPGuard(maxSessions int, actionPPS float64, banDur time.Duration) *IPGuard {
	if maxSessions <= 0 {
		maxSessions = 3
	}
	if actionPPS <= 0 {
		actionPPS = 30
	}
	if banDur <= 0 {
		banDur = time.Hour
	}
	return &IPGuard{
		sessions:  map[string]int{},
		windows:   map[string][]time.Time{},
		bans:      map[string]time.Time{},
		maxSess:   maxSessions,
		actionPPS: actionPPS,
		banDur:    banDur,
	}
}

// IPOf extracts the host part of an addr ("ip:port" → "ip").
func IPOf(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}

// Banned — IP bloklanıbsa bitmə vaxtını qaytarır.
func (g *IPGuard) Banned(ip string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.bans[ip]
	if !ok {
		return time.Time{}, false
	}
	if !until.After(time.Now()) {
		delete(g.bans, ip)
		return time.Time{}, false
	}
	return until, true
}

// Join — yeni sessiya: limit aşılırsa false (login rədd edilməlidir).
func (g *IPGuard) Join(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until, ok := g.bans[ip]; ok && until.After(time.Now()) {
		return false
	}
	// limit aşılırsa sayğacı ARTIRMIRIQ — rədd edilən login slot oğurlamamalıdır
	if g.sessions[ip]+1 > g.maxSess {
		return false
	}
	g.sessions[ip]++
	return true
}

// Leave — sessiya qapandı.
func (g *IPGuard) Leave(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions[ip] > 0 {
		g.sessions[ip]--
	}
	if g.sessions[ip] == 0 {
		delete(g.sessions, ip)
		delete(g.windows, ip)
	}
}

// AllowAction — bir ACTION paketi (punch/place/chat/trade/...): limiti
// pozarsa IP-ni banlayır və false qaytarır (çağırıcı bütün sessiyaları
// atmalıdır). INPUT (0x02) və PING (0x03) sayılmır — simulyasiya 30Hz-dir.
func (g *IPGuard) AllowAction(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until, ok := g.bans[ip]; ok && until.After(time.Now()) {
		return false
	}
	now := time.Now()
	// 1 saniyəlik sürüşən pəncərə
	times := g.windows[ip]
	keep := times[:0]
	for _, t := range times {
		if now.Sub(t) < time.Second {
			keep = append(keep, t)
		}
	}
	keep = append(keep, now)
	g.windows[ip] = keep
	if float64(len(keep)) > g.actionPPS {
		g.bans[ip] = now.Add(g.banDur)
		g.totalBans++
		count := g.sessions[ip]
		if g.onBan != nil {
			go g.onBan(ip, count)
		}
		return false
	}
	return true
}

// OnBan registers the ban hook (kick all sessions of that IP).
func (g *IPGuard) OnBan(fn func(ip string, sessCount int)) {
	g.mu.Lock()
	g.onBan = fn
	g.mu.Unlock()
}

// BanCount — ümumi IP ban sayı (statistika).
func (g *IPGuard) BanCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.totalBans
}

// ActiveBans — hazırda aktiv IP ban sayı.
func (g *IPGuard) ActiveBans() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	now := time.Now()
	for _, until := range g.bans {
		if until.After(now) {
			n++
		}
	}
	return n
}
