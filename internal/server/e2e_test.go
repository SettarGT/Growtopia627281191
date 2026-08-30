package server

// End-to-end tests: full server (WS gateway + UDP game protocol + world
// actor + auth + file store) started in-process, exercised over real
// sockets exactly like a game client would.

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/settargt/gtcore/internal/config"
	"github.com/settargt/gtcore/internal/game"
	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

func testLogger() *slog.Logger {
	if os.Getenv("GT_TEST_LOG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// standTile reads a snapshot and returns the tile the player stands on.
// syncSnapshots buffer-lənmiş snapshot backlog-unu sürətlə boşaldır ki,
// sonrakı oxumalar CARİ (canlı) vəziyyəti görsün. Backlog oxuması
// mikrosoaniyələr çəkir; canlı axın 30 Hz-dir — ilk "yavaş" oxuma
// canlı kənara çatdıq deməkdir. (Gorilla-da timeout xətası bağlantını
// öldürdüyü üçün deadline yox, vaxt ölçmə istifadə olunur.)
func syncSnapshots(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	for i := 0; i < 5000; i++ {
		t0 := time.Now()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Fatal("sync read:", err)
		}
		if time.Since(t0) > 20*time.Millisecond {
			return
		}
	}
}

// starter — standart item bazasındakı starter kit sayı.
func starter(t *testing.T, item byte) uint16 {
	t.Helper()
	kit := game.DefaultItemDB().StarterKit()
	return kit[uint16(item)]
}

func standTile(t *testing.T, conn *websocket.Conn) (uint16, uint16) {
	t.Helper()
	for i := 0; i < 20; i++ {
		data := wsReadUntil(t, conn, protocol.S2CSnapshot, 3*time.Second)
		snap, err := protocol.DecodeSnapshot(data)
		if err != nil {
			t.Fatal(err)
		}
		if snap.ServerTick > 5 {
			tx := uint16(float64(snap.AckX) / 32)
			ty := uint16(float64(snap.AckY+14+2) / 32) // feet + eps
			return tx, ty
		}
	}
	t.Fatal("snapshot alınmadı")
	return 0, 0
}

func newTestServer(t *testing.T) (*Server, *store.FileStore) {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Host: "127.0.0.1", Port: 0,
		DataDir: dir, WorldName: "start",
		SimRate: 30, SnapshotEvery: 1,
		SaveInterval: 50 * time.Millisecond, UnloadAfter: time.Hour,
		JWTSecret:      "e2e-test-secret-key-32-bytes!!!!!!",
		JWTTTL:         time.Hour,
		AdminToken:     "e2e-admin-token",
		Argon2Time:     1, Argon2MemoryMB: 8, Argon2Threads: 1,
		MaxSessions:    100,
		RateLimitRate:  90, RateLimitBurst: 180,
		LoginRate:      0.05, LoginBurst: 5,
		UDPAllowLogin:  true,
		MaxLoginWorkers: 2,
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
	return srv, fs
}

func wsDial(t *testing.T, srv *Server) *websocket.Conn {
	t.Helper()
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, _, err := d.Dial("ws://"+srv.TCPAddr()+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func wsSend(t *testing.T, conn *websocket.Conn, pkt []byte) {
	t.Helper()
	if err := conn.WriteMessage(websocket.BinaryMessage, pkt); err != nil {
		t.Fatal(err)
	}
}

// wsReadUntil reads packets until one with the wanted id arrives.
func wsReadUntil(t *testing.T, conn *websocket.Conn, id byte, timeout time.Duration) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read %02x: %v", id, err)
		}
		if mt != websocket.BinaryMessage || len(data) < 1 {
			continue
		}
		if data[0] == id {
			_ = conn.SetReadDeadline(time.Time{})
			return data
		}
	}
}

