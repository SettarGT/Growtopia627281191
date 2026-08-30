// Package server wires together transports (UDP game protocol + WebSocket
// gateway for the browser test client), authentication, the world actor
// manager and the HTTP control plane (status page, admin API).
//
// Threading model:
//   - 1 goroutine per UDP packet reader loop (all datagrams)
//   - 1 goroutine per WebSocket read pump
//   - 1 goroutine per session outbound pump
//   - 1 goroutine per world actor (owns world state exclusively)
//   - bounded worker pool for Argon2 password verification
//
// Nothing on the hot path takes a global lock: packets flow from the
// reader goroutines straight into per-room event channels.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/settargt/gtcore/internal/auth"
	"github.com/settargt/gtcore/internal/config"
	"github.com/settargt/gtcore/internal/game"
	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/ratelimit"
	"github.com/settargt/gtcore/internal/store"
	"github.com/settargt/gtcore/webapp"
)

// Server is the gameserver node.
type Server struct {
	cfg  *config.Config
	log  *slog.Logger
	ring *LogRing
	now  func() time.Time

	users    store.Users
	bans     store.HWIDBans
	worlds   store.Worlds
	presence store.Presence
	invs     store.Inventory  // may be nil (RAM-only inventories)
	hwidOf   store.HWIDLookup // nil when the backend cannot resolve it

	auth  *auth.Manager
	games *game.Manager

	nextSess atomic.Uint32

	mu        sync.RWMutex
	sessions  map[uint32]*Session
	udpByAddr map[string]*Session

	udpConn *net.UDPConn
	httpSrv *http.Server

	// --- Part 5 ---
	ipguard   *IPGuard // multi-boxing limiti + IP paket seli banı
	clientSHA string   // gözlənilən klient SHA-256 (CLIENT_HASH="auto" → client.js)

	tcpPort atomic.Int32
	udpPort atomic.Int32

	stats stats

	startAt  time.Time
	upgrader websocket.Upgrader
}

