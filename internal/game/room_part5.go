package game

// Part 5 (TDD): Anti-bot & davranış analizi, RBAC + admin əmrləri, audit
// log + wealth alert, hot-reload və maintenance rejimi.
//
//   §1  Timing Pattern Analysis → Bot Suspect → Captcha → freeze/kick
//   §1  Auto-Farm izləmə (eyni xanada dalbadal əməliyyat) → Captcha
//   §3  RBAC rolları + /ban /mute /kick /tp /invisible /spawnitem /reload
//   §4  Audit log (trade/drop/pickup/store/ban/mute) + WEALTH ALERT
//   §5  /reload (item DB hot-swap) + /maintenance on|off

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// AntiBotConfig — anti-bot həssaslıqları (testlər üçün dəyişilə bilər).
type AntiBotConfig struct {
	SameIntervalHits int           // eyni-ms interval sayı → bot suspect (standart 20)
	FarmWindow       time.Duration // eyni xanada dalbadal əməliyyat → captcha (30dk)
	CaptchaTimeout   time.Duration // cavab müddəti (60s) — bitəndə kick
	WealthAlert      int           // bir item-dən bu saydan çoxu → WEALTH ALERT (10000)
}

// DefaultAntiBotConfig — TDD Part 5 §1/§4 standart hədləri.
func DefaultAntiBotConfig() AntiBotConfig {
	return AntiBotConfig{
		SameIntervalHits: 20,
		FarmWindow:       30 * time.Minute,
		CaptchaTimeout:   60 * time.Second,
		WealthAlert:      10000,
	}
}

// SetAntiBot — həssaslıqları dəyişir (test/demo üçün).
func (m *Manager) SetAntiBot(cfg AntiBotConfig) {
	m.mu.Lock()
	m.antibot = cfg
	m.mu.Unlock()
}

// SetAdminDeps — admin əmrləri üçün store asılılıqları (nil = deaktiv).
func (m *Manager) SetAdminDeps(users store.Users, bans store.HWIDBans, audit store.AuditWriter) {
	m.mu.Lock()
	m.users, m.bans, m.auditWr = users, bans, audit
	m.mu.Unlock()
}

// handleStaffAlerts — evStaffAlert queue-sunu əl ilə boşaldır (test üçün:
// aktyor goroutine-i işləməyən deterministik testlərdə).
func (r *Room) handleStaffAlerts() {
	for {
		select {
		case ev := <-r.events:
			if ev.kind == evStaffAlert {
				r.handle(ev)
			}
		default:
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Audit (TDD §4)
// ---------------------------------------------------------------------------

// audit — kritik əməliyyatı bazaya (best-effort), RAM ring-ə və log-a yazır.
func (m *Manager) audit(e store.AuditEntry) {
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	m.mu.RLock()
	w := m.auditWr
	m.mu.RUnlock()
	if w != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := w.WriteAudit(ctx, e); err != nil {
			m.log.Warn("audit yazıla bilmədi", "event", e.Event, "err", err)
		}
		cancel()
	}
	m.auditMu.Lock()
	m.auditRing = append(m.auditRing, e)
	if len(m.auditRing) > 300 {
		m.auditRing = m.auditRing[len(m.auditRing)-300:]
	}
	m.auditMu.Unlock()
	m.log.Info("AUDIT "+e.Event, "actor", e.Actor, "target", e.Target,
		"item", e.ItemID, "count", e.Count, "ip", e.IP, "hwid", e.HWID, "details", e.Details)
}

// RecentAudit — RAM ring-dən ən yeni qeydlər (admin konsolu/status üçün).
func (m *Manager) RecentAudit(limit int) []store.AuditEntry {
	m.auditMu.Lock()
	defer m.auditMu.Unlock()
	n := len(m.auditRing)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]store.AuditEntry, n)
	copy(out, m.auditRing[len(m.auditRing)-n:])
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// auditFor — oyunçu sessiyasından IP/HWID vurğulayan audit qeydi.
func (r *Room) auditFor(sess SessionRef, event, target string, item, count int, details string) {
	r.mgr.audit(store.AuditEntry{
		Event: event, Actor: sess.Username(), Target: target,
		ItemID: item, Count: count,
		IP: sessIP(sess), HWID: sess.HWID(), Details: details,
	})
}

// sessIP — SessionRef-dən IP (server tərəfində addr "ip:port" formatındadır).
func sessIP(sess SessionRef) string {
	if ip, ok := sess.(interface{ RemoteIP() string }); ok {
		return ip.RemoteIP()
	}
	return ""
}

// alertStaff — bütün onlayn Moderator+ istifadəçilərinə sistem mesajı.
func (m *Manager) alertStaff(msg string) {
	pkt := protocol.ChatMsg{Text: msg, Kind: protocol.ChatSystem}.Encode()
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		r.push(event{kind: evStaffAlert, raw: pkt})
	}
}