func loginWS(t *testing.T, conn *websocket.Conn, mode byte, user, pass, hwid string) (uint32, string) {
	t.Helper()
	wsSend(t, conn, (&protocol.Login{Version: protocol.ProtocolVersion, Mode: mode, Username: user, Secret: pass, HWID: hwid}).Encode())
	ok := wsReadUntil(t, conn, protocol.S2CLoginOK, 10*time.Second)
	r, _ := protocol.NewReader(ok)
	_ = r.ID()
	sessID, _ := r.U32()
	_, _ = r.U32() // player id
	token, _ := r.Str(protocol.MaxTokenLen)
	wsReadUntil(t, conn, protocol.S2CWorldData, 10*time.Second)
	return sessID, token
}

// --- tests -----------------------------------------------------------------

// Tam axın: qeydiyyat → input → server-authoritative hərəkət.
func TestWSMovementIsServerAuthoritative(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Settar", "parol123", "web-dev-1")

	startX := int16(0)
	for i := 0; i < 150; i++ { // 5 saniyə sağa
		wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: uint32(i + 1), Mask: protocol.InputRight}.Encode())
		time.Sleep(time.Second / 60)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data := wsReadUntil(t, conn, protocol.S2CSnapshot, time.Second)
		snap, err := protocol.DecodeSnapshot(data)
		if err != nil {
			t.Fatal(err)
		}
		if startX == 0 {
			startX = snap.AckX
		}
		if snap.LastInputSeq >= 150 && snap.AckX > startX+200 {
			// server hərəkəti TƏSDİQLƏDİ və koordinatı ÖZ hesabladı
			return
		}
	}
	t.Fatal("server avtoritet hərəkəti təsdiqləmədi")
}

// İki klient bir-birini snapshot-da görməlidir.
func TestTwoClientsSeeEachOther(t *testing.T) {
	srv, _ := newTestServer(t)
	c1 := wsDial(t, srv)
	s1, _ := loginWS(t, c1, protocol.LoginModeRegister, "UserA", "parol123", "web-dev-a")
	c2 := wsDial(t, srv)
	s2, _ := loginWS(t, c2, protocol.LoginModeRegister, "UserB", "parol123", "web-dev-b")
	if s1 == s2 {
		t.Fatal("fərqli sessiya id-lər")
	}
	deadline := time.Now().Add(3 * time.Second)
	sawOther := false
	for time.Now().Before(deadline) && !sawOther {
		data := wsReadUntil(t, c1, protocol.S2CSnapshot, time.Second)
		snap, _ := protocol.DecodeSnapshot(data)
		for _, e := range snap.Entities {
			if e.ID == s2 {
				sawOther = true
			}
		}
	}
	if !sawOther {
		t.Fatal("birinci klient ikincini görmədi")
	}
}

// Uzaqdan vurma rədd edilməli və klientə cari blok geri göndərilməlidir
// (client-side prediction rollback üçün trigger).
func TestPunchRejectAndBreak(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "UserC", "parol123", "web-dev-c")

	// uzaq tile: (5, 59) bedrock — həm uzaq, həm qırılmaz
	wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: 1, TileX: 5, TileY: 59, Layer: protocol.LayerFG}.Encode())
	bu := wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b, _ := protocol.DecodeBlockUpdate(bu)
	if b.TileX != 5 || b.TileY != 59 || b.BlockID != game.BlockBedrock {
		t.Fatalf("rədd cavabı cari blok (bedrock=2) olmalıdır: %+v", b)
	}

	// altımızdakı platform daşı: 3 zərbə → qırılmalı
	// (rədd punch-ı lastPunch yenilədiyi üçün cooldown-u gözlə)
	time.Sleep(250 * time.Millisecond)
	tx, ty := standTile(t, conn)
	for i := 0; i < 3; i++ {
		wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: uint32(10 + i), TileX: tx, TileY: ty, Layer: protocol.LayerFG}.Encode())
		time.Sleep(250 * time.Millisecond) // cooldown 200ms
	}
	bu = wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b2, _ := protocol.DecodeBlockUpdate(bu)
	if b2.BlockID != 0 {
		t.Fatalf("3 zərbədən sonra bloq qırılmalıdır: %+v", b2)
	}

	// qırılan blok item kimi düşməlidir (S2CDropSpawn)
	ds := wsReadUntil(t, conn, protocol.S2CDropSpawn, 3*time.Second)
	d, _ := protocol.DecodeDropSpawn(ds)
	if d.ItemID != uint16(game.BlockRock) {
		t.Fatalf("düşən item daş olmalıdır: %+v", d)
	}

	// düşən item maqnitlə yığılmalı → inventar paketi gəlməlidir
	invPkt := wsReadUntil(t, conn, protocol.S2CInventory, 5*time.Second)
	inv, _ := protocol.DecodeInventory(invPkt)
	rockCount := uint16(0)
	for _, slot := range inv.Slots {
		if slot.ItemID == uint16(game.BlockRock) {
			rockCount = slot.Count
		}
	}
	if rockCount != starter(t, game.BlockRock)+1 {
		t.Fatalf("pickuptan sonra daş sayı %d olmalıdır: %+v", starter(t, game.BlockRock)+1, inv.Slots)
	}
}

