package server

// Part 5 e2e testləri — MILESTONE ssenariləri:
//  1. Mod hesabı: görünməz izləmə + mute + ban
//  2. Ban olunan eyni kompyuterdən yeni hesabla girişin qarşısı alınır
//  3. Auto-clicker → captcha → cavab verməyən oyunçu atılır
//  4. Eyni IP-dən 3+ hesab limiti
//  5. Texniki fasilə (maintenance)
//  6. Klient hash yoxlaması (modifikasiya → rədd)
//  7. Admin HTTP: audit konsolu, hot-reload, status part5

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/settargt/gtcore/internal/config"
	"github.com/settargt/gtcore/internal/game"
	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// part5Srv — Part 5 test serveri. IP hədləri sərbəstləşdirilib (testlər
// hamısı 127.0.0.1-dən gəlir), anti-bot həssaslıqları testdən dəyişilir.
func part5Srv(t *testing.T, ipMax int, pps float64, clientHash string) *Server {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	itemsPath := filepath.Join(dir, "items.json")
	if err := os.WriteFile(itemsPath, []byte(part4ItemsJSON(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Host: "127.0.0.1", Port: 0,
		DataDir: dir, WorldName: "start", ItemsFile: itemsPath,
		SimRate: 30, SnapshotEvery: 1,
		SaveInterval: 50 * time.Millisecond, UnloadAfter: time.Hour,
		JWTSecret:  "e2e-test-secret-key-32-bytes!!!!!!",
		JWTTTL:     time.Hour,
		AdminToken: "e2e-admin-token",
		Argon2Time: 1, Argon2MemoryMB: 8, Argon2Threads: 1,
		MaxSessions:   100,
		RateLimitRate: 90, RateLimitBurst: 180,
		LoginRate: 0.05, LoginBurst: 20,
		UDPAllowLogin:   true,
		MaxLoginWorkers: 2,
		// --- Part 5 ---
		IPMaxSessions: ipMax,
		IPActionPPS:   pps,
		IPBanDuration: time.Hour,
		ClientHash:    clientHash,
	}
	ring := NewLogRing(nil, 100)
	srv := New(cfg, testLogger(), ring, fs, fs, fs, store.NewMemPresence(), fs)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	})
	return srv
}

// promote — hesabı RBAC roluna yüksəldir (qoşulmamış hesab üzərində).
func promote(t *testing.T, srv *Server, name string, role int) {
	t.Helper()
	fs, ok := srv.users.(*store.FileStore)
	if !ok {
		t.Fatal("filestore gözlənilirdi")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u, err := fs.UserByName(ctx, strings.ToLower(name))
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.SetRole(ctx, u.ID, role); err != nil {
		t.Fatal(err)
	}
}

// parseKick — KICK paketini əl ilə oxuyur (code + msg).
func parseKick(t *testing.T, data []byte) (byte, string) {
	t.Helper()
	r, _ := protocol.NewReader(data)
	_ = r.ID()
	code, _ := r.U8()
	msg, _ := r.Str(256)
	return code, msg
}

// loginFail — uğursuz login gözləyir (fatal etməyən variant).
func loginFail(t *testing.T, conn *websocket.Conn, mode byte, user, pass, hwid string) (byte, string) {
	t.Helper()
	wsSend(t, conn, (&protocol.Login{Version: protocol.ProtocolVersion, Mode: mode,
		Username: user, Secret: pass, HWID: hwid}).Encode())
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("login fail oxunmadı: %v", err)
		}
		if mt != websocket.BinaryMessage || len(data) < 1 || data[0] != protocol.S2CLoginFail {
			continue
		}
		r, _ := protocol.NewReader(data)
		_ = r.ID()
		code, _ := r.U8()
		msg, _ := r.Str(256)
		_ = conn.SetReadDeadline(time.Time{})
		return code, msg
	}
}

