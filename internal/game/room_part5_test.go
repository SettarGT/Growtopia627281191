package game

// Part 5 unit testləri (TDD §1-§5): anti-bot interval analizi + captcha,
// auto-farm, RBAC qapıları, mute, ban, invisible, wealth alert, maintenance,
// hot-reload, audit ring.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"context"
	"log/slog"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// newTestRoomPart5 — Part 5 test fiksieri: kiçik hədlərlə anti-bot config.
func newTestRoomPart5(t *testing.T) (*Manager, *Room, *fakeSess, *fakeSess, *fakeSess) {
	t.Helper()
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	m := NewManager(fs, fs, logger, Options{SimRate: 30, SnapshotEvery: 1, SaveInterval: time.Hour, UnloadAfter: time.Hour})
	m.SetAdminDeps(fs, fs, fs)
	m.SetAntiBot(AntiBotConfig{
		SameIntervalHits: 3,
		FarmWindow:       2 * time.Second,
		CaptchaTimeout:   2 * time.Second,
		WealthAlert:      100,
	})
	world := NewDefaultWorld("start", m.db)
	room := newRoom(m, world)
	m.mu.Lock()
	m.rooms[world.Name] = room
	m.mu.Unlock()
	player := &fakeSess{id: 201, uid: 1, name: "Oyuncu", hwid: "hw-player"}
	mod := &fakeSess{id: 202, uid: 2, name: "Moder", role: protocol.RoleModerator, hwid: "hw-mod"}
	admin := &fakeSess{id: 203, uid: 3, name: "Admin", role: protocol.RoleAdmin, hwid: "hw-admin"}
	player.SetRoom(room)
	mod.SetRoom(room)
	admin.SetRoom(room)
	return m, room, player, mod, admin
}

// say — chat cooldown-unu sıfırlayıb mesajı göndərir (test sürətləndirici).
func say(r *Room, sess SessionRef, text string) {
	if pl := r.players[sess.ID()]; pl != nil {
		pl.lastChat = time.Now().Add(-time.Hour)
	}
	r.chat(sess, protocol.Chat{SessionID: sess.ID(), Text: text})
}

// lastChatText — sessiyanın aldığı son sistem chat mətni.
func lastChatText(f *fakeSess) string {
	var last string
	for _, b := range f.out {
		if len(b) > 0 && b[0] == protocol.S2CChat {
			if cm, err := protocol.DecodeChatMsg(b); err == nil {
				last = cm.Text
			}
		}
	}
	return last
}

