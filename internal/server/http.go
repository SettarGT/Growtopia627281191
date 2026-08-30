package server

import (
	"strconv"

	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/webapp"
)

// buildMux assembles the HTTP control plane:
//
//	/            web test client (white screen + cubes)
//	/ws          WebSocket gateway (same binary protocol as UDP)
//	/status      live server dashboard (terminal-style)
//	/status.json machine-readable stats
//	/healthz     liveness probe
//	/admin/*     operator endpoints (X-Admin-Token)
func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/status.json", s.handleStatusJSON)
	// TDD Part 3 §1: item datası xarici JSON-dan gəlir və klientə də xidmət
	// olunur — yeni əşya üçün yenidən derləmə lazım deyil.
	mux.HandleFunc("/items.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(s.games.ItemDB().JSON())
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		serveStatic(w, r, webapp.Static(), "status.html")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			serveStatic(w, r, webapp.Static(), "index.html")
			return
		}
		// embedded static assets (client.js, style.css, ...)
		serveStatic(w, r, webapp.Static(), strings.TrimPrefix(r.URL.Path, "/"))
	})

	// admin endpoints (no CORS for browsers, token-protected)
	// Part 5: hot-reload, maintenance, audit konsolu
	mux.HandleFunc("/admin/reload", s.adminOnly(s.handleAdminReload))
	mux.HandleFunc("/admin/maintenance", s.adminOnly(s.handleAdminMaintenance))
	mux.HandleFunc("/admin/audit", s.adminGET(s.handleAdminAudit))
	mux.HandleFunc("/admin/ban", s.adminOnly(s.handleAdminBan))
	mux.HandleFunc("/admin/unban", s.adminOnly(s.handleAdminUnban))
	mux.HandleFunc("/admin/kick", s.adminOnly(s.handleAdminKick))
	mux.HandleFunc("/admin/save", s.adminOnly(s.handleAdminSave))

	return mux
}

func serveStatic(w http.ResponseWriter, r *http.Request, fsys http.FileSystem, name string) {
	f, err := fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, time.Now(), rs)
}