// Rate limit: 500 paket/san göndərən "haker" kəsilməlidir.
func TestRateLimitKick(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Hacker", "parol123", "web-dev-h")

	for i := 0; i < 600; i++ {
		wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: uint32(i + 1), Mask: 0}.Encode())
	}
	kick := wsReadUntil(t, conn, protocol.S2CKick, 5*time.Second)
	r, _ := protocol.NewReader(kick)
	_ = r.ID()
	code, _ := r.U8()
	if code != protocol.FailRateLimit {
		t.Fatalf("rate limit kodu gözlənilirdi, alındı: %d", code)
	}
}

// HWID ban: ban edilmiş cihaz yeni hesabla da girə bilməməlidir.
func TestHWIDBan(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	loginWS(t, conn, protocol.LoginModeRegister, "BadGuy", "parol123", "web-banned-dev")

	// admin ban
	body := `{"username":"BadGuy","reason":"test ban"}`
	req, _ := http.NewRequest("POST", "http://"+srv.TCPAddr()+"/admin/ban", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Token", srv.AdminToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("admin ban status: %d", resp.StatusCode)
	}

	// eyni cihazdan YENİ hesab
	conn2 := wsDial(t, srv)
	wsSend(t, conn2, (&protocol.Login{Version: protocol.ProtocolVersion, Mode: protocol.LoginModeRegister,
		Username: "BadGuy2", Secret: "parol123", HWID: "web-banned-dev"}).Encode())
	fail := wsReadUntil(t, conn2, protocol.S2CLoginFail, 5*time.Second)
	r, _ := protocol.NewReader(fail)
	_ = r.ID()
	code, _ := r.U8()
	if code != protocol.FailDeviceBanned {
		t.Fatalf("cihaz banı gözlənilirdi, kod: %d", code)
	}
}

// UDP yolu: login + input + snapshot saf UDP üzərindən.
func TestUDPClientFullFlow(t *testing.T) {
	srv, _ := newTestServer(t)
	raddr, err := net.ResolveUDPAddr("udp", srv.UDPAddr())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, err = conn.Write((&protocol.Login{Version: protocol.ProtocolVersion, Mode: protocol.LoginModeRegister,
		Username: "UdpBot", Secret: "parol123", HWID: "udp-dev-1"}).Encode())
	if err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 1500)
	var sessID uint32
	gotWorld := false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := conn.Read(buf)
		if err != nil {
			continue
		}
		data := buf[:n]
		switch data[0] {
		case protocol.S2CLoginOK:
			r, _ := protocol.NewReader(data)
			_ = r.ID()
			sessID, _ = r.U32()
		case protocol.S2CWorldData:
			gotWorld = true
		}
		if sessID != 0 && gotWorld {
			break
		}
	}
	if sessID == 0 || !gotWorld {
		t.Fatal("udp login/world alınmadı")
	}

	// input göndər → snapshot gözlə
	for i := 0; i < 60; i++ {
		_, _ = conn.Write(protocol.Input{SessionID: sessID, Seq: uint32(i + 1), Mask: protocol.InputRight}.Encode())
		time.Sleep(time.Second / 45)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal("snapshot gəlmədi:", err)
		}
		if buf[0] == protocol.S2CSnapshot {
			snap, err := protocol.DecodeSnapshot(buf[:n])
			if err == nil && snap.LastInputSeq > 10 {
				return // UDP yolu tam işləyir
			}
		}
	}
}