// ---------------------------------------------------------------------------
// Anti-bot (TDD §1): interval analizi + auto-farm + captcha
// ---------------------------------------------------------------------------

// antibotOnPunch — hər punch paketində çağırılır (cooldown rəddindən ƏVVƏL):
// botlar cooldown-a düşsə belə eyni-ms interval izi saxlanılır.
func (r *Room) antibotOnPunch(sess SessionRef, pl *playerEnt, tx, ty int, now time.Time) {
	if pl.role >= protocol.RoleModerator {
		return // heyət üzvləri analyze olunmur
	}
	cfg := r.mgr.antibotSnapshot()

	// --- Timing Pattern Analysis: eyni MS interval (TDD §1) ---
	// auto-clicker-lər mikro-jitter verir, amma ms-də interval sabit qalır;
	// insan jitter-i ms-də də dəyişkəndir → ayrıdır.
	if !pl.lastPunchAt.IsZero() {
		deltaMs := now.Sub(pl.lastPunchAt).Milliseconds()
		if deltaMs == pl.lastPunchDelta {
			pl.sameDeltaCount++
		} else {
			pl.sameDeltaCount = 1
			pl.lastPunchDelta = deltaMs
		}
	}
	pl.lastPunchAt = now
	if cfg.SameIntervalHits > 0 && pl.sameDeltaCount >= cfg.SameIntervalHits {
		r.triggerCaptcha(sess, pl, 0, now)
		return
	}

	// --- Auto-Farm: dalbadal eyni xanada qırma ---
	if pl.farmTx == tx && pl.farmTy == ty && !pl.farmSince.IsZero() {
		if cfg.FarmWindow > 0 && now.Sub(pl.farmSince) >= cfg.FarmWindow {
			r.triggerCaptcha(sess, pl, 1, now)
		}
	} else {
		pl.farmTx, pl.farmTy, pl.farmSince = tx, ty, now
	}
}

// antibotOnPlace — place paketləri də auto-farm izinə düşür.
func (r *Room) antibotOnPlace(sess SessionRef, pl *playerEnt, tx, ty int, now time.Time) {
	if pl.role >= protocol.RoleModerator {
		return
	}
	cfg := r.mgr.antibotSnapshot()
	if pl.farmTx == tx && pl.farmTy == ty && !pl.farmSince.IsZero() {
		if cfg.FarmWindow > 0 && now.Sub(pl.farmSince) >= cfg.FarmWindow {
			r.triggerCaptcha(sess, pl, 1, now)
		}
	} else {
		pl.farmTx, pl.farmTy, pl.farmSince = tx, ty, now
	}
}

// antibotSnapshot — cari konfiqurasiyanın surəti.
func (m *Manager) antibotSnapshot() AntiBotConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.antibot
}