// hasNotify — sessiya bu notify kodunu alıbmı?
func hasNotify(f *fakeSess, code byte) bool {
	for _, b := range f.out {
		if len(b) > 1 && b[0] == protocol.S2CNotify && b[1] == code {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// §1 Anti-bot: interval analizi → captcha → düzgün cavab → azadlıq
// ---------------------------------------------------------------------------

func TestPart5BotSuspectIntervalCaptcha(t *testing.T) {
	m, r, player, _, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	pl := r.players[player.id]
	player.clear()

	// auto-clicker: tam olaraq eyni 500ms interval (bot imzası)
	base := time.Now()
	for i := 0; i < 4; i++ {
		r.antibotOnPunch(player, pl, 10, 20, base.Add(time.Duration(i)*500*time.Millisecond))
	}
	// 3 eyni intervaldan sonra captcha gəlməlidir (SameIntervalHits=3)
	if !player.has(protocol.S2CCaptcha) {
		t.Fatal("eyni-ms intervaldan sonra CAPTCHA paketi gəlməlidir")
	}
	cap, err := protocol.DecodeCaptcha(player.lastOf(protocol.S2CCaptcha))
	if err != nil {
		t.Fatal(err)
	}
	if len(cap.Code) != 3 {
		t.Fatalf("captcha 3 rəqəmli olmalıdır: %q", cap.Code)
	}
	if cap.Seconds != 2 {
		t.Fatalf("captcha timeout konfiqurasiyadan gəlməlidir: %d", cap.Seconds)
	}
	if m.botSuspects.Load() != 1 {
		t.Fatalf("bot suspect sayğacı: %d", m.botSuspects.Load())
	}

	// oyunçu DONDRULUB: input maskı sıfırlanır
	if !pl.frozenUntil.After(base) {
		t.Fatal("bot-suspect dondurulmalıdır")
	}

	// yanlış cavab → NotifyCaptchaWrong, hələ dondurulub
	player.clear()
	r.captchaAnswer(player, protocol.CaptchaAnswer{SessionID: player.id, Code: "000-wrong"})
	if !hasNotify(player, protocol.NotifyCaptchaWrong) {
		t.Fatal("yanlış cavab → NotifyCaptchaWrong")
	}

	// düzgün cavab → azadlıq
	r.captchaAnswer(player, protocol.CaptchaAnswer{SessionID: player.id, Code: cap.Code})
	if !pl.frozenUntil.IsZero() || !pl.captchaExpires.IsZero() {
		t.Fatal("düzgün cavabdan sonra dondurma qalxdırılmalıdır")
	}
	if !strings.Contains(lastChatText(player), "təsdiqləndiniz") {
		t.Fatalf("uğur mesajı: %q", lastChatText(player))
	}
}

// insan intervalları (jitter) captcha TETİKLEMƏMƏLİDIR
func TestPart5HumanJitterNoCaptcha(t *testing.T) {
	_, r, player, _, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	pl := r.players[player.id]
	player.clear()

	// HƏR PUNCH FƏRQLİ XANA — auto-farm izi yoxdur, yalnız interval analiz
	// (test izolyasiyası: farm window ayrıca test olunur)
	base := time.Now()
	jitter := []time.Duration{0, 505, 1011, 1520, 2034, 2541, 3050, 3556}
	for i, j := range jitter {
		r.antibotOnPunch(player, pl, 10+i, 20, base.Add(j*time.Millisecond))
	}
	if player.has(protocol.S2CCaptcha) {
		t.Fatal("insan jitter-i captcha tetiklememəlidir")
	}
}

// captcha vaxtı bitəndə kick
func TestPart5CaptchaTimeoutKick(t *testing.T) {
	_, r, player, _, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	pl := r.players[player.id]
	now := time.Now()
	r.triggerCaptcha(player, pl, 0, now)
	player.clear()

	// vaxtı keçdi → simulate() kick edir
	pl.captchaExpires = time.Now().Add(-time.Second)
	r.simulate()
	if !player.kicked {
		t.Fatal("captcha vaxtı bitəndə oyunçu atılmalıdır")
	}
	if !strings.Contains(player.kickMsg, "bot") {
		t.Fatalf("kick səbəbi bot şübhəsi olmalıdır: %q", player.kickMsg)
	}
}

// auto-farm: eyni xanada dalbadal əməliyyat → captcha (reason=1)
func TestPart5AutoFarmCaptcha(t *testing.T) {
	_, r, player, _, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	pl := r.players[player.id]
	player.clear()

	base := time.Now()
	// eyni xanada FarmWindow-dan uzun dalbadal place (müxtəlif interval —
	// interval analizi tetiklenməsin)
	for i := 0; i < 5; i++ {
		r.antibotOnPlace(player, pl, 12, 15, base.Add(time.Duration(i)*600*time.Millisecond))
	}
	// FarmWindow=2s → 5×600ms = 3s kifayət edir
	if !player.has(protocol.S2CCaptcha) {
		t.Fatal("auto-farm (eyni xana) captcha tetikləməlidir")
	}
	cap, _ := protocol.DecodeCaptcha(player.lastOf(protocol.S2CCaptcha))
	if cap.Reason != 1 {
		t.Fatalf("auto-farm səbəbi reason=1 olmalıdır: %d", cap.Reason)
	}
}

// ---------------------------------------------------------------------------
// §3 RBAC: icazə qapıları + admin əmrləri
// ---------------------------------------------------------------------------

func TestPart5RBACGates(t *testing.T) {
	_, r, player, mod, admin := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")
	r.joinAt(admin, "")

	// adi oyunçu /spawnitem → rədd
	player.clear()
	say(r, player, "/spawnitem 1 5")
	if !hasNotify(player, protocol.NotifyNoPermission) {
		t.Fatal("adi oyunçuya /spawnitem rədd edilməlidir")
	}
	// moderator da (yalnız Admin+) /spawnitem → rədd
	mod.clear()
	say(r, mod, "/spawnitem 1 5")
	if !hasNotify(mod, protocol.NotifyNoPermission) {
		t.Fatal("moderatordan aşağı rollara /spawnitem rədd (Admin+ əmridir)")
	}
	// admin → uğur
	admin.clear()
	adminPl := r.players[admin.id]
	adminPl.inv = NewInventory(r.mgr.db.MaxSlots())
	say(r, admin, "/spawnitem 1 5")
	if got := adminPl.inv.Count(1); got != 5 {
		t.Fatalf("admin /spawnitem işləməlidir: %d", got)
	}
	if !admin.has(protocol.S2CInventory) {
		t.Fatal("spawnitem-dən sonra inventar paketi gəlməlidir")
	}
}

func TestPart5Mute(t *testing.T) {
	_, r, player, mod, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")

	// moderator mute edir (qısa müddət)
	mod.clear()
	say(r, mod, "/mute Oyuncu 60s")
	if !strings.Contains(lastChatText(mod), "mute-ləndi") {
		t.Fatalf("mute təsdiqi: %q", lastChatText(mod))
	}

	// mute-li oyunçu chat yazır → NotifyMuted
	player.clear()
	say(r, player, "salam")
	if !hasNotify(player, protocol.NotifyMuted) {
		t.Fatal("mute-li oyunçu chatda yaza bilməməlidir")
	}

	// unmute → chat açılır
	say(r, mod, "/unmute Oyuncu")
	player.clear()
	say(r, player, "salam")
	if hasNotify(player, protocol.NotifyMuted) {
		t.Fatal("unmute-dən sonra chat açılmalıdır")
	}
}

func TestPart5BanAccountAndHWID(t *testing.T) {
	m, r, player, mod, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")
	// hədəfin hesabı store-da mövcud olmalıdır (fakeSess yalnız sessiyadır)
	if _, err := m.users.CreateUser(context.Background(), "oyuncu", "x"); err != nil {
		t.Fatal(err)
	}

	mod.clear()
	say(r, mod, "/ban Oyuncu çekilik 60m")

	// hədəf atılıb
	if !player.kicked {
		t.Fatal("ban olunan oyunçu atılmalıdır")
	}
	// hesab banlandı
	ctx := context.Background()
	u, err := m.users.UserByName(ctx, "oyuncu")
	if err != nil {
		t.Fatal(err)
	}
	if u.BannedUntil == nil {
		t.Fatal("hesab banı qeydə alınmalıdır")
	}
	if !strings.Contains(u.BanReason, "çekilik") {
		t.Fatalf("ban səbəbi: %q", u.BanReason)
	}
	// HWID banı — yeni hesab açsa da eyni cihaz girə bilməz
	if reason, banned, _ := m.bans.BannedHWID(ctx, "hw-player"); !banned {
		t.Fatalf("HWID banlanmalıdır (reason=%q)", reason)
	}
	// audit qeydi
	found := false
	for _, e := range m.RecentAudit(50) {
		if e.Event == "ban" && e.Target == "Oyuncu" {
			found = true
		}
	}
	if !found {
		t.Fatal("ban audit log-a düşməlidir")
	}
}

func TestPart5Invisible(t *testing.T) {
	_, r, player, mod, admin := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")
	r.joinAt(admin, "")

	// admin görünməz olur
	say(r, admin, "/invisible")

	// adi oyunçunun snapshot-ında admin YOXDUR
	player.clear()
	r.sendSnapshots()
	snap, err := protocol.DecodeSnapshot(player.lastOf(protocol.S2CSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range snap.Entities {
		if e.ID == admin.id {
			t.Fatal("görünməz admin adi oyunçunun snapshot-ına düşməməlidir")
		}
	}

	// heyət (moderator) görünməz admini GÖRÜR — gizli izləmə imkanı
	mod.clear()
	r.sendSnapshots()
	snap, err = protocol.DecodeSnapshot(mod.lastOf(protocol.S2CSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	staffSees := false
	for _, e := range snap.Entities {
		if e.ID == admin.id {
			staffSees = true
		}
	}
	if !staffSees {
		t.Fatal("moderator görünməz admini görməlidir (gizli izləmə)")
	}

	// /find adi oyunçu üçün gizlədilir, heyət üçün görünür
	if _, ok := r.mgr.findPlayer("Admin"); ok {
		t.Fatal("görünməz admin adi axtarışda gizlənməlidir")
	}
	if info, ok := r.mgr.findOnline("Admin"); !ok || !info.Invisible {
		t.Fatal("heyət (findOnline) görünməz admini tapmalıdır")
	}
}

func TestPart5Teleport(t *testing.T) {
	_, r, player, mod, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")
	playerPl := r.players[player.id]
	playerPl.state.X, playerPl.state.Y = 500, 700

	mod.clear()
	say(r, mod, "/tp Oyuncu")
	modPl := r.players[mod.id]
	if int(modPl.state.X) != 500 {
		t.Fatalf("moderator hədəfin yanına teleport olmalıdır: %f", modPl.state.X)
	}
}

// ---------------------------------------------------------------------------
// §4 Wealth alert
// ---------------------------------------------------------------------------

func TestPart5WealthAlert(t *testing.T) {
	m, r, _, mod, admin := newTestRoomPart5(t)
	r.joinAt(mod, "") // staff = moderator (alert-i görən)
	r.joinAt(admin, "")
	adminPl := r.players[admin.id]
	adminPl.inv = NewInventory(r.mgr.db.MaxSlots())

	admin.clear()
	// WealthAlert=100: 99 ədəd hələ tetiklemir
	say(r, admin, "/spawnitem 20 99")
	if m.wealthAlerts.Load() != 0 {
		t.Fatal("həddən az → hələ alert yoxdur")
	}
	admin.clear()
	// +1 → 100-ə çatır → SUSPICIOUS alert
	say(r, admin, "/spawnitem 20 1")
	if m.wealthAlerts.Load() != 1 {
		t.Fatalf("hədd aşılında WEALTH ALERT: %d", m.wealthAlerts.Load())
	}
	// moderator (staff) broadcast-i alır
	alertSeen := false
	for _, b := range mod.out {
		if len(b) > 0 && b[0] == protocol.S2CChat {
			if cm, err := protocol.DecodeChatMsg(b); err == nil && strings.Contains(cm.Text, "SUSPICIOUS ITEM WEALTH") {
				alertSeen = true
			}
		}
	}
	if !alertSeen {
		// alert aktyor queue-sundadır (evStaffAlert) — test aktyoru işlətmədiyi
		// üçün handle()-i əl ilə çağırırıq
		r.handleStaffAlerts()
		alertSeen = false
		for _, b := range mod.out {
			if len(b) > 0 && b[0] == protocol.S2CChat {
				if cm, err := protocol.DecodeChatMsg(b); err == nil && strings.Contains(cm.Text, "SUSPICIOUS ITEM WEALTH") {
					alertSeen = true
				}
			}
		}
		if !alertSeen {
			t.Fatal("staff SUSPICIOUS ITEM WEALTH ALERT mesajı almalıdır")
		}
	}
	// audit-də qeyd
	found := false
	for _, e := range m.RecentAudit(50) {
		if e.Event == "wealth_alert" {
			found = true
		}
	}
	if !found {
		t.Fatal("wealth alert audit log-a düşməlidir")
	}
}

// ---------------------------------------------------------------------------
// §5 Maintenance + hot-reload
// ---------------------------------------------------------------------------

func TestPart5Maintenance(t *testing.T) {
	m, r, player, mod, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	r.joinAt(mod, "")

	// maintenance açılır → otaqdakı adi oyunçu zərif çıxarılır
	m.SetMaintenance(true)
	r.maintenanceKick()
	if !player.kicked {
		t.Fatal("texniki fasilədə adi oyunçu atılmalıdır")
	}
	if mod.kicked {
		t.Fatal("moderator qalmalıdır")
	}

	// yeni adi login rədd
	fresh := &fakeSess{id: 210, uid: 9, name: "Yeni"}
	fresh.SetRoom(r)
	if _, err := m.Join("start", fresh); err != ErrMaintenance {
		t.Fatalf("maintenance-də adi login rədd: %v", err)
	}
	// moderator keçir
	mod2 := &fakeSess{id: 211, uid: 10, name: "Mod2", role: protocol.RoleModerator}
	mod2.SetRoom(r)
	if _, err := m.Join("start", mod2); err != nil {
		t.Fatalf("maintenance-də moderator keçməlidir: %v", err)
	}

	// bağlanır → oyunçu yenidən keçə bilir
	m.SetMaintenance(false)
	fresh2 := &fakeSess{id: 212, uid: 11, name: "Yeni2"}
	fresh2.SetRoom(r)
	if _, err := m.Join("start", fresh2); err != nil {
		t.Fatalf("maintenance bağlandıqdan sonra login açılır: %v", err)
	}
}

func TestPart5HotReload(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "items.json")
	base := `{"version":2,"max_slots":16,"items":[{"id":1,"name":"Torpaq","type":"block","max_stack":200,"hits":1},{"id":20,"name":"World Lock","type":"lock","max_stack":200,"hits":3}],"store":{"20":2000},"broadcast_cost":50}`
	if err := os.WriteFile(itemsPath, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	fs, _ := store.NewFileStore(dir)
	m := NewManager(fs, fs, logger, Options{SimRate: 30, SnapshotEvery: 1,
		SaveInterval: time.Hour, UnloadAfter: time.Hour, ItemsFile: itemsPath})

	if price, _ := m.db.StorePrice(20); price != 2000 {
		t.Fatalf("başlanğıc qiymət 2000: %d", price)
	}

	// qiyməti diskdə dəyiş → /reload → RAM-da yenilənir
	fresh := strings.Replace(base, `"20":2000`, `"20":500`, 1)
	if err := os.WriteFile(itemsPath, []byte(fresh), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.ReloadItems(); err != nil {
		t.Fatal(err)
	}
	if price, _ := m.db.StorePrice(20); price != 500 {
		t.Fatalf("hot-reload-dan sonra qiymət 500 olmalıdır: %d", price)
	}
}

// ---------------------------------------------------------------------------
// §4 audit ring: drop → qeyd
// ---------------------------------------------------------------------------

func TestPart5AuditDrop(t *testing.T) {
	m, r, player, _, _ := newTestRoomPart5(t)
	r.joinAt(player, "")
	pl := r.players[player.id]
	pl.inv = NewInventory(m.db.MaxSlots())
	pl.inv.AddItem(m.db, 1, 50)

	r.dropItem(player, protocol.DropItem{SessionID: player.id, ItemID: 1, Count: 5})
	found := false
	for _, e := range m.RecentAudit(50) {
		if e.Event == "drop" && e.Actor == "Oyuncu" && e.ItemID == 1 {
			found = true
		}
	}
	if !found {
		t.Fatal("drop audit log-a yazılmalıdır")
	}
}

// login paketində rol → playerEnt.role + LoginOK.Role
func TestPart5RoleInLoginAndSnapshot(t *testing.T) {
	_, r, player, _, admin := newTestRoomPart5(t)
	r.joinAt(player, "")
	admin.clear()
	r.joinAt(admin, "")

	role, err := decodeLoginOKRole(admin.lastOf(protocol.S2CLoginOK))
	if err != nil {
		t.Fatal(err)
	}
	if role != protocol.RoleAdmin {
		t.Fatalf("LoginOK-da rol daşınmalıdır: %d", role)
	}

	// snapshot-da entity extra = rol
	player.clear()
	r.sendSnapshots()
	snap, _ := protocol.DecodeSnapshot(player.lastOf(protocol.S2CSnapshot))
	adminSeen := false
	for _, e := range snap.Entities {
		if e.ID == admin.id {
			adminSeen = true
			if e.Extra != protocol.RoleAdmin {
				t.Fatalf("snapshot extra rol daşımaldır: %d", e.Extra)
			}
		}
	}
	if !adminSeen {
		t.Fatal("admin entity-si görünməlidir")
	}
}

// decodeLoginOKRole — LoginOK paketinin son baytı (rol) test üçün.
func decodeLoginOKRole(b []byte) (byte, error) {
	if len(b) < 2 || b[0] != protocol.S2CLoginOK {
		return 0, fmt.Errorf("login-ok deyil: 0x%02x", b[0])
	}
	return b[len(b)-1], nil
}