// handleStatusJSON exposes live server telemetry for the dashboard.
func (s *Server) handleStatusJSON(w http.ResponseWriter, _ *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mu.RUnlock()

	views := make([]SessionView, 0, len(sessions))
	for _, sess := range sessions {
		views = append(views, SessionView{
			ID:         sess.id,
			Username:   sess.username,
			Transport:  sess.kind,
			Addr:       sess.addr,
			HWID:       maskHWID(sess.hwid),
			PacketsIn:  sess.packetsIn.Load(),
			PacketsOut: sess.packetsOut.Load(),
			BytesIn:    sess.bytesIn.Load(),
			BytesOut:   sess.bytesOut.Load(),
			Drops:      sess.drops.Load(),
			Since:      sess.loginAt.Format("15:04:05"),
		})
	}

	worlds := make([]worldInfo, 0, 4)
	for _, wi := range s.games.Snapshot() {
		worlds = append(worlds, worldInfo(wi))
	}
	savesTotal, saveMs, saveRaw, saveBlob := s.games.SaveStats()
	dropsSpawned, dropsPicked, placesOK, placesRej, punchesRej := s.games.DropStats()
	planted, spliced, harvested := s.games.PlantStats()
	lp, lb, td, tf, ch, bc, ws := s.games.Part4Stats()
	capt, bots, wealth, mutes, ipb := s.games.Part5Stats()
	auditViews := make([]auditView, 0, 20)
	for _, e := range s.games.RecentAudit(20) {
		auditViews = append(auditViews, auditView{
			TS: e.TS.Format("15:04:05"), Event: e.Event, Actor: e.Actor, Target: e.Target,
			ItemID: e.ItemID, Count: e.Count, IP: e.IP, HWID: e.HWID, Details: e.Details,
		})
	}

	resp := StatusJSON{
		Uptime:         time.Since(s.startAt).Round(time.Second).String(),
		Sessions:       len(sessions),
		OnlinePresence: s.onlineCountBestEffort(),
		Storage:        s.StorageMode(),
		PpsIn:          s.stats.lastPpsIn.Load(),
		PpsOut:         s.stats.lastPpsOut.Load(),
		KBsIn:          float64(s.stats.lastKBsIn.Load()),
		KBsOut:         float64(s.stats.lastKBsOut.Load()),
		PacketsIn:      s.stats.packetsIn.Load(),
		PacketsOut:     s.stats.packetsOut.Load(),
		LoginsOK:       s.stats.loginsOK.Load(),
		LoginsFail:     s.stats.loginsFail.Load(),
		Kicks: map[string]uint64{
			"rate_limit": s.stats.kicksRate.Load(),
			"protocol":   s.stats.kicksProtocol.Load(),
			"other":      s.stats.kicksOther.Load(),
		},
		Malformed:  s.stats.malformed.Load(),
		Spoofed:    s.stats.spoofed.Load(),
		DroppedUDP: s.stats.dropped.Load(),
		Worlds:     worlds,
		Saves:      saveInfo{Total: savesTotal, LastMs: saveMs, RawBytes: saveRaw, BlobBytes: saveBlob},
		Drops: dropInfo{
			Spawned: dropsSpawned, Picked: dropsPicked,
			PlacesOK: placesOK, PlacesRejected: placesRej, PunchesRejected: punchesRej,
		},
		Plants: plantInfo{
			Planted: planted, Spliced: spliced, Harvested: harvested,
		},
		Part4: part4Info{
			LocksPlaced: lp, LocksBroken: lb, TradesDone: td, TradesFailed: tf,
			Chats: ch, Broadcasts: bc, WorldSwitches: ws,
		},
		Part5: part5Info{
			Maintenance: s.games.Maintenance(), Captchas: capt, BotSuspects: bots,
			WealthAlerts: wealth, Mutes: mutes, IPBansTotal: ipb,
			IPBansActive: s.ipguard.ActiveBans(),
			ClientHash:   map[bool]string{true: "on", false: "off"}[s.clientSHA != ""],
			RecentAudit:  auditViews,
		},
		SessionList: views,
		RecentLogs:  s.ring.Lines(80),
		Runtime: runtimeInfo{
			GoVersion:  runtime.Version(),
			Goroutines: runtime.NumGoroutine(),
			HeapMB:     mem.HeapAlloc / 1024 / 1024,
			NumCPU:     runtime.NumCPU(),
		},
		History: s.stats.historyCopy(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func maskHWID(h string) string {
	if len(h) <= 8 {
		return strings.Repeat("*", len(h))
	}
	return h[:4] + "…" + h[len(h)-4:]
}

// adminGET — GET icazəli admin route-ları (audit konsolu kimi).
func (s *Server) adminGET(next func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Admin-Token")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if token != s.cfg.AdminToken {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "yalnış admin token"})
			return
		}
		next(w, r)
	}
}

// ---------------------------------------------------------------------------
// Admin API
// ---------------------------------------------------------------------------

// handleAdminReload — POST /admin/reload: item DB-ni diskdən yenidən yükləyir
// (TDD Part 5 §5 — serveri söndürmədən).
func (s *Server) handleAdminReload(w http.ResponseWriter, r *http.Request) {
	if err := s.games.ReloadItems(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "err": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": s.games.ItemDB().Count()})
}

// handleAdminMaintenance — POST /admin/maintenance?on=1 : texniki fasilə.
func (s *Server) handleAdminMaintenance(w http.ResponseWriter, r *http.Request) {
	on := r.URL.Query().Get("on") == "1" || r.URL.Query().Get("on") == "true"
	s.games.SetMaintenance(on)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "maintenance": s.games.Maintenance()})
}