// Dünya blob save: blok qırıldıqdan sonra fayla yazılmalı və geri oxunmalıdır.
func TestWorldSavePersistence(t *testing.T) {
	srv, fs := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Builder", "parol123", "web-dev-b")

	// 3 zərbə ilə blok qır (platform daşı)
	tx, ty := standTile(t, conn)
	for i := 0; i < 3; i++ {
		wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: uint32(i + 1), TileX: tx, TileY: ty, Layer: protocol.LayerFG}.Encode())
		time.Sleep(250 * time.Millisecond)
	}
	wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)

	// admin save
	req, _ := http.NewRequest("POST", "http://"+srv.TCPAddr()+"/admin/save", bytes.NewReader(nil))
	req.Header.Set("X-Admin-Token", srv.AdminToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	time.Sleep(500 * time.Millisecond) // async save

	rec, found, err := fs.LoadWorld(context.Background(), "start")
	if err != nil || !found {
		t.Fatalf("dünya bazada tapılmadı: %v %v", found, err)
	}
	world, err := game.DecodeBlob("start", rec.Data, game.DefaultItemDB())
	if err != nil {
		t.Fatal(err)
	}
	if world.Tile(int(tx), int(ty)) != game.BlockAir {
		t.Fatalf("qırılan blok saxlanılmalı idi: %d", world.Tile(int(tx), int(ty)))
	}
	if rec.Revision < 2 {
		t.Fatalf("revision artmalı idi: %d", rec.Revision)
	}
}

// Token login: JWT ilə yenidən qoşulma.
func TestTokenReconnect(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	_, token := loginWS(t, conn, protocol.LoginModeRegister, "TokUser", "parol123", "web-dev-t")
	conn.Close()

	conn2 := wsDial(t, srv)
	wsSend(t, conn2, (&protocol.Login{Version: protocol.ProtocolVersion, Mode: protocol.LoginModeToken,
		Username: "TokUser", Secret: token, HWID: "web-dev-t"}).Encode())
	wsReadUntil(t, conn2, protocol.S2CLoginOK, 5*time.Second)

	// token başqa cihazda işləməməlidir
	conn3 := wsDial(t, srv)
	wsSend(t, conn3, (&protocol.Login{Version: protocol.ProtocolVersion, Mode: protocol.LoginModeToken,
		Username: "TokUser", Secret: token, HWID: "web-OTHER"}).Encode())
	fail := wsReadUntil(t, conn3, protocol.S2CLoginFail, 5*time.Second)
	r, _ := protocol.NewReader(fail)
	_ = r.ID()
	code, _ := r.U8()
	if code != protocol.FailAuth {
		t.Fatalf("stolen token rədd edilməli: %d", code)
	}
}

// --- Part 2: placement ------------------------------------------------------

// Starter kit-dən blok qoyma: boş xana + inventarda var → BlockUpdate +
// inventar paketi (say azalır).
func TestPlaceBlockFromInventory(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Builder2", "parol123", "web-dev-p2a")
	time.Sleep(300 * time.Millisecond) // punch/place cooldown reset

	// oyunçu platformada (50,45) dayanır; (52,44) boş və reach daxilində
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1, TileX: 52, TileY: 44,
		Layer: protocol.LayerFG, ItemID: uint16(game.BlockDirt)}.Encode())
	bu := wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b, _ := protocol.DecodeBlockUpdate(bu)
	if b.TileX != 52 || b.TileY != 44 || b.Layer != protocol.LayerFG || b.BlockID != game.BlockDirt {
		t.Fatalf("qoyulan blok yayınımlanmalıdır: %+v", b)
	}
	invPkt := wsReadUntil(t, conn, protocol.S2CInventory, 3*time.Second)
	inv, _ := protocol.DecodeInventory(invPkt)
	dirt := uint16(0)
	for _, s := range inv.Slots {
		if s.ItemID == uint16(game.BlockDirt) {
			dirt += s.Count // bir neçə slot yığıla bilər (max 200/slot)
		}
	}
	if dirt != starter(t, game.BlockDirt)-1 {
		t.Fatalf("inventar 19 torpaq göstərməlidir: %d", dirt)
	}
}