// triggerCaptcha — bot şübhəlisi: oyunçu dondurulur, vizual captcha göndərilir.
func (r *Room) triggerCaptcha(sess SessionRef, pl *playerEnt, reason byte, now time.Time) {
	if pl.captchaExpires.After(now) {
		return // captcha onsuz da aktivdir
	}
	cfg := r.mgr.antibotSnapshot()
	code := fmt.Sprintf("%03d", r.mgr.rng.Intn(1000))
	pl.captchaCode = code
	pl.captchaExpires = now.Add(cfg.CaptchaTimeout)
	pl.frozenUntil = pl.captchaExpires
	pl.sameDeltaCount = 0 // sayğacı sıfırla (cavabdan sonra yenidən analiz)
	r.mgr.captchasIssued.Add(1)
	r.mgr.botSuspects.Add(1)
	sess.Send(protocol.Captcha{Code: code, Reason: reason,
		Seconds: byte(cfg.CaptchaTimeout / time.Second)}.Encode())
	r.auditFor(sess, "bot_suspect", "", 0, pl.sameDeltaCount,
		fmt.Sprintf("captcha göndərildi (səbəb=%d)", reason))
	r.log.Warn("BOT SUSPECT", "user", pl.name, "reason", reason,
		"timeout", cfg.CaptchaTimeout)
}

// PushCaptchaAnswer — C2S cavabını room aktyoruna yönəlt.
func (m *Manager) PushCaptchaAnswer(room *Room, sess SessionRef, p protocol.CaptchaAnswer) {
	if room == nil {
		return
	}
	room.push(event{kind: evCaptchaAnswer, sess: sess, p4: p})
}

// captchaAnswer — C2S 0x14: düzgün cavab oyunçunu azad edir.
func (r *Room) captchaAnswer(sess SessionRef, p protocol.CaptchaAnswer) {
	pl := r.players[sess.ID()]
	if pl == nil || pl.captchaExpires.IsZero() {
		return
	}
	if strings.TrimSpace(p.Code) == pl.captchaCode {
		pl.captchaExpires = time.Time{}
		pl.frozenUntil = time.Time{}
		pl.captchaCode = ""
		pl.farmSince = time.Now() // farm sayğacı yenidən başlayır
		pl.farmTx, pl.farmTy = -1, -1
		r.sysChat(sess, "✅ təsdiqləndiniz — oyuna davam edə bilərsiniz")
		r.auditFor(sess, "captcha_passed", "", 0, 0, "")
	} else {
		sess.Send(protocol.Notify{Code: protocol.NotifyCaptchaWrong}.Encode())
		r.auditFor(sess, "captcha_wrong", "", 0, 0, "yanlış kod")
	}
}

// captchaTimeout — 60 saniyədə cavab yoxdur → kick (TDD §1).
func (r *Room) captchaTimeout(sess SessionRef, pl *playerEnt) {
	r.auditFor(sess, "captcha_timeout", "", 0, 0, "bot şübhəsi ilə atıldı")
	sess.Kick(protocol.FailProtocol, "captcha cavabı verilmədi — bot şübhəsi")
}

// ---------------------------------------------------------------------------
// Mute (TDD §3)
// ---------------------------------------------------------------------------

// mutedUntil — oyunçunun mute bitmə vaxtı (aktiv deyilsə zero).
func (m *Manager) mutedUntil(userID int64) time.Time {
	m.mutedMu.Lock()
	defer m.mutedMu.Unlock()
	until, ok := m.muted[userID]
	if !ok {
		return time.Time{}
	}
	if !until.After(time.Now()) {
		delete(m.muted, userID) // müddəti bitib — best-effort təmizlik
		return time.Time{}
	}
	return until
}

// setMute — müsbət müddət = mute, mənfi/zero = ləğv.
func (m *Manager) setMute(userID int64, d time.Duration) {
	m.mutedMu.Lock()
	defer m.mutedMu.Unlock()
	if d <= 0 {
		delete(m.muted, userID)
		return
	}
	m.muted[userID] = time.Now().Add(d)
}

// ---------------------------------------------------------------------------
// RBAC + admin əmrləri (TDD §3)
// ---------------------------------------------------------------------------