// handleAdminAudit — GET /admin/audit: son audit qeydləri (admin konsolu).
func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": s.games.RecentAudit(limit)})
}

func (s *Server) adminOnly(next func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Admin-Token")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if token != s.cfg.AdminToken {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "yalnış admin token"})
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST tələb olunur"})
			return
		}
		next(w, r)
	}
}

func decodeBody(r *http.Request) (adminAction, error) {
	var a adminAction
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return a, err
	}
	err = json.Unmarshal(body, &a)
	return a, err
}

// handleAdminBan bans the *device* (HWID) of the given account: the player
// cannot return with a newly registered account from the same machine.
func (s *Server) handleAdminBan(w http.ResponseWriter, r *http.Request) {
	a, err := decodeBody(r)
	if err != nil || (a.Username == "" && a.HWID == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "username və ya hwid tələb olunur"})
		return
	}
	hwid := a.HWID
	if hwid == "" {
		if s.hwidOf == nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "bu storage hwid axtarışını dəstəkləmir"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		hwid, err = s.hwidOf.HWIDOfUser(ctx, a.Username)
		cancel()
		if err != nil || hwid == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "istifadəçinin cihazı tapılmadı (əvvəl heç daxil olmayıb?)"})
			return
		}
	}
	if a.Reason == "" {
		a.Reason = "administrator qərarı"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	err = s.bans.BanHWID(ctx, hwid, a.Reason, "admin-api")
	cancel()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// kick every live session belonging to this device
	kicked := 0
	s.mu.RLock()
	list := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.RUnlock()
	for _, sess := range list {
		if sess.hwid == hwid {
			s.log.Warn("admin ban: kicking device session", "user", sess.username, "hwid", maskHWID(hwid))
			sess.Kick(protocol.FailDeviceBanned, "cihazınız qadağan edildi: "+a.Reason)
			kicked++
		}
	}
	s.log.Warn("ADMIN: device banned", "user", a.Username, "hwid", maskHWID(hwid), "reason", a.Reason, "kicked", kicked)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hwid": maskHWID(hwid), "kicked_sessions": kicked})
}

// handleAdminUnban removes a device ban by username or raw hwid.
func (s *Server) handleAdminUnban(w http.ResponseWriter, r *http.Request) {
	a, err := decodeBody(r)
	if err != nil || (a.Username == "" && a.HWID == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "username və ya hwid tələb olunur"})
		return
	}
	hwid := a.HWID
	if hwid == "" && s.hwidOf != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		hwid, err = s.hwidOf.HWIDOfUser(ctx, a.Username)
		cancel()
		if err != nil || hwid == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "cihaz tapılmadı"})
			return
		}
	}
	if hwid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "hwid müəyyənləşdirilə bilmədi"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	err = s.bans.UnbanHWID(ctx, hwid)
	cancel()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.log.Warn("ADMIN: device unbanned", "user", a.Username, "hwid", maskHWID(hwid))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAdminKick force-disconnects a player by username.
func (s *Server) handleAdminKick(w http.ResponseWriter, r *http.Request) {
	a, err := decodeBody(r)
	if err != nil || a.Username == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "username tələb olunur"})
		return
	}
	kicked := 0
	s.mu.RLock()
	list := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.RUnlock()
	for _, sess := range list {
		if strings.EqualFold(sess.username, a.Username) {
			sess.Kick(protocol.FailProtocol, "administrator tərəfindən çıxarıldınız")
			kicked++
		}
	}
	s.log.Warn("ADMIN: kick", "user", a.Username, "kicked", kicked)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "kicked": kicked})
}

// handleAdminSave forces an immediate save of all dirty worlds without
// kicking anybody: each room actor snapshots its grid asynchronously.
func (s *Server) handleAdminSave(w http.ResponseWriter, _ *http.Request) {
	s.log.Info("ADMIN: forcing world save")
	s.games.Flush()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