// Qadağan olunan placement-lər: dolu xana, inventarda olmayan item,
// öz üstünə qoyma — hamısı rollback paketi ilə rədd edilməlidir.
func TestPlaceRejections(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Griefer", "parol123", "web-dev-p2b")
	time.Sleep(300 * time.Millisecond)

	// 1) dolu xana: (51,46) platform daşı
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1, TileX: 51, TileY: 46,
		Layer: protocol.LayerFG, ItemID: uint16(game.BlockDirt)}.Encode())
	bu := wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b, _ := protocol.DecodeBlockUpdate(bu)
	if b.BlockID != game.BlockRock {
		t.Fatalf("dolu xana rədd edilməli (cari blok geri): %+v", b)
	}

	time.Sleep(250 * time.Millisecond)
	// 2) inventarda olmayan item (obsidian)
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 2, TileX: 52, TileY: 44,
		Layer: protocol.LayerFG, ItemID: uint16(game.BlockObsidian)}.Encode())
	bu = wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b, _ = protocol.DecodeBlockUpdate(bu)
	if b.BlockID != game.BlockAir {
		t.Fatalf("olmayan item yerə qoyulmamalıdır: %+v", b)
	}

	time.Sleep(250 * time.Millisecond)
	// 3) öz üstünə qoyma (solid blok, oyunçu içindədir)
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 3, TileX: 50, TileY: 45,
		Layer: protocol.LayerFG, ItemID: uint16(game.BlockDirt)}.Encode())
	bu = wsReadUntil(t, conn, protocol.S2CBlockUpdate, 3*time.Second)
	b, _ = protocol.DecodeBlockUpdate(bu)
	if b.BlockID != game.BlockAir {
		t.Fatalf("öz xanasına qoymaq qadağan: %+v", b)
	}
}

// --- Part 2: item atma + yığımlama ------------------------------------------

// Q düyməsi: item yerə düşür (DropSpawn), maqnit onu geri yığıdır
// (DropRemove + inventar artır).
func TestDropItemAndMagnetPickup(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Thrower", "parol123", "web-dev-p2c")

	// 1 torpaq at
	wsSend(t, conn, protocol.DropItem{SessionID: sessID, Seq: 1,
		ItemID: uint16(game.BlockDirt), Count: 1}.Encode())
	spawn := wsReadUntil(t, conn, protocol.S2CDropSpawn, 3*time.Second)
	ds, _ := protocol.DecodeDropSpawn(spawn)
	if ds.ItemID != uint16(game.BlockDirt) || ds.Count != 1 {
		t.Fatalf("yerə düşən item yanlışdır: %+v", ds)
	}
	if ds.DropID == 0 {
		t.Fatal("drop ID unikal olmalıdır")
	}

	// inventar dərhal azalır (19)
	invPkt := wsReadUntil(t, conn, protocol.S2CInventory, 3*time.Second)
	inv, _ := protocol.DecodeInventory(invPkt)
	dirt := uint16(0)
	for _, s := range inv.Slots {
		if s.ItemID == uint16(game.BlockDirt) {
			dirt += s.Count // bir neçə slot yığıla bilər (max 200/slot)
		}
	}
	if dirt != starter(t, game.BlockDirt)-1 {
		t.Fatalf("atılan item inventardan düşməlidir: %d", dirt)
	}

	// maqnit itemi geri gətirir → DropRemove + inventar 20
	rm := wsReadUntil(t, conn, protocol.S2CDropRemove, 6*time.Second)
	dr, _ := protocol.DecodeDropRemove(rm)
	if dr.DropID != ds.DropID {
		t.Fatalf("silinən drop ID fərqlidir: %d != %d", dr.DropID, ds.DropID)
	}
	invPkt = wsReadUntil(t, conn, protocol.S2CInventory, 3*time.Second)
	inv, _ = protocol.DecodeInventory(invPkt)
	dirt = 0
	for _, s := range inv.Slots {
		if s.ItemID == uint16(game.BlockDirt) {
			dirt += s.Count // bir neçə slot yığıla bilər (max 200/slot)
		}
	}
	if dirt != starter(t, game.BlockDirt) {
		t.Fatalf("yığılmış item inventara qayıtmalıdır: %d", dirt)
	}
}