// ParseDuration — "30m", "2h", "7d", "perm" formatlarını oxuyur.
func ParseBanDuration(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "perm" || s == "permanent" || s == "qalici" {
		return 0, true // qalıcı
	}
	unit := s[len(s)-1]
	numStr := s[:len(s)-1]
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return 0, false
	}
	switch unit {
	case 's':
		return time.Duration(n) * time.Second, true
	case 'm':
		return time.Duration(n) * time.Minute, true
	case 'h':
		return time.Duration(n) * time.Hour, true
	case 'd':
		return time.Duration(n) * 24 * time.Hour, true
	case 'w':
		return time.Duration(n) * 7 * 24 * time.Hour, true
	}
	return 0, false
}

// findOnline — bütün room-larda ad ilə onlayn oyunçu axtarır (sessIdx
// üzərindən — thread-safe; Room daxilinə toxunmur).
func (m *Manager) findOnline(name string) (info sessInfo, ok bool) {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	for _, si := range m.sessIdx {
		if strings.EqualFold(si.Name, name) {
			return *si, true
		}
	}
	return sessInfo{}, false
}

// sysChatRef — sessiyaya birbaşa sistem mesajı (otaq aktyoru xaricindən).
func sysChatRef(ref SessionRef, text string) {
	ref.Send(protocol.ChatMsg{Text: text, Kind: protocol.ChatSystem}.Encode())
}

// adminCommand — /ban /unban /mute /unmute /kick /tp /invisible
// /spawnitem /reload /maintenance /setrole (TDD Part 5 §3).
func (r *Room) adminCommand(sess SessionRef, pl *playerEnt, fields []string) bool {
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/ban":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /ban <oyunçu> [səbəb] [müddət: 30m/2h/7d/perm]")
			return true
		}
		name := fields[1]
		reason := "səbəb göstərilməyib"
		dur := time.Duration(0) // qalıcı
		if len(fields) >= 3 {
			reason = strings.Join(fields[2:len(fields)-1], " ")
			if len(fields) >= 4 {
				if d, ok := ParseBanDuration(fields[len(fields)-1]); ok {
					dur = d
				} else {
					reason = strings.Join(fields[2:], " ")
				}
			} else {
				reason = fields[2]
			}
		}
		r.adminBan(sess, pl, name, reason, dur)
	case "/unban":
		if !r.requireRole(sess, pl, protocol.RoleAdmin) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /unban <oyunçu>")
			return true
		}
		r.adminUnban(sess, fields[1])
	case "/mute":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /mute <oyunçu> [müddət: 10m]")
			return true
		}
		dur := 10 * time.Minute
		if len(fields) >= 3 {
			if d, ok := ParseBanDuration(fields[2]); ok && d > 0 {
				dur = d
			}
		}
		r.adminMute(sess, fields[1], dur)
	case "/unmute":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /unmute <oyunçu>")
			return true
		}
		if info, ok := r.mgr.findOnline(fields[1]); ok {
			r.mgr.setMute(info.UserID, 0)
			sysChatRef(info.Ref, "mute ləğv edildi")
			r.auditFor(sess, "unmute", info.Name, 0, 0, "")
			r.sysChat(sess, info.Name+" unmute edildi")
		} else {
			r.sysChat(sess, fields[1]+" onlayn deyil")
		}
	case "/kick":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /kick <oyunçu>")
			return true
		}
		if info, ok := r.mgr.findOnline(fields[1]); ok {
			if info.Role >= pl.role && pl.role < protocol.RoleDeveloper {
				r.sysChat(sess, "eyni/və ya daha yüksək rollu oyunçunu ata bilməzsiniz")
				return true
			}
			r.auditFor(sess, "kick", info.Name, 0, 0, "moderator əmri")
			info.Ref.Kick(protocol.FailProtocol, "moderator tərəfindən serverdən atıldınız")
			r.sysChat(sess, info.Name+" atıldı")
		} else {
			r.sysChat(sess, fields[1]+" onlayn deyil")
		}
	case "/tp":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /tp <oyunçu | dünya-adı>")
			return true
		}
		r.adminTeleport(sess, pl, fields[1])
	case "/invisible":
		if !r.requireRole(sess, pl, protocol.RoleModerator) {
			return true
		}
		pl.invisible = !pl.invisible
		r.mgr.sessSetInvisible(sess.ID(), pl.invisible)
		r.auditFor(sess, "invisible", "", 0, 0, fmt.Sprintf("görünməzlik: %v", pl.invisible))
		if pl.invisible {
			r.sysChat(sess, "🕶 görünməzsiz — adi oyunçular sizi görmür (/invisible ilə qayıdın)")
		} else {
			r.sysChat(sess, "👁 yenidən görünürsünüz")
		}
	case "/spawnitem":
		if !r.requireRole(sess, pl, protocol.RoleAdmin) {
			return true
		}
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /spawnitem <itemID> [say]")
			return true
		}
		item, err := strconv.Atoi(fields[1])
		if err != nil || item <= 0 || item > 65535 {
			r.sysChat(sess, "yanlış item id")
			return true
		}
		count := 1
		if len(fields) >= 3 {
			if c, err := strconv.Atoi(fields[2]); err == nil && c > 0 && c <= 200 {
				count = c
			}
		}
		r.adminSpawnItem(sess, pl, uint16(item), uint16(count))
	case "/reload":
		if !r.requireRole(sess, pl, protocol.RoleAdmin) {
			return true
		}
		if err := r.mgr.ReloadItems(); err != nil {
			r.sysChat(sess, "reload alınmadı: "+err.Error())
		} else {
			r.sysChat(sess, fmt.Sprintf("✅ item DB yenidən yükləndi (%d item)", r.mgr.db.Count()))
			r.auditFor(sess, "reload", "", 0, 0, "item DB hot-reload")
		}
	case "/maintenance":
		if !r.requireRole(sess, pl, protocol.RoleAdmin) {
			return true
		}
		if len(fields) < 2 || (fields[1] != "on" && fields[1] != "off") {
			r.sysChat(sess, "istifadə: /maintenance on|off")
			return true
		}
		r.mgr.SetMaintenance(fields[1] == "on")
		r.auditFor(sess, "maintenance", "", 0, 0, fields[1])
	case "/setrole":
		if !r.requireRole(sess, pl, protocol.RoleDeveloper) {
			return true
		}
		if len(fields) < 3 {
			r.sysChat(sess, "istifadə: /setrole <oyunçu> <0-4>")
			return true
		}
		role, err := strconv.Atoi(fields[2])
		if err != nil || role < 0 || role > 4 {
			r.sysChat(sess, "rol 0-4 aralığında olmalıdır")
			return true
		}
		r.adminSetRole(sess, fields[1], role)
	default:
		return false // adi komanda — Part 4 prosessoruna qaytar
	}
	return true
}