// say — chat cooldown-unu gözləyib komanda göndərir.
func say(t *testing.T, conn *websocket.Conn, sessID uint32, text string) {
	t.Helper()
	time.Sleep(400 * time.Millisecond)
	wsSend(t, conn, protocol.Chat{SessionID: sessID, Text: text}.Encode())
}

// ---------------------------------------------------------------------------
// MILESTONE 1+2: mod toolbox + hardware ban
// ---------------------------------------------------------------------------

func TestPart5E2EModToolboxAndHardwareBan(t *testing.T) {
	srv := part5Srv(t, 8, 300, "")
	srv.games.SetAntiBot(game.AntiBotConfig{
		SameIntervalHits: 20, FarmWindow: 30 * time.Minute,
		CaptchaTimeout: time.Minute, WealthAlert: 10000,
	})

	// 3 hesab: adi oyunçu, moderator, admin
	cP := wsDial(t, srv)
	sP, _ := loginWS(t, cP, protocol.LoginModeRegister, "Oyuncu", "parol123", "hw-cheat")
	cM := wsDial(t, srv)
	loginWS(t, cM, protocol.LoginModeRegister, "Moder", "parol123", "hw-mod")
	promote(t, srv, "Moder", int(protocol.RoleModerator))
	// rol dəyişimi ONLAYN sessiyada təsbit olunmalıdır: yenidən qoşul
	cM.Close()
	time.Sleep(200 * time.Millisecond)
	cM = wsDial(t, srv)
	sM, _ := loginWS(t, cM, protocol.LoginModePassword, "Moder", "parol123", "hw-mod")

	// --- görünməz izləmə ---
	say(t, cM, sM, "/invisible")
	waitChatWhere(t, cM, 3*time.Second, func(m *protocol.ChatMsg) bool {
		return strings.Contains(m.Text, "görünməzsiz")
	})

	// oyunçu moderatoru snapshot-da GÖRMÜR. Socket buferində toggle-dən
	// ƏVVƏLKİ snapshot-lar ola bilər → 40 snapshot oxuyub yalnız SON 10-a
	// baxırıq (mütləq toggle-dən sonradır). Deadline xətası bağlantını
	// öldürməsin deyə sayğacla çıxırıq.
	_ = cP.SetReadDeadline(time.Now().Add(3 * time.Second))
	seen := []bool{} // hər snapshot-da mod görünürmü?
	for len(seen) < 40 {
		mt, data, err := cP.ReadMessage()
		if err != nil {
			t.Fatalf("snapshot oxunmadı (%d toplanmış): %v", len(seen), err)
		}
		if mt == websocket.BinaryMessage && len(data) > 0 && data[0] == protocol.S2CSnapshot {
			snap, _ := protocol.DecodeSnapshot(data)
			modVisible := false
			for _, e := range snap.Entities {
				if e.ID == sM {
					modVisible = true
				}
			}
			seen = append(seen, modVisible)
		}
	}
	_ = cP.SetReadDeadline(time.Time{})
	tail := seen[len(seen)-10:]
	for _, v := range tail {
		if v {
			t.Fatal("görünməz moderator oyunçunun SON snapshot-larına düşməməlidir")
		}
	}

	// --- mute ---
	say(t, cM, sM, "/mute Oyuncu 5m")
	waitChatWhere(t, cM, 3*time.Second, func(m *protocol.ChatMsg) bool {
		return strings.Contains(m.Text, "mute-ləndi")
	})
	say(t, cP, sP, "salam!")
	got := collect(t, cP, map[byte]int{protocol.S2CNotify: 1}, 3*time.Second)
	n, _ := protocol.DecodeNotify(got[protocol.S2CNotify][0])
	if n.Code != protocol.NotifyMuted {
		t.Fatalf("mute-li oyunçu NotifyMuted almalıdır: %d", n.Code)
	}

	// --- ban (hesab + HWID) — ADMIN hüququ ---
	cA := wsDial(t, srv)
	loginWS(t, cA, protocol.LoginModeRegister, "AdminH", "parol123", "hw-admin")
	promote(t, srv, "AdminH", int(protocol.RoleAdmin))
	cA.Close()
	time.Sleep(200 * time.Millisecond)
	cA = wsDial(t, srv)
	sA, _ := loginWS(t, cA, protocol.LoginModePassword, "AdminH", "parol123", "hw-admin")

	say(t, cA, sA, "/ban Oyuncu çekilik 60m")
	waitChatWhere(t, cA, 3*time.Second, func(m *protocol.ChatMsg) bool {
		return strings.Contains(m.Text, "banlandı")
	})
	// oyunçu atıldı
	kickRaw := wsReadUntil(t, cP, protocol.S2CKick, 3*time.Second)
	kickCode, kickMsg := parseKick(t, kickRaw)
	if kickCode != protocol.FailDeviceBanned {
		t.Fatalf("ban kick kodu: %d (%s)", kickCode, kickMsg)
	}

	// MILESTONE: eyni KOMPÜTERDƏN yeni hesabla giriş → rədd
	cNew := wsDial(t, srv)
	lfCode, lfMsg := loginFail(t, cNew, protocol.LoginModeRegister, "YeniHesab", "parol123", "hw-cheat")
	if lfCode != protocol.FailDeviceBanned {
		t.Fatalf("HWID ban yeni hesabı da bağlamalıdır: kod=%d msg=%s", lfCode, lfMsg)
	}
	if !strings.Contains(lfMsg, "qadağan") {
		t.Fatalf("HWID ban mesajı: %s", lfMsg)
	}

	// başqa cihazdan girişə icazə var (ban yalnız həmin cihaza aiddir)
	cOK := wsDial(t, srv)
	sOK, _ := loginWS(t, cOK, protocol.LoginModeRegister, "TemizHesab", "parol123", "hw-clean")
	if sOK == 0 {
		t.Fatal("təmiz cihazdan giriş açıq olmalıdır")
	}
}