// --- Part 2: zədə reseti ------------------------------------------------------

// Zədə sistemi: daş (3 vuruş) 2 zərbə → çatlar (33%, 66%); 5 saniyə sükut →
// çatlar sıfırlanır (0 broadcast), sonra zərbə yenidən 33%-dən başlayır.
func TestDamageCracksAndReset(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Miner", "parol123", "web-dev-p2d")
	time.Sleep(300 * time.Millisecond) // cooldown reset

	// oyunçu spawn platformasının (daş, 3 vuruş) üstündə dayanır
	tx, ty := standTile(t, conn)
	if tx != 50 || ty != 46 {
		t.Fatalf("spawn platformunda olmalıdır: (%d,%d)", tx, ty)
	}

	punch := func(seq uint32) {
		wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: seq, TileX: tx, TileY: ty, Layer: protocol.LayerFG}.Encode())
		time.Sleep(250 * time.Millisecond)
	}
	punch(1)
	td1 := wsReadUntil(t, conn, protocol.S2CTileDamage, 3*time.Second)
	d1, _ := protocol.DecodeTileDamage(td1)
	if d1.Damage != 33 {
		t.Fatalf("ilk zərbə 33%% çat göstərməlidir: %+v", d1)
	}
	punch(2)
	td2 := wsReadUntil(t, conn, protocol.S2CTileDamage, 3*time.Second)
	d2, _ := protocol.DecodeTileDamage(td2)
	if d2.Damage != 66 {
		t.Fatalf("ikinci zərbə 66%% çat göstərməlidir: %+v", d2)
	}

	// 5 saniyə toxunma → çatlar sıfırlanır (TileDamage 0 broadcast)
	time.Sleep(6 * time.Second)
	td0 := wsReadUntil(t, conn, protocol.S2CTileDamage, 5*time.Second)
	d0, _ := protocol.DecodeTileDamage(td0)
	if d0.Damage != 0 {
		t.Fatalf("zədə 5 saniyədən sonra sıfırlanmalıdır: %+v", d0)
	}

	// resetdən sonra zərbə yenidən 33%-dən başlayır
	punch(3)
	td3 := wsReadUntil(t, conn, protocol.S2CTileDamage, 3*time.Second)
	d3, _ := protocol.DecodeTileDamage(td3)
	if d3.Damage != 33 {
		t.Fatalf("resetdən sonra zərbə 33%%-dən başlamalıdır: %+v", d3)
	}
}

// --- Part 2: lava hazard ------------------------------------------------------

// Lava hovuzına girmək: zərər + itələmə (PlayerEffect) gəlməlidir.
func TestLavaHazard(t *testing.T) {
	srv, _ := newTestServer(t)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Walker", "parol123", "web-dev-p2e")

	// qapıdan (col 50) sola lava hovuzuna (col 20-23) doğru gəz (~30 tile)
	for i := 0; i < 480; i++ {
		wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: uint32(i + 1), Mask: protocol.InputLeft}.Encode())
		time.Sleep(time.Second / 50)
	}
	// lava xanasına düşəndə PlayerEffect gəlməlidir
	eff := wsReadUntil(t, conn, protocol.S2CPlayerEffect, 8*time.Second)
	pe, _ := protocol.DecodePlayerEffect(eff)
	if pe.Effect != 1 || pe.Value == 0 {
		t.Fatalf("lava effekti yanlışdır: %+v", pe)
	}
}