// requireRole — rolu yoxlayır; çatışmırsa rədd bildirişi göndərir.
func (r *Room) requireRole(sess SessionRef, pl *playerEnt, min byte) bool {
	if pl.role < min {
		sess.Send(protocol.Notify{Code: protocol.NotifyNoPermission}.Encode())
		r.auditFor(sess, "permission_denied", "", 0, 0,
			fmt.Sprintf("tələb: rol>=%d, cari: %d", min, pl.role))
		return false
	}
	return true
}

// adminBan — hesab + HWID banı, onlayn sessiyaları atır (TDD §3 + milestone).
func (r *Room) adminBan(sess SessionRef, pl *playerEnt, name, reason string, dur time.Duration) {
	m := r.mgr
	if m.users == nil || m.bans == nil {
		r.sysChat(sess, "ban üçün store konfiqurasiya edilməyib")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u, err := m.users.UserByName(ctx, strings.ToLower(name))
	if err != nil {
		r.sysChat(sess, name+" adlı hesab tapılmadı")
		return
	}
	until := time.Time{}
	if dur > 0 {
		until = time.Now().Add(dur)
	}
	if ab, ok := m.users.(store.AccountBanner); ok {
		if err := ab.BanAccount(ctx, u.ID, until, reason, sess.Username()); err != nil {
			r.sysChat(sess, "ban yazıla bilmədi: "+err.Error())
			return
		}
	}
	// HWID banı: cihazdan yeni hesab açmaq da mümkün olmasın (milestone!)
	hwid := u.LastHWID
	if info, ok := m.findOnline(name); ok {
		hwid = info.Ref.HWID()
		info.Ref.Kick(protocol.FailDeviceBanned, "hesabınız banlandı: "+reason)
	}
	if hwid != "" {
		_ = m.bans.BanHWID(ctx, hwid, reason, sess.Username())
	}
	detail := "qalıcı"
	if dur > 0 {
		detail = dur.String()
	}
	r.auditFor(sess, "ban", name, 0, 0, fmt.Sprintf("səbəb: %s (%s)", reason, detail))
	m.alertStaff(fmt.Sprintf("🔨 %s %s-i banladı (%s): %s", sess.Username(), name, detail, reason))
	r.sysChat(sess, "✅ "+name+" banlandı ("+detail+")")
}

// adminUnban — hesab + HWID banını ləğv edir.
func (r *Room) adminUnban(sess SessionRef, name string) {
	m := r.mgr
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u, err := m.users.UserByName(ctx, strings.ToLower(name))
	if err != nil {
		r.sysChat(sess, name+" adlı hesab tapılmadı")
		return
	}
	if ab, ok := m.users.(store.AccountBanner); ok {
		_ = ab.UnbanAccount(ctx, u.ID)
	}
	if lookup, ok := m.users.(store.HWIDLookup); ok && m.bans != nil {
		if hwid, err := lookup.HWIDOfUser(ctx, name); err == nil && hwid != "" {
			_ = m.bans.UnbanHWID(ctx, hwid)
		}
	}
	r.auditFor(sess, "unban", name, 0, 0, "")
	r.sysChat(sess, "✅ "+name+" banı ləğv edildi")
}

// adminMute — onlayn oyunçunun chatını müddətli bağlayır.
func (r *Room) adminMute(sess SessionRef, name string, dur time.Duration) {
	if info, ok := r.mgr.findOnline(name); ok {
		if info.Role >= protocol.RoleModerator {
			r.sysChat(sess, "heyət üzvlərini mute edə bilməzsiniz")
			return
		}
		r.mgr.setMute(info.UserID, dur)
		r.mgr.mutesIssued.Add(1)
		sysChatRef(info.Ref, "🔇 siz mute-ləndiniz ("+dur.String()+")")
		r.auditFor(sess, "mute", info.Name, 0, 0, dur.String())
		r.sysChat(sess, "✅ "+info.Name+" mute-ləndi ("+dur.String()+")")
	} else {
		r.sysChat(sess, name+" onlayn deyil")
	}
}

// adminTeleport — oyunçunun yanına (eyni/başqa dünya) və ya dünyaya.
func (r *Room) adminTeleport(sess SessionRef, pl *playerEnt, target string) {
	if info, ok := r.mgr.findOnline(target); ok {
		if info.World == r.name {
			// eyni otaq: hədəfin mövqeyini öz aktyorumuzda oxuyuruq (təhlükəsiz)
			if tp := r.players[info.Ref.ID()]; tp != nil {
				pl.state.X = tp.state.X
				pl.state.Y = tp.state.Y - 34 // hədəfin üstündə dayan
				pl.state.VX, pl.state.VY = 0, 0
				r.auditFor(sess, "tp", info.Name, 0, 0, "eyni dünya")
				r.sysChat(sess, "→ "+info.Name+" yanına teleport olundunuz")
				return
			}
		}
		// başqa dünya: keçid (spawn hədəf dünyanın qapısında)
		r.auditFor(sess, "tp", info.Name, 0, 0, "dünya: "+info.World)
		r.mgr.SwitchPlayer(r, sess, info.World, "")
		r.sysChat(sess, "→ "+info.World+" dünyasına keçildi ("+info.Name+")")
		return
	}
	// oyunçu deyil → dünya adı kimi yoxla
	if !validWorldNameShape(target) {
		r.sysChat(sess, target+" nə onlayn oyunçudur, nə dünya adı")
		return
	}
	r.auditFor(sess, "tp", "", 0, 0, "dünya: "+target)
	r.sysChat(sess, "→ "+target+" dünyasına teleport olunursunuz")
	r.mgr.SwitchPlayer(r, sess, target, "")
}

// adminSpawnItem — test üçün əşya yarat (yalnız Admin+, TDD §3).
func (r *Room) adminSpawnItem(sess SessionRef, pl *playerEnt, item, count uint16) {
	if r.mgr.db.Get(item) == nil {
		r.sysChat(sess, "belə item yoxdur")
		return
	}
	added, leftover := pl.inv.AddItem(r.mgr.db, item, count)
	pl.invDirty = true
	r.sendInventory(sess, pl)
	if leftover > 0 {
		r.spawnDrop(item, leftover, pl.state.X, pl.state.Y-20)
	}
	r.auditFor(sess, "spawnitem", "", int(item), int(added), "admin əmri")
	r.sysChat(sess, fmt.Sprintf("✅ %s ×%d yaradıldı", r.mgr.db.ItemName(item), added))
	r.checkWealth(sess, pl)
}

// adminSetRole — Developer: istifadəçinin rolunu dəyişir (canlı).
func (r *Room) adminSetRole(sess SessionRef, name string, role int) {
	m := r.mgr
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u, err := m.users.UserByName(ctx, strings.ToLower(name))
	if err != nil {
		r.sysChat(sess, name+" tapılmadı")
		return
	}
	if rs, ok := m.users.(store.RoleSetter); ok {
		if err := rs.SetRole(ctx, u.ID, role); err != nil {
			r.sysChat(sess, "rol yazıla bilmədi")
			return
		}
	} else {
		r.sysChat(sess, "store rol dəyişməyini dəstəkləmir")
		return
	}
	// onlayn oynaya canlı tətbiq et: sessIdx-i yenilə, sonra hər otağa
	// role-update eventi göndər (aktyor daxilində playerEnt.role dəyişir)
	m.sessMu.Lock()
	var targets []SessionRef
	for _, si := range m.sessIdx {
		if si.UserID == u.ID {
			si.Role = byte(role)
			targets = append(targets, si.Ref)
		}
	}
	m.sessMu.Unlock()
	for _, ref := range targets {
		sysChatRef(ref, "rolunuz dəyişdirildi: "+protocol.RoleName(byte(role)))
		if room := m.roomOfSession(ref); room != nil {
			room.push(event{kind: evSetRole, sess: ref, role: byte(role)})
		}
	}
	r.auditFor(sess, "setrole", name, 0, role, protocol.RoleName(byte(role)))
	r.sysChat(sess, "✅ "+name+" → "+protocol.RoleName(byte(role)))
}

// roomOfSession — sessiyanın hazırda hansı room-da olduğunu tapır.
func (m *Manager) roomOfSession(sess SessionRef) *Room {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if r, ok := m.rooms[m.sessWorld(sess)]; ok {
		return r
	}
	return nil
}

// sessWorld — sessiyanın cari dünyası (sessIdx).
func (m *Manager) sessWorld(sess SessionRef) string {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	if si, ok := m.sessIdx[sess.ID()]; ok {
		return si.World
	}
	return ""
}

// ---------------------------------------------------------------------------
// Wealth alert (TDD §4) — "SUSPICIOUS ITEM WEALTH ALERT"
// ---------------------------------------------------------------------------

// checkWealth — inventarda həddində artıq eyni item aşkarlanarsa
// audit + staff broadcast (hər item üçün bir dəfə, sessiya müddətincə).
func (r *Room) checkWealth(sess SessionRef, pl *playerEnt) {
	cfg := r.mgr.antibotSnapshot()
	if cfg.WealthAlert <= 0 || pl.inv == nil {
		return
	}
	if pl.wealthAlerted == nil {
		pl.wealthAlerted = map[uint16]bool{}
	}
	for _, s := range pl.inv.Slots() {
		total := int(pl.inv.Count(s.Item))
		if total >= cfg.WealthAlert && !pl.wealthAlerted[s.Item] {
			pl.wealthAlerted[s.Item] = true
			r.mgr.wealthAlerts.Add(1)
			name := r.mgr.db.ItemName(s.Item)
			msg := fmt.Sprintf("🚨 SUSPICIOUS ITEM WEALTH ALERT: %s — %d× %s (id %d)",
				pl.name, total, name, s.Item)
			r.mgr.alertStaff(msg)
			r.auditFor(sess, "wealth_alert", pl.name, int(s.Item), total, name)
			r.log.Warn("SUSPICIOUS ITEM WEALTH ALERT", "user", pl.name,
				"item", name, "count", total)
		}
	}
}

// ---------------------------------------------------------------------------
// Maintenance (TDD §5)
// ---------------------------------------------------------------------------

// SetMaintenance — texniki fasilə rejimini açır/bağlayır. Açılarkən bütün
// adi oyunçular zərif şəkildə (dünyaları save olunduqdan sonra) atılır.
func (m *Manager) SetMaintenance(on bool) {
	m.maint.Store(on)
	if !on {
		m.log.Info("maintenance rejimi bağlandı")
		return
	}
	m.log.Warn("MAINTENANCE rejimi AKTİV — adi oyunçular çıxarılır")
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		r.push(event{kind: evMaintenance})
	}
	m.alertStaff("🛠 TEXNİKİ FASİLƏ rejimi aktivdir — yalnız heyət qalır")
}