// New builds the server from configuration and stores. invs may be nil.
func New(cfg *config.Config, log *slog.Logger, ring *LogRing,
	users store.Users, bans store.HWIDBans, worlds store.Worlds, presence store.Presence,
	invs store.Inventory) *Server {

	s := &Server{
		cfg:       cfg,
		log:       log,
		ring:      ring,
		now:       time.Now,
		users:     users,
		bans:      bans,
		worlds:    worlds,
		presence:  presence,
		invs:      invs,
		sessions:  map[uint32]*Session{},
		udpByAddr: map[string]*Session{},
		startAt:   time.Now(),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			// The WS gateway is authenticated by JWT at the protocol level
			// and typically deployed behind a TLS-terminating proxy, so the
			// browser Origin check is left open by default (Part 2 will pin
			// it to the web client origin).
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
	if l, ok := users.(store.HWIDLookup); ok {
		s.hwidOf = l
	}
	// Part 5: IP qoruması (multi-boxing + paket seli → 1 saatlıq IP ban)
	s.ipguard = NewIPGuard(cfg.IPMaxSessions, cfg.IPActionPPS, cfg.IPBanDuration)
	s.ipguard.OnBan(func(ip string, sessCount int) {
		s.log.Warn("IP BANNED (packet flood)", "ip", ip,
			"sessions", sessCount, "duration", cfg.IPBanDuration)
		s.kickAllFromIP(ip, "IP səviyyəsində bloklandı: paket limiti aşdı")
	})
	// Part 5: klient bütövlük hash-i ("auto" = göndərilən client.js-in öz hash-i)
	if cfg.ClientHash == "auto" {
		s.clientSHA = hashStaticFile("client.js")
	} else {
		s.clientSHA = cfg.ClientHash
	}
	signer := auth.NewJWTSigner(cfg.JWTSecret, cfg.JWTTTL)
	s.auth = auth.NewManager(users, bans, signer, log, cfg.MaxLoginWorkers, auth.Params{
		Time:     cfg.Argon2Time,
		MemoryMB: cfg.Argon2MemoryMB,
		Threads:  cfg.Argon2Threads,
	})
	s.games = game.NewManager(worlds, invs, log, game.Options{
		SimRate:       cfg.SimRate,
		SnapshotEvery: cfg.SnapshotEvery,
		SaveInterval:  cfg.SaveInterval,
		UnloadAfter:   cfg.UnloadAfter,
		ItemsFile:     cfg.ItemsFile,
	})
	// Part 5: oyun nüvəsinə admin əmrlər + audit üçün store-ları ver
	var auditWr store.AuditWriter
	if aw, ok := users.(store.AuditWriter); ok {
		auditWr = aw
	}
	s.games.SetAdminDeps(users, bans, auditWr)
	return s
}

// kickAllFromIP — IP ban baş verəndə həmin IP-nin bütün sessiyalarını atır.
func (s *Server) kickAllFromIP(ip, reason string) {
	s.mu.RLock()
	victims := make([]*Session, 0, 4)
	for _, sess := range s.sessions {
		if sess.authed.Load() && IPOf(sess.addr) == ip {
			victims = append(victims, sess)
		}
	}
	s.mu.RUnlock()
	for _, sess := range victims {
		s.kickSession(sess, protocol.FailRateLimit, reason)
	}
}

// hashStaticFile — embedded static faylın SHA-256 (CLIENT_HASH="auto").
func hashStaticFile(name string) string {
	f, err := webapp.Static().Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Start begins listening on TCP (HTTP+WS) and UDP (game protocol).
func (s *Server) Start() error {
	addr := fmt.Sprintf("%s:%d", s.cfg.Host, s.cfg.Port)

	// UDP: movement, punches, pings (loss-tolerant, low latency)
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return err
	}
	s.udpConn, err = net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("udp listen: %w", err)
	}
	s.udpPort.Store(int32(s.udpConn.LocalAddr().(*net.UDPAddr).Port))
	go s.udpReadLoop()
	s.log.Info("udp game listener up", "addr", s.udpConn.LocalAddr().String(),
		"note", "same port number as TCP; UDP and TCP are separate namespaces")

	// TCP: HTTP (web client, status, admin) + WebSocket gateway
	mux := s.buildMux()
	s.httpSrv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.udpConn.Close()
		return fmt.Errorf("tcp listen: %w", err)
	}
	s.tcpPort.Store(int32(ln.Addr().(*net.TCPAddr).Port))
	s.log.Info("http/ws listener up", "addr", ln.Addr().String())
	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Error("http server failed", "err", err)
		}
	}()

	go s.backgroundLoop()
	s.log.Info("gameserver started",
		"world", s.cfg.WorldName,
		"sim_rate", s.cfg.SimRate,
		"snapshot_hz", s.cfg.SimRate/s.cfg.SnapshotEvery,
		"storage", s.StorageMode(),
	)
	return nil
}

func (s *Server) StorageMode() string {
	mode := "dev(file)"
	if s.cfg.DatabaseURL != "" {
		mode = "postgres"
	}
	if s.cfg.RedisAddr != "" {
		mode += "+redis"
	}
	return mode
}

// TCPAddr returns the actual TCP (HTTP/WS) address, useful when Port=0.
func (s *Server) TCPAddr() string { return fmt.Sprintf("127.0.0.1:%d", s.tcpPort.Load()) }

// UDPAddr returns the actual UDP (game protocol) address.
func (s *Server) UDPAddr() string { return fmt.Sprintf("127.0.0.1:%d", s.udpPort.Load()) }

// AdminToken exposes the admin token for tests and startup banners.
func (s *Server) AdminToken() string { return s.cfg.AdminToken }

// Shutdown gracefully stops everything and forces a world save.
func (s *Server) Shutdown(ctx context.Context) {
	if s.httpSrv != nil {
		_ = s.httpSrv.Shutdown(ctx)
	}
	if s.udpConn != nil {
		_ = s.udpConn.Close()
	}
	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mu.RUnlock()
	for _, sess := range sessions {
		sess.Close()
	}
	s.games.Shutdown(ctx)
	s.log.Info("gameserver stopped")
}