// ---------------------------------------------------------------------------
// MILESTONE 3: auto-clicker → captcha → cavabsız → kick
// ---------------------------------------------------------------------------

func TestPart5E2EAutoClickerCaptchaKick(t *testing.T) {
	srv := part5Srv(t, 8, 300, "")
	srv.games.SetAntiBot(game.AntiBotConfig{
		SameIntervalHits: 15, FarmWindow: 30 * time.Minute,
		CaptchaTimeout: 2 * time.Second, WealthAlert: 10000,
	})

	c := wsDial(t, srv)
	s, _ := loginWS(t, c, protocol.LoginModeRegister, "BotCu", "parol123", "hw-bot")

	// auto-clicker: eyni ms intervalında 25 dəfə vurğu (punch cooldown-u
	// rədd etsə belə interval izi saxlanılır — antibot hooku ƏVVƏLDƏ işləyir)
	for i := 0; i < 25; i++ {
		wsSend(t, c, protocol.Punch{SessionID: s, TileX: 50, TileY: 40,
			Layer: protocol.LayerFG}.Encode())
	}

	// captcha gəldi
	capRaw := wsReadUntil(t, c, protocol.S2CCaptcha, 5*time.Second)
	cap, err := protocol.DecodeCaptcha(capRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(cap.Code) != 3 || cap.Seconds != 2 {
		t.Fatalf("captcha formatı: code=%q secs=%d", cap.Code, cap.Seconds)
	}

	// yanlış cavab → NotifyCaptchaWrong
	wsSend(t, c, protocol.CaptchaAnswer{SessionID: s, Code: "000"}.Encode())
	got := collect(t, c, map[byte]int{protocol.S2CNotify: 1}, 3*time.Second)
	n, _ := protocol.DecodeNotify(got[protocol.S2CNotify][0])
	if n.Code != protocol.NotifyCaptchaWrong {
		t.Fatalf("yanlış captcha → NotifyCaptchaWrong: %d", n.Code)
	}

	// cavab verilmir → vaxt bitir → KICK (bot şübhəsi)
	kickRaw := wsReadUntil(t, c, protocol.S2CKick, 5*time.Second)
	_, kickMsg := parseKick(t, kickRaw)
	if !strings.Contains(strings.ToLower(kickMsg), "bot") {
		t.Fatalf("captcha timeout kick səbəbi bot olmalıdır: %q", kickMsg)
	}
}

// captcha-nı düzgün cavablama azadlıq verir (müsbət yol)
func TestPart5E2ECaptchaCorrectAnswerUnfreezes(t *testing.T) {
	srv := part5Srv(t, 8, 300, "")
	srv.games.SetAntiBot(game.AntiBotConfig{
		SameIntervalHits: 10, FarmWindow: 30 * time.Minute,
		CaptchaTimeout: 10 * time.Second, WealthAlert: 10000,
	})
	c := wsDial(t, srv)
	s, _ := loginWS(t, c, protocol.LoginModeRegister, "Insan", "parol123", "hw-insan")
	for i := 0; i < 15; i++ {
		wsSend(t, c, protocol.Punch{SessionID: s, TileX: 50, TileY: 40,
			Layer: protocol.LayerFG}.Encode())
	}
	capRaw := wsReadUntil(t, c, protocol.S2CCaptcha, 5*time.Second)
	cap, _ := protocol.DecodeCaptcha(capRaw)

	// düzgün cavab → təsdiq chat-i gəlir
	wsSend(t, c, protocol.CaptchaAnswer{SessionID: s, Code: cap.Code}.Encode())
	waitChatWhere(t, c, 3*time.Second, func(m *protocol.ChatMsg) bool {
		return strings.Contains(m.Text, "təsdiqləndiniz")
	})
}

// ---------------------------------------------------------------------------
// MILESTONE 4: eyni IP-dən maksimum N hesab
// ---------------------------------------------------------------------------

func TestPart5E2EIPLimit(t *testing.T) {
	srv := part5Srv(t, 2, 300, "")

	c1 := wsDial(t, srv)
	loginWS(t, c1, protocol.LoginModeRegister, "Bir", "parol123", "hw-1")
	c2 := wsDial(t, srv)
	loginWS(t, c2, protocol.LoginModeRegister, "Iki", "parol123", "hw-2")

	// 3-cü hesab eyni IP-dən → rədd
	c3 := wsDial(t, srv)
	lfCode, lfMsg := loginFail(t, c3, protocol.LoginModeRegister, "Uchuncu", "parol123", "hw-3")
	if lfCode != protocol.FailIPLimit {
		t.Fatalf("IP limiti: kod=%d msg=%s", lfCode, lfMsg)
	}

	// birinci çıxandan sonra yenidən yer açılır
	c1.Close()
	time.Sleep(400 * time.Millisecond) // unregister tamamlansın
	c4 := wsDial(t, srv)
	s4, _ := loginWS(t, c4, protocol.LoginModeRegister, "Dorduncu", "parol123", "hw-4")
	if s4 == 0 {
		t.Fatal("sessiya azad olandan sonra yeni login mümkün olmalıdır")
	}
}

// ---------------------------------------------------------------------------
// MILESTONE 5: texniki fasilə
// ---------------------------------------------------------------------------

func TestPart5E2EMaintenance(t *testing.T) {
	srv := part5Srv(t, 8, 300, "")
	base := "http://" + srv.TCPAddr()

	// mod hesabı + adi oyunçu
	cM := wsDial(t, srv)
	loginWS(t, cM, protocol.LoginModeRegister, "Bakici", "parol123", "hw-bakici")
	promote(t, srv, "Bakici", int(protocol.RoleModerator))
	cP := wsDial(t, srv)
	loginWS(t, cP, protocol.LoginModeRegister, "Oyuncu2", "parol123", "hw-o2")

	// maintenance AÇ
	req, _ := http.NewRequest(http.MethodPost, base+"/admin/maintenance?on=1", nil)
	req.Header.Set("X-Admin-Token", "e2e-admin-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// adi oyunçu zərif şəkildə atılır
	kickRaw := wsReadUntil(t, cP, protocol.S2CKick, 5*time.Second)
	kickCode, _ := parseKick(t, kickRaw)
	if kickCode != protocol.FailMaintenance {
		t.Fatalf("maintenance kick kodu: %d", kickCode)
	}

	// adi login rədd
	cN := wsDial(t, srv)
	lfCode, lfMsg := loginFail(t, cN, protocol.LoginModeRegister, "YeniOyuncu", "parol123", "hw-new")
	if lfCode != protocol.FailMaintenance {
		t.Fatalf("maintenance-də adi login rədd: %d %s", lfCode, lfMsg)
	}

	// moderator keçir
	cM2 := wsDial(t, srv)
	sM2, _ := loginWS(t, cM2, protocol.LoginModePassword, "Bakici", "parol123", "hw-bakici")
	if sM2 == 0 {
		t.Fatal("moderator texniki fasilədə daxil ola bilər")
	}

	// status-da görünür
	sreq, _ := http.NewRequest(http.MethodGet, base+"/status.json", nil)
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	defer sresp.Body.Close()
	var st struct {
		Part5 struct {
			Maintenance bool `json:"maintenance"`
		} `json:"part5"`
	}
	if err := json.NewDecoder(sresp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if !st.Part5.Maintenance {
		t.Fatal("status-da maintenance=true olmalıdır")
	}

	// bağlanır → login açılır
	req2, _ := http.NewRequest(http.MethodPost, base+"/admin/maintenance?on=0", nil)
	req2.Header.Set("X-Admin-Token", "e2e-admin-token")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	cN2 := wsDial(t, srv)
	sN2, _ := loginWS(t, cN2, protocol.LoginModeRegister, "SonOyuncu", "parol123", "hw-new2")
	if sN2 == 0 {
		t.Fatal("maintenance bağlanandan sonra login açılmalıdır")
	}
}

// ---------------------------------------------------------------------------
// MILESTONE 6: klient hash yoxlaması
// ---------------------------------------------------------------------------

func TestPart5E2EClientHashModified(t *testing.T) {
	srv := part5Srv(t, 8, 300,
		"1111111111111111111111111111111111111111111111111111111111111111")
	c := wsDial(t, srv)
	s, _ := loginWS(t, c, protocol.LoginModeRegister, "ModUser", "parol123", "hw-modclient")

	// saxta klient hash-i → dərhal kick
	wsSend(t, c, protocol.ClientHash{SessionID: s,
		Hash: "9999999999999999999999999999999999999999999999999999999999999999"}.Encode())
	kickRaw := wsReadUntil(t, c, protocol.S2CKick, 5*time.Second)
	kickCode, kickMsg := parseKick(t, kickRaw)
	if kickCode != protocol.FailClientModified {
		t.Fatalf("modifikasiya olunmuş klient kod 12 ilə atılmalıdır: %d (%s)", kickCode, kickMsg)
	}
}

// düzgün hash → kick yoxdur
func TestPart5E2EClientHashValid(t *testing.T) {
	want := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	srv := part5Srv(t, 8, 300, want)
	c := wsDial(t, srv)
	s, _ := loginWS(t, c, protocol.LoginModeRegister, "Safxanim", "parol123", "hw-saf")
	wsSend(t, c, protocol.ClientHash{SessionID: s, Hash: want}.Encode())
	// 1 saniyə ərzində KICK gəlməməlidir; snapshot-lar normal axır
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	for {
		mt, data, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == websocket.BinaryMessage && len(data) > 0 && data[0] == protocol.S2CKick {
			t.Fatal("düzgün klient hash-i ilə kick olmamalıdır")
		}
	}
	_ = c.SetReadDeadline(time.Time{})
}

// ---------------------------------------------------------------------------
// MILESTONE 7: admin HTTP — audit konsolu + hot-reload
// ---------------------------------------------------------------------------

func TestPart5E2EAdminHTTPAuditReload(t *testing.T) {
	srv := part5Srv(t, 8, 300, "")
	base := "http://" + srv.TCPAddr()
	srv.games.SetAntiBot(game.AntiBotConfig{
		SameIntervalHits: 20, FarmWindow: 30 * time.Minute,
		CaptchaTimeout: time.Minute, WealthAlert: 100,
	})

	// admin qoşulur, wealth həddini aşan spawn edir
	cA := wsDial(t, srv)
	loginWS(t, cA, protocol.LoginModeRegister, "Boss", "parol123", "hw-boss")
	promote(t, srv, "Boss", int(protocol.RoleAdmin))
	cA.Close()
	time.Sleep(200 * time.Millisecond)
	cA = wsDial(t, srv)
	sA, _ := loginWS(t, cA, protocol.LoginModePassword, "Boss", "parol123", "hw-boss")
	say(t, cA, sA, "/spawnitem 20 150")
	waitChatWhere(t, cA, 3*time.Second, func(m *protocol.ChatMsg) bool {
		return strings.Contains(m.Text, "yaradıldı")
	})

	// audit konsolu
	req, _ := http.NewRequest(http.MethodGet, base+"/admin/audit?limit=50", nil)
	req.Header.Set("X-Admin-Token", "e2e-admin-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var audit struct {
		Entries []struct {
			Event string `json:"event"`
			Actor string `json:"actor"`
			IP    string `json:"ip"`
			HWID  string `json:"hwid"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.Entries) == 0 {
		t.Fatal("audit qeydləri boş olmamalıdır")
	}
	sawWealth := false
	for _, e := range audit.Entries {
		if e.Event == "wealth_alert" {
			sawWealth = true
			if e.Actor != "Boss" {
				t.Fatalf("wealth alert aktoru: %s", e.Actor)
			}
		}
	}
	if !sawWealth {
		t.Fatal("wealth_alert audit-də görünməlidir")
	}

	// token siz → 401
	bad, _ := http.NewRequest(http.MethodGet, base+"/admin/audit", nil)
	bresp, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	bresp.Body.Close()
	if bresp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tokensiz audit 401 olmalıdır: %d", bresp.StatusCode)
	}

	// hot-reload: items.json-da mağaza qiymətini dəyiş → /admin/reload →
	// yeni qiymət canlı tətbiq olunur (server yenidən başlamır)
	if price, _ := srv.games.ItemDB().StorePrice(20); price != 2000 {
		t.Fatalf("başlanğıc qiymət 2000 olmalıdır: %d", price)
	}
	raw, err := os.ReadFile(srv.cfg.ItemsFile)
	if err != nil {
		t.Fatal(err)
	}
	fresh := strings.Replace(string(raw), `"store": {"20": 2000}`, `"store": {"20": 777}`, 1)
	if fresh == string(raw) {
		t.Fatalf("items.json-da store hissəsi tapılmadı: %s", raw[:200])
	}
	if err := os.WriteFile(srv.cfg.ItemsFile, []byte(fresh), 0o644); err != nil {
		t.Fatal(err)
	}
	req2, _ := http.NewRequest(http.MethodPost, base+"/admin/reload", nil)
	req2.Header.Set("X-Admin-Token", "e2e-admin-token")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var rl struct {
		OK    bool `json:"ok"`
		Items int  `json:"items"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&rl); err != nil {
		t.Fatal(err)
	}
	if !rl.OK || rl.Items == 0 {
		t.Fatalf("reload nəticəsi: %+v", rl)
	}
	if price, _ := srv.games.ItemDB().StorePrice(20); price != 777 {
		t.Fatalf("hot-reload-dan sonra qiymət 777 olmalıdır: %d", price)
	}
}