// Maintenance — rejimin vəziyyəti.
func (m *Manager) Maintenance() bool { return m.maint.Load() }

// maintenanceKick — otaq aktyorunda: save + adi oyunçuları zərif çıxar.
func (r *Room) maintenanceKick() {
	r.forceSave() // dünyaları dərhal yadda saxla (zərər görməsinlər)
	for id, s := range r.sessions {
		pl := r.players[id]
		if pl == nil {
			continue
		}
		if pl.role >= protocol.RoleModerator {
			r.sysChat(s, "🛠 texniki fasilə: adi oyunçular çıxarıldı")
			continue
		}
		r.mgr.audit(store.AuditEntry{Event: "maintenance_kick", Actor: pl.name,
			IP: sessIP(s), HWID: s.HWID()})
		s.Kick(protocol.FailMaintenance, "texniki fasilə — dünyanız yadda saxlanıldı, tezliklə qayıdın")
	}
}

// ---------------------------------------------------------------------------
// Hot-reload (TDD §5)
// ---------------------------------------------------------------------------

// ReloadItems — item DB-ni diskdən yenidən yükləyir və MÖVCUD ItemDB
// obyektinin məzmununu atomik (write lock altında) dəyişdirir — otaqlar
// eyni pointer-i saxladığı üçün heç bir bağlantı pozulmur.
func (m *Manager) ReloadItems() error {
	if m.opts.ItemsFile == "" {
		return fmt.Errorf("ITEMS_FILE konfiqurasiya edilməyib")
	}
	fresh, err := LoadItemDBFile(m.opts.ItemsFile)
	if err != nil {
		return err
	}
	m.mu.RLock()
	db := m.db
	m.mu.RUnlock()
	db.SwapFrom(fresh)
	m.log.Info("item DB hot-reload tamamlandı", "file", m.opts.ItemsFile, "items", db.Count())
	return nil
}

// ---------------------------------------------------------------------------
// Part 5 statistikası (status paneli)
// ---------------------------------------------------------------------------

// Part5Stats — anti-bot/audit sayacları.
func (m *Manager) Part5Stats() (captchas, botSuspects, wealthAlerts, mutes, ipBans int64) {
	return m.captchasIssued.Load(), m.botSuspects.Load(),
		m.wealthAlerts.Load(), m.mutesIssued.Load(), m.ipBans.Load()
}