// ---------------------------------------------------------------------------
// Ingress
// ---------------------------------------------------------------------------

// handlePacket is the single ingress point for every client packet,
// regardless of transport.
func (s *Server) handlePacket(sess *Session, data []byte) {
	sess.Touch()
	sess.packetsIn.Add(1)
	sess.bytesIn.Add(uint64(len(data)))
	s.stats.packetsIn.Add(1)
	s.stats.bytesIn.Add(uint64(len(data)))

	if len(data) < 1 {
		s.kickSession(sess, protocol.FailProtocol, "boş paket")
		return
	}
	if s.cfg.LogPackets {
		s.log.Debug("packet in", "id", fmt.Sprintf("0x%02x", data[0]),
			"user", sess.username, "len", len(data))
	}

	if !sess.authed.Load() {
		if data[0] != protocol.C2SLogin {
			s.kickSession(sess, protocol.FailProtocol, "əvvəlcə login göndərin")
			return
		}
		if !sess.loginInFlight.CompareAndSwap(false, true) {
			return // duplicate login while one is in flight
		}
		go s.doWSLogin(sess, data)
		return
	}

	// Part 5 (TDD §1): ACTION paketləri (punch/place/chat/trade/...) IP
	// səviyyəsində də sayılır — 30/s limiti pozan IP 1 saatlıq bloklanır.
	// INPUT (30Hz sim) və PING heartbeat-ləri sayılmır.
	if data[0] != protocol.C2SInput && data[0] != protocol.C2SPing {
		if !s.ipguard.AllowAction(IPOf(sess.addr)) {
			return // ban hook onsuz da bu IP-nin sessiyalarını atır
		}
	}

	// per-session token bucket: a flood of packets drains it and the
	// session is kicked immediately (DDoS / cheat-tool protection)
	if !sess.bucket.Take(1) {
		s.stats.kicksRate.Add(1)
		s.log.Warn("RATE LIMIT: kicking session",
			"user", sess.username, "hwid", sess.hwid,
			"transport", sess.kind, "addr", sess.addr,
			"limit_per_sec", s.cfg.RateLimitRate)
		s.kickSession(sess, protocol.FailRateLimit, "paket limiti aşdı")
		return
	}

	switch data[0] {
	case protocol.C2SInput:
		p, err := protocol.DecodeInput(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1) // forged session id
			return
		}
		s.games.PushInput(sess.Room(), sess, *p)

	case protocol.C2SPing:
		p, err := protocol.DecodePing(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		sess.Send(protocol.Pong{
			ClientTime: p.ClientTime,
			ServerTime: uint32(s.now().Sub(s.startAt).Milliseconds()),
		}.Encode())

	case protocol.C2SPunch:
		p, err := protocol.DecodePunch(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushPunch(sess.Room(), sess, *p)

	case protocol.C2SPlace:
		p, err := protocol.DecodePlace(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushPlace(sess.Room(), sess, *p)

	case protocol.C2SDropItem:
		p, err := protocol.DecodeDropItem(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushDropItem(sess.Room(), sess, *p)

	// --- Part 4 (protokol v4): chat, trade, kilid, qapı, dünya, mağaza ---
	case protocol.C2SChat:
		p, err := protocol.DecodeChat(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushChat(sess.Room(), sess, *p)

	case protocol.C2STradeReq:
		p, err := protocol.DecodeTradeReq(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushTradeReq(sess.Room(), sess, *p)

	case protocol.C2STradeOffer:
		p, err := protocol.DecodeTradeOffer(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushTradeOffer(sess.Room(), sess, *p)

	case protocol.C2STradeAccept:
		p, err := protocol.DecodeTradeAccept(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushTradeAccept(sess.Room(), sess, *p)

	case protocol.C2STradeCancel:
		p, err := protocol.DecodeTradeCancel(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushTradeCancel(sess.Room(), sess, *p)

	case protocol.C2SLockManage:
		p, err := protocol.DecodeLockManage(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushLockManage(sess.Room(), sess, *p)

	case protocol.C2SDoorSet:
		p, err := protocol.DecodeDoorSet(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushDoorSet(sess.Room(), sess, *p)

	case protocol.C2SDoorEnter:
		p, err := protocol.DecodeDoorEnter(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushDoorEnter(sess.Room(), sess, *p)

	case protocol.C2SSwitchWorld:
		p, err := protocol.DecodeSwitchWorld(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushSwitchWorld(sess.Room(), sess, *p)

	case protocol.C2SStoreBuy:
		p, err := protocol.DecodeStoreBuy(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushStoreBuy(sess.Room(), sess, *p)

	case protocol.C2SCompress:
		p, err := protocol.DecodeCompress(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		if sess.kind == "udp" && p.SessionID != sess.id {
			s.stats.spoofed.Add(1)
			return
		}
		s.games.PushCompress(sess.Room(), sess, *p)

	case protocol.C2SLogout:
		s.log.Info("client logged out", "user", sess.username)
		sess.Close()

	case protocol.C2SClientHash:
		p, err := protocol.DecodeClientHash(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		// Part 5 (TDD §2): modifikasiya olunmuş klient → dərhal rədd
		if s.clientSHA != "" {
			got := strings.ToLower(strings.TrimSpace(p.Hash))
			want := strings.ToLower(s.clientSHA)
			if got != want {
				s.log.Warn("CLIENT HASH MISMATCH — modifikasiya olunmuş klient",
					"user", sess.username, "ip", IPOf(sess.addr),
					"expected", hashShort(want), "got", hashShort(got))
				s.kickSession(sess, protocol.FailClientModified,
					"klient modifikasiya olunub — orijinal klientlə qoşulun")
				return
			}
			s.log.Info("client hash verified", "user", sess.username)
		}

	case protocol.C2SCaptchaAnswer:
		p, err := protocol.DecodeCaptchaAnswer(data)
		if err != nil {
			s.stats.malformed.Add(1)
			return
		}
		s.games.PushCaptchaAnswer(sess.Room(), sess, *p)

	default:
		s.kickSession(sess, protocol.FailProtocol, fmt.Sprintf("naməlum paket 0x%02x", data[0]))
	}
}

// hashShort — log üçün qısa hash prefiksi.
func hashShort(h string) string {
	if len(h) > 12 {
		return h[:12] + "…"
	}
	return h
}

// doWSLogin authenticates a WebSocket session asynchronously (Argon2 is
// deliberately slow) and joins the world on success.
func (s *Server) doWSLogin(sess *Session, data []byte) {
	pkt, err := protocol.DecodeLogin(data)
	if err != nil {
		sess.loginInFlight.Store(false)
		s.log.Debug("login packet decode failed", "err", err)
		s.kickSession(sess, protocol.FailProtocol, "login paketi xətalı")
		return
	}
	res, code, msg := s.authenticate(pkt)
	sess.loginInFlight.Store(false)
	if code != 0 {
		s.stats.loginsFail.Add(1)
		s.log.Warn("login failed", "user", pkt.Username,
			"mode", pkt.Mode, "code", code, "reason", msg, "hwid", pkt.HWID)
		sess.Send(protocol.LoginFail{Code: code, Msg: msg}.Encode())
		if code == protocol.FailDeviceBanned || code == protocol.FailTooManyAttempt {
			time.AfterFunc(250*time.Millisecond, sess.Close)
		}
		return
	}
	s.registerSession(sess, res, pkt)
}

// authenticate runs the login through the auth manager (shared by both
// transports).
func (s *Server) authenticate(pkt *protocol.Login) (*auth.Result, byte, string) {
	if pkt.Version != protocol.ProtocolVersion {
		return nil, protocol.FailBadVersion, "köhnə klient versiyası"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.auth.Login(ctx, pkt.Mode, pkt.Username, pkt.Secret, pkt.HWID)
}

// registerSession marks a session authenticated, records presence and
// joins the world actor.
func (s *Server) registerSession(sess *Session, res *auth.Result, pkt *protocol.Login) {
	// Part 5 (TDD §5): texniki fasilə — yalnız Moderator+ daxil olur
	if s.games.Maintenance() && res.User.Role < int(protocol.RoleModerator) {
		s.stats.loginsFail.Add(1)
		sess.Send(protocol.LoginFail{Code: protocol.FailMaintenance,
			Msg: "texniki fasilə rejimi — tezliklə qayıdın"}.Encode())
		time.AfterFunc(250*time.Millisecond, sess.Close)
		return
	}
	// Part 5 (TDD §1): eyni IP-dən maksimum N hesab (multi-boxing limiti)
	ip := IPOf(sess.addr)
	if !s.ipguard.Join(ip) {
		s.stats.loginsFail.Add(1)
		s.log.Warn("IP limiti: login rədd edildi", "ip", ip, "user", res.User.Username)
		sess.Send(protocol.LoginFail{Code: protocol.FailIPLimit,
			Msg: "bu IP ünvanından artıq 3 hesab qoşulub"}.Encode())
		time.AfterFunc(250*time.Millisecond, sess.Close)
		return
	}
	s.mu.Lock()
	if len(s.sessions) >= s.cfg.MaxSessions {
		s.mu.Unlock()
		s.ipguard.Leave(ip)
		s.stats.loginsFail.Add(1)
		sess.Send(protocol.LoginFail{Code: protocol.FailServerFull, Msg: "server doludur"}.Encode())
		time.AfterFunc(250*time.Millisecond, sess.Close)
		return
	}
	sess.userID = res.User.ID
	sess.username = res.User.Username
	sess.hwid = pkt.HWID
	sess.role = byte(res.User.Role) // Part 5: RBAC
	sess.token = res.Token
	sess.authed.Store(true)
	sess.bucket = ratelimit.New(s.cfg.RateLimitBurst, s.cfg.RateLimitRate)
	sess.loginAt = s.now()
	s.sessions[sess.id] = sess
	s.mu.Unlock()

	s.stats.loginsOK.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := s.presence.SetOnline(ctx, res.User.ID, s.cfg.WorldName); err != nil {
		s.log.Warn("presence set failed", "err", err)
	}
	cancel()

	room, err := s.games.Join(s.cfg.WorldName, sess)
	if err != nil {
		s.log.Error("world join failed", "err", err, "user", sess.username)
		s.kickSession(sess, protocol.FailProtocol, "dünyaya qoşulma alınmadı")
		return
	}
	sess.SetRoom(room)

	s.log.Info("login ok",
		"user", sess.username, "uid", res.User.ID,
		"transport", sess.kind, "addr", sess.addr,
		"hwid", pkt.HWID, "session", sess.id,
		"sessions", s.sessionCount(),
	)
}

// ---------------------------------------------------------------------------
// WebSocket transport
// ---------------------------------------------------------------------------

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	sess := &Session{
		id:   s.nextSess.Add(1),
		kind: "ws",
		addr: conn.RemoteAddr().String(),
		out:  make(chan []byte, 256),
		done: make(chan struct{}),
		srv:  s,
	}
	sess.Touch()

	// outbound pump: the only goroutine allowed to write to the socket
	go s.outPump(sess, func(b []byte) error {
		_ = conn.SetWriteDeadline(s.now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, b)
	}, func() { _ = conn.Close() })

	// inbound pump
	conn.SetReadLimit(4096)
	_ = conn.SetReadDeadline(s.now().Add(75 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(s.now().Add(75 * time.Second))
		sess.Touch()
		return nil
	})
	// server-side keepalive pings
	stopPing := make(chan struct{})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = conn.SetWriteDeadline(s.now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					_ = conn.Close()
					return
				}
			case <-stopPing:
				return
			}
		}
	}()

	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			close(stopPing)
			sess.Close()
			return
		}
		if msgType != websocket.BinaryMessage {
			s.kickSession(sess, protocol.FailProtocol, "yalnız binary paketlər qəbul olunur")
			close(stopPing)
			sess.Close()
			return
		}
		_ = conn.SetReadDeadline(s.now().Add(75 * time.Second))
		s.handlePacket(sess, data)
	}
}

// outPump drains the session outbound queue into the transport.
func (s *Server) outPump(sess *Session, write func([]byte) error, finalize func()) {
	for {
		select {
		case b := <-sess.out:
			if err := write(b); err != nil {
				sess.Close() // transport broken
			} else {
				sess.packetsOut.Add(1)
				sess.bytesOut.Add(uint64(len(b)))
				s.stats.packetsOut.Add(1)
				s.stats.bytesOut.Add(uint64(len(b)))
			}
		case <-sess.done:
			// best-effort flush of what is already buffered
			for {
				select {
				case b := <-sess.out:
					if err := write(b); err != nil {
						break
					}
					sess.packetsOut.Add(1)
					sess.bytesOut.Add(uint64(len(b)))
				default:
					if finalize != nil {
						finalize()
					}
					return
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// UDP transport
// ---------------------------------------------------------------------------

func (s *Server) udpReadLoop() {
	buf := make([]byte, 1500)
	for {
		n, addr, err := s.udpConn.ReadFromUDP(buf)
		if err != nil {
			if s.udpConn == nil {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			s.log.Info("udp reader stopped", "err", err)
			return
		}
		if n < 1 || n > protocol.MaxPacketSize {
			continue
		}
		data := make([]byte, n)
		copy(data, buf[:n])
		key := addr.String()

		s.mu.RLock()
		sess := s.udpByAddr[key]
		s.mu.RUnlock()
		if sess != nil {
			s.handlePacket(sess, data)
			continue
		}
		// unauthenticated datagram: only LOGIN is accepted
		if data[0] == protocol.C2SLogin && s.cfg.UDPAllowLogin {
			go s.doUDPLogin(data, addr)
		} else {
			s.stats.dropped.Add(1)
		}
	}
}

// doUDPLogin authenticates an unauthenticated UDP datagram source and
// binds a session to its address on success.
func (s *Server) doUDPLogin(data []byte, addr *net.UDPAddr) {
	pkt, err := protocol.DecodeLogin(data)
	if err != nil {
		return
	}
	res, code, msg := s.authenticate(pkt)
	if code != 0 {
		s.stats.loginsFail.Add(1)
		s.log.Warn("udp login failed", "user", pkt.Username, "code", code, "reason", msg)
		s.udpWrite(addr, protocol.LoginFail{Code: code, Msg: msg}.Encode())
		return
	}

	// one session per address: a reconnect replaces the old one
	s.mu.Lock()
	if old := s.udpByAddr[addr.String()]; old != nil {
		s.mu.Unlock()
		old.Close()
		s.mu.Lock()
	}
	if len(s.sessions) >= s.cfg.MaxSessions {
		s.mu.Unlock()
		s.udpWrite(addr, protocol.LoginFail{Code: protocol.FailServerFull, Msg: "server doludur"}.Encode())
		return
	}
	sess := &Session{
		id:   s.nextSess.Add(1),
		kind: "udp",
		addr: addr.String(),
		out:  make(chan []byte, 256),
		done: make(chan struct{}),
		srv:  s,
	}
	sess.userID = res.User.ID
	sess.username = res.User.Username
	sess.hwid = pkt.HWID
	sess.token = res.Token
	sess.authed.Store(true)
	sess.bucket = ratelimit.New(s.cfg.RateLimitBurst, s.cfg.RateLimitRate)
	sess.loginAt = s.now()
	sess.Touch()
	s.sessions[sess.id] = sess
	s.udpByAddr[addr.String()] = sess
	s.mu.Unlock()

	// outbound pump -> UDP datagrams
	go s.outPump(sess, func(b []byte) error {
		_, err := s.udpConn.WriteToUDP(b, addr)
		return err
	}, nil)

	s.stats.loginsOK.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := s.presence.SetOnline(ctx, res.User.ID, s.cfg.WorldName); err != nil {
		s.log.Warn("presence set failed", "err", err)
	}
	cancel()

	room, err := s.games.Join(s.cfg.WorldName, sess)
	if err != nil {
		s.kickSession(sess, protocol.FailProtocol, "dünyaya qoşulma alınmadı")
		return
	}
	sess.SetRoom(room)

	s.log.Info("udp login ok",
		"user", sess.username, "uid", res.User.ID,
		"addr", sess.addr, "hwid", pkt.HWID, "session", sess.id,
		"sessions", s.sessionCount(),
	)
}

func (s *Server) udpWrite(addr *net.UDPAddr, b []byte) {
	if s.udpConn != nil {
		_, _ = s.udpConn.WriteToUDP(b, addr)
	}
}

// ---------------------------------------------------------------------------
// Session registry + background maintenance
// ---------------------------------------------------------------------------

func (s *Server) removeSession(sess *Session) {
	s.mu.Lock()
	if cur, ok := s.sessions[sess.id]; ok && cur == sess {
		delete(s.sessions, sess.id)
	}
	if cur, ok := s.udpByAddr[sess.addr]; ok && cur == sess && sess.kind == "udp" {
		delete(s.udpByAddr, sess.addr)
	}
	s.mu.Unlock()

	s.games.Leave(sess.Room(), sess)
	if sess.authed.Load() {
		s.ipguard.Leave(IPOf(sess.addr))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := s.presence.SetOffline(ctx, sess.userID); err != nil {
			s.log.Warn("presence clear failed", "err", err)
		}
		cancel()
	}
	if sess.username != "" {
		s.log.Info("session closed", "user", sess.username, "transport", sess.kind,
			"session", sess.id, "uptime", s.now().Sub(sess.loginAt).Round(time.Second))
	}
}

func (s *Server) sessionCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions)
}

func (s *Server) kickSession(sess *Session, code byte, msg string) {
	switch code {
	case protocol.FailRateLimit:
		// already counted
	case protocol.FailProtocol:
		s.stats.kicksProtocol.Add(1)
	default:
		s.stats.kicksOther.Add(1)
	}
	s.log.Warn("kick", "user", sess.username, "code", code, "reason", msg)
	sess.Kick(code, msg)
}

// backgroundLoop samples throughput stats, sweeps idle sessions and
// refreshes Redis presence TTLs.
func (s *Server) backgroundLoop() {
	tick := 0
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for range t.C {
		tick++
		s.stats.sample(s.sessionCount())
		if tick%5 == 0 {
			s.sweepIdleSessions()
		}
		if tick%60 == 0 {
			s.refreshPresence()
		}
		if tick%10 == 0 {
			s.log.Info("stats",
				"sessions", s.sessionCount(),
				"ppsin", s.stats.lastPpsIn.Load(),
				"ppsout", s.stats.lastPpsOut.Load(),
				"kbps_in", s.stats.lastKBsIn.Load(),
				"kbps_out", s.stats.lastKBsOut.Load(),
				"online", s.onlineCountBestEffort(),
			)
		}
	}
}

func (s *Server) sweepIdleSessions() {
	udpIdle := 20 * time.Second
	wsIdle := 75 * time.Second
	now := s.now()
	s.mu.RLock()
	list := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.RUnlock()
	for _, sess := range list {
		idle := wsIdle
		if sess.kind == "udp" {
			idle = udpIdle
		}
		if now.Sub(time.Unix(0, sess.lastSeen.Load())) > idle {
			s.log.Info("idle timeout", "user", sess.username, "transport", sess.kind)
			sess.Close()
		}
	}
}

func (s *Server) refreshPresence() {
	s.mu.RLock()
	list := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if sess.authed.Load() {
			list = append(list, sess)
		}
	}
	s.mu.RUnlock()
	for _, sess := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.presence.SetOnline(ctx, sess.userID, s.cfg.WorldName)
		cancel()
	}
}

func (s *Server) onlineCountBestEffort() int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	n, err := s.presence.OnlineCount(ctx)
	if err != nil {
		return -1
	}
	return n
}

// adminAction is the request body of /admin/* endpoints.
type adminAction struct {
	Username string `json:"username"`
	HWID     string `json:"hwid"`
	Reason   string `json:"reason"`
}

// writeJSON is a small helper for the HTTP layer.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
