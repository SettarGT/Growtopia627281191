package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/settargt/gtcore/internal/config"
	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// ---------------------------------------------------------------------------
// TDD Part 3 — milestone e2e testləri (əkmə → calaq → böyümə → harvest → RNG)
//
// Qeyd edilən iki əsas təcrübə (Part 2-dən):
//   1. Gorilla ReadMessage oxuma timeout-u sonrakı oxumaları DA ölçür —
//      heç vaxt timeout-dan sonra eyni bağlantıdan oxuma.
//   2. Oyunçu DoorCol (50) sütununda, platformanın üstündə spawn olur; onun
//      bədən xanasında (50,45) ƏSAS QAPI overlay var → orada əkmək olmaz.
//      əkmə üçün qonşu sütunlardan istifadə et (49/51/48/52).
// ---------------------------------------------------------------------------

// fastItemsJSON — sürətli test konfiqurasiyası: bütün toxumlar 2 saniyədə
// böyüyür. doorSeedRarity qapı toxumunun nadirliyini (gems şansı) idarə edir.
func fastItemsJSON(t *testing.T, maxSlots, doorSeedRarity int, starter string) string {
	t.Helper()
	return `{
  "version": 1, "max_slots": ` + itoa(maxSlots) + `,
  "items": [
    {"id": 1,  "name": "Torpaq", "type": "block", "rarity": 1, "max_stack": 200, "hits": 1, "layer": 0, "solid": true, "drop_self": true, "color": "#c99b62", "edge": "#a97e4b"},
    {"id": 3,  "name": "Daş", "type": "block", "rarity": 1, "max_stack": 200, "hits": 3, "layer": 0, "solid": true, "drop_self": true, "color": "#8a8a8a", "edge": "#6d6d6d"},
    {"id": 7,  "name": "Mağara Divarı", "type": "block", "rarity": 1, "max_stack": 200, "hits": 2, "layer": 1, "solid": false, "drop_self": true, "color": "#4a3b2f", "edge": "#3a2e24"},
    {"id": 8,  "name": "Qapı", "type": "block", "rarity": 12, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "color": "#b98b4e", "edge": "#8a6437"},
    {"id": 10, "name": "Gem", "type": "currency", "rarity": 1, "max_stack": 9999, "hits": 0, "layer": 2, "solid": false, "color": "#7ef0c0", "edge": "#4cc793"},
    {"id": 101, "name": "Torpaq Toxumu", "type": "seed", "rarity": 1, "max_stack": 200, "grow_time": 2, "grows_item": 1, "color": "#c99b62", "edge": "#a97e4b"},
    {"id": 103, "name": "Daş Toxumu", "type": "seed", "rarity": 3, "max_stack": 200, "grow_time": 2, "grows_item": 3, "color": "#8a8a8a", "edge": "#6d6d6d"},
    {"id": 106, "name": "Qapı Toxumu", "type": "seed", "rarity": ` + itoa(doorSeedRarity) + `, "max_stack": 200, "grow_time": 2, "grows_item": 8, "color": "#b98b4e", "edge": "#8a6437"},
    {"id": 107, "name": "Mağara Toxumu", "type": "seed", "rarity": 1, "max_stack": 200, "grow_time": 2, "grows_item": 7, "color": "#4a3b2f", "edge": "#3a2e24"}
  ],
  "splices": [
    {"a": 101, "b": 107, "target": 106}
  ],
  "starter_kit": ` + starter + `
}`
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	b := ""
	for v > 0 {
		b = string(byte('0'+v%10)) + b
		v /= 10
	}
	return b
}

// newTestServerItems — xüsusi items.json ilə test serveri (TDD §1: konfiq
// xaricidir, recompile lazım deyil).
func newTestServerItems(t *testing.T, itemsJSON string) *Server {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	itemsPath := filepath.Join(dir, "items.json")
	if err := os.WriteFile(itemsPath, []byte(itemsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Host: "127.0.0.1", Port: 0,
		DataDir: dir, WorldName: "start", ItemsFile: itemsPath,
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
	return srv
}

// invCount — inventar paketində item sayı.
func invCount(inv *protocol.Inventory, item uint16) uint16 {
	for _, s := range inv.Slots {
		if s.ItemID == item {
			return s.Count
		}
	}
	return 0
}

// collect — `want` paketlərindən sayı qədər toplayana qədər oxuyur.
// Geri qalan (istenmeyen) paketlər atılır. Bu, paket gəliş sırasından
// asılılığı aradan qaldırır. Deadline çatanda t.Fatal.
func collect(t *testing.T, conn *websocket.Conn, want map[byte]int, timeout time.Duration) map[byte][][]byte {
	t.Helper()
	got := map[byte][][]byte{}
	need := 0
	for _, n := range want {
		need += n
	}
	deadline := time.Now().Add(timeout)
	for {
		total := 0
		for _, list := range got {
			total += len(list)
		}
		if total >= need {
			return got
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("paketlər toplanmadı: istənilən %d, alınan %d", need, total)
		}
		_ = conn.SetReadDeadline(deadline)
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("oxuma xətası (%d/%d toplanmış): %v", total, need, err)
		}
		if mt != websocket.BinaryMessage || len(data) < 1 {
			continue
		}
		if n, ok := want[data[0]]; ok && len(got[data[0]]) < n {
			got[data[0]] = append(got[data[0]], data)
		}
	}
}

func decodePlants(t *testing.T, raws [][]byte) []*protocol.PlantUpdate {
	t.Helper()
	out := make([]*protocol.PlantUpdate, 0, len(raws))
	for _, r := range raws {
		pu, err := protocol.DecodePlantUpdate(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pu)
	}
	return out
}

func decodeNotifies(t *testing.T, raws [][]byte) []byte {
	t.Helper()
	out := make([]byte, 0, len(raws))
	for _, r := range raws {
		n, err := protocol.DecodeNotify(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n.Code)
	}
	return out
}

// walkTo — oyunçunu hədəf X-ə aparır (snapshot ack-i ilə closed-loop).
// Yolda gələn digər paketlər onPkt-ə ötürülür (inventar tutmaq üçün).
// Snapshot axını 30 Hz olduğundan oxumalar timeout olmur.
func walkTo(t *testing.T, conn *websocket.Conn, sessID uint32, targetX int16, onPkt func([]byte)) int16 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	seq := uint32(5000)
	cur := int16(0)
	have := false
	for time.Now().Before(deadline) {
		mask := byte(protocol.InputRight)
		if have && cur > targetX {
			mask = protocol.InputLeft
		}
		seq++
		wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: seq, Mask: mask}.Encode())
		// bir snapshot oxuyana qədər davam et; ara paketləri ötür
		_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal("walk read:", err)
			}
			if mt != websocket.BinaryMessage || len(data) < 1 {
				continue
			}
			if data[0] == protocol.S2CSnapshot {
				if snap, err := protocol.DecodeSnapshot(data); err == nil {
					cur = snap.AckX
					have = true
				}
				break
			}
			if onPkt != nil {
				onPkt(data)
			}
		}
		if have && cur > targetX-24 && cur < targetX+24 {
			seq++
			wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: seq, Mask: 0}.Encode())
			return cur
		}
	}
	seq++
	wsSend(t, conn, protocol.Input{SessionID: sessID, Seq: seq, Mask: 0}.Encode())
	return cur
}

// drainSnapshots — n sayda snapshot oxuyana qədər ara paketləri onPkt-ə verir.
// Snapshot axını fasiləsizdir → timeout zəhərlənməsi baş vermir.
func drainSnapshots(t *testing.T, conn *websocket.Conn, n int, onPkt func([]byte)) {
	t.Helper()
	for i := 0; i < n; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal("drain read:", err)
			}
			if mt != websocket.BinaryMessage || len(data) < 1 {
				continue
			}
			if data[0] == protocol.S2CSnapshot {
				break
			}
			if onPkt != nil {
				onPkt(data)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// MILESTONE: Dirt Seed + Cave Background Seed əkib calaq → Door Tree taymeri
// işləyir, böyüb bar verir; qıranda yeni bloklar + gems düşüb inventara yığılır.
// ---------------------------------------------------------------------------
func TestPart3MilestoneDoorTree(t *testing.T) {
	// door toxumu rarity 90 → gems şansı ~0.95, hər ağac dəqiq 1 qapı bloku
	srv := newTestServerItems(t, fastItemsJSON(t, 16, 90,
		`{"1": 20, "101": 5, "107": 5}`))
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Fermer", "parol123", "web-p3-a")

	tx, ty := standTile(t, conn)
	py := ty - 1 // oyunçunun bədən xanası (qapı sütunu deyil!)
	// 4 ağac: qapı sütununu (tx) atla — orada əsas qapı overlay var
	cols := []int{int(tx) - 1, int(tx) + 1, int(tx) - 2, int(tx) + 2}

	// --- 1) əkmə: 4 torpaq toxumu ---
	for i, col := range cols {
		wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: uint32(100 + i),
			TileX: uint16(col), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 101}.Encode())
		time.Sleep(250 * time.Millisecond) // place cooldown 200ms
	}
	pkts := collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 4,
		protocol.S2CNotify:      4,
	}, 3*time.Second)
	for _, n := range decodeNotifies(t, pkts[protocol.S2CNotify]) {
		if n != protocol.NotifyPlanted {
			t.Fatalf("əkmə bildirişi (5) gəlməlidir, kod: %d", n)
		}
	}
	for _, pu := range decodePlants(t, pkts[protocol.S2CPlantUpdate]) {
		if pu.ItemID != 101 || pu.Flags != 0 {
			t.Fatalf("PlantUpdate torpaq toxumu (101) göstərməlidir: %+v", pu)
		}
		if pu.HarvestSec <= pu.NowSec {
			t.Fatalf("harvest taymeri gələcəkdə olmalıdır: %+v", pu)
		}
	}

	// --- 2) calaq: hər birinin üstünə mağara toxumu → QAPI TOXUMU (106) ---
	for i, col := range cols {
		wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: uint32(200 + i),
			TileX: uint16(col), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 107}.Encode())
		time.Sleep(250 * time.Millisecond)
	}
	pkts = collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 4,
		protocol.S2CNotify:      4,
	}, 3*time.Second)
	for _, n := range decodeNotifies(t, pkts[protocol.S2CNotify]) {
		if n != protocol.NotifySpliced {
			t.Fatalf("calaq bildirişi (6) gəlməlidir, kod: %d", n)
		}
	}
	for _, pu := range decodePlants(t, pkts[protocol.S2CPlantUpdate]) {
		if pu.ItemID != 106 || pu.Flags&protocol.PlantFlagSplice == 0 {
			t.Fatalf("calaq nəticəsi Qapı Toxumu (106) + splice flaqı: %+v", pu)
		}
		// calaq taymeri yenidən başlayır (2s böyümə)
		if pu.HarvestSec <= pu.NowSec {
			t.Fatalf("calaqdan sonra taymer yenilənməlidir: %+v", pu)
		}
	}

	// --- 3) böyümə gözlə (2s) → punch → anında qırılır ---
	time.Sleep(2600 * time.Millisecond)
	for i, col := range cols {
		wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: uint32(300 + i),
			TileX: uint16(col), TileY: uint16(py), Layer: protocol.LayerFG}.Encode())
		time.Sleep(300 * time.Millisecond) // punch cooldown 200ms
	}
	pkts = collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 4, // itemID=0 (silindi) + harvest flaqı
		protocol.S2CNotify:      4,
	}, 3*time.Second)
	for _, n := range decodeNotifies(t, pkts[protocol.S2CNotify]) {
		if n != protocol.NotifyHarvested {
			t.Fatalf("harvest bildirişi (7) gəlməlidir, kod: %d", n)
		}
	}
	for _, pu := range decodePlants(t, pkts[protocol.S2CPlantUpdate]) {
		if pu.ItemID != 0 || pu.Flags&protocol.PlantFlagHarvest == 0 {
			t.Fatalf("harvest sonrası bitki silinməli (itemID=0, harvest flaqı): %+v", pu)
		}
	}

	// --- 4) drop-lar yığılır: qapı blokları + gems inventara düşür ---
	maxDoor, maxGems := uint16(0), uint16(0)
	capture := func(data []byte) {
		if len(data) > 0 && data[0] == protocol.S2CInventory {
			if inv, err := protocol.DecodeInventory(data); err == nil {
				if c := invCount(inv, 8); c > maxDoor {
					maxDoor = c
				}
				if c := invCount(inv, 10); c > maxGems {
					maxGems = c
				}
			}
		}
	}
	// sol tərəfdəki droplar → sağ tərəf → dayan
	walkTo(t, conn, sessID, int16((int(tx)-2)*32), capture)
	walkTo(t, conn, sessID, int16((int(tx)+2)*32+16), capture)
	// axında qalan son inventar paketləri (~660ms)
	drainSnapshots(t, conn, 20, capture)

	if maxDoor < 4 {
		t.Fatalf("4 qapı bloğu düşüb yığılmalıdır (hər ağac dəqiq 1 dən): %d", maxDoor)
	}
	if maxGems < 1 {
		t.Fatalf("gems düşüb yığılmalıdır (4 ağac × 0.95 şans): %d", maxGems)
	}
}

// ---------------------------------------------------------------------------
// Uyğunsuz calaq: "These seeds don't mix!" — ikinci toxum inventarda QALIR.
// ---------------------------------------------------------------------------
func TestPart3SeedsDontMix(t *testing.T) {
	srv := newTestServerItems(t, fastItemsJSON(t, 16, 12,
		`{"1": 20, "101": 2, "103": 2, "107": 2}`))
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Baciq", "parol123", "web-p3-b")

	tx, ty := standTile(t, conn)
	py := ty - 1

	// torpaq toxumu ək (qapı sütunundan solda)
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 101}.Encode())
	collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 1,
		protocol.S2CNotify:      1,
	}, 3*time.Second)

	// üstünə DAŞ toxumu (101+103 qarışmır — reseptdə yalnız 101+107 var);
	// place cooldown 200ms → gözlə
	time.Sleep(250 * time.Millisecond)
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 2,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 103}.Encode())
	pkts := collect(t, conn, map[byte]int{protocol.S2CNotify: 1}, 3*time.Second)
	if code := decodeNotifies(t, pkts[protocol.S2CNotify])[0]; code != protocol.NotifySeedsDontMix {
		t.Fatalf("uyğunsuz calaq rədd edilməlidir (2), kod: %d", code)
	}

	// ikinci toxum inventarda qalmalıdır: yeni əkmə → sendInventory gəlir
	time.Sleep(250 * time.Millisecond)
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 3,
		TileX: uint16(tx + 1), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 101}.Encode())
	pkts = collect(t, conn, map[byte]int{protocol.S2CInventory: 1}, 3*time.Second)
	inv, err := protocol.DecodeInventory(pkts[protocol.S2CInventory][0])
	if err != nil {
		t.Fatal(err)
	}
	if c := invCount(inv, 103); c != 2 {
		t.Fatalf("rədd edilən toxum inventarda QALMALIDIR (2): %d", c)
	}
}

// ---------------------------------------------------------------------------
// Torpaqsız xanaya əkmə: rədd (kod 4), toxum inventarda qalır.
// ---------------------------------------------------------------------------
func TestPart3PlantNeedsGround(t *testing.T) {
	srv := newTestServerItems(t, fastItemsJSON(t, 16, 12,
		`{"1": 20, "101": 2}`))
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Ucan", "parol123", "web-p3-c")

	tx, ty := standTile(t, conn)
	// (tx, ty-2): altındakı xana (tx, ty-1) havadır → qatı blok yoxdur
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1,
		TileX: uint16(tx), TileY: uint16(ty - 2), Layer: protocol.LayerFG, ItemID: 101}.Encode())
	pkts := collect(t, conn, map[byte]int{protocol.S2CNotify: 1}, 3*time.Second)
	if code := decodeNotifies(t, pkts[protocol.S2CNotify])[0]; code != protocol.NotifyNoGround {
		t.Fatalf("torpaqsız əkmə rədd edilməlidir (4), kod: %d", code)
	}
}

// ---------------------------------------------------------------------------
// Böyüməmiş ağacı qırmaq: toxum GERİ düşür (cəza yoxdur).
// ---------------------------------------------------------------------------
func TestPart3ImmaturePunchReturnsSeed(t *testing.T) {
	srv := newTestServerItems(t, fastItemsJSON(t, 16, 12,
		`{"1": 20, "101": 2}`))
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Tezcanli", "parol123", "web-p3-d")

	tx, ty := standTile(t, conn)
	py := ty - 1

	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 101}.Encode())
	collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 1,
		protocol.S2CNotify:      1,
	}, 3*time.Second)

	// dərhal vurmaq (böyüməmişdir — 2s lazımdır)
	time.Sleep(300 * time.Millisecond)
	wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: 2,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG}.Encode())
	pkts := collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 1,
		protocol.S2CDropSpawn:   1,
	}, 3*time.Second)
	pu := decodePlants(t, pkts[protocol.S2CPlantUpdate])[0]
	if pu.ItemID != 0 {
		t.Fatalf("bitki silinməlidir: %+v", pu)
	}
	ds, err := protocol.DecodeDropSpawn(pkts[protocol.S2CDropSpawn][0])
	if err != nil {
		t.Fatal(err)
	}
	if ds.ItemID != 101 || ds.Count != 1 {
		t.Fatalf("böyüməmiş ağacdan toxum geri düşməlidir: %+v", ds)
	}
}

// ---------------------------------------------------------------------------
// İnventar doludur: item YERƏ DÜŞƏRƏK QALIR + "Inventory Full" (kod 1).
// Daş max_stack=1 → 2 slot doldurulur, harvest drop-u girə bilmir.
// ---------------------------------------------------------------------------
func TestPart3InventoryFullKeepsItemOnGround(t *testing.T) {
	// 2 slot: torpaq 200 (dolu) + toxum. Toxum əkiləndən sonra inventarda
	// {torpaq 200, toxum 1} qalır — hər iki slot məşğul. Ağac DAŞ bitir
	// (grows_item 3): daş üçün nə boş slot, nə daş steki var →
	// item YERDƏ QALIR + "Inventory Full" (kod 1).
	itemsJSON := `{
  "version": 1, "max_slots": 2,
  "items": [
    {"id": 1,  "name": "Torpaq", "type": "block", "rarity": 1, "max_stack": 200, "hits": 1, "layer": 0, "solid": true, "drop_self": true, "color": "#c99b62", "edge": "#a97e4b"},
    {"id": 3,  "name": "Daş", "type": "block", "rarity": 1, "max_stack": 200, "hits": 3, "layer": 0, "solid": true, "drop_self": true, "color": "#8a8a8a", "edge": "#6d6d6d"},
    {"id": 10, "name": "Gem", "type": "currency", "rarity": 1, "max_stack": 9999, "hits": 0, "layer": 2, "solid": false, "color": "#7ef0c0", "edge": "#4cc793"},
    {"id": 101, "name": "Torpaq Toxumu", "type": "seed", "rarity": 1, "max_stack": 200, "grow_time": 2, "grows_item": 3, "color": "#c99b62", "edge": "#a97e4b"}
  ],
  "splices": [],
  "starter_kit": {"1": 200, "101": 2}
}`
	srv := newTestServerItems(t, itemsJSON)
	conn := wsDial(t, srv)
	sessID, _ := loginWS(t, conn, protocol.LoginModeRegister, "Dolu", "parol123", "web-p3-e")

	tx, ty := standTile(t, conn)
	py := ty - 1

	// toxumu ək → inventar: {torpaq 200, toxum 1} — 2 slot məşğul
	wsSend(t, conn, protocol.Place{SessionID: sessID, Seq: 1,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG, ItemID: 101}.Encode())
	collect(t, conn, map[byte]int{
		protocol.S2CPlantUpdate: 1,
		protocol.S2CNotify:      1,
	}, 3*time.Second)

	// ağac böyüsün (2s) → vur → DAŞ drop-u gəlir → amma YERİ YOXDUR
	time.Sleep(2200 * time.Millisecond)
	wsSend(t, conn, protocol.Punch{SessionID: sessID, Seq: 2,
		TileX: uint16(tx - 1), TileY: uint16(py), Layer: protocol.LayerFG}.Encode())
	pkts := collect(t, conn, map[byte]int{
		protocol.S2CDropSpawn: 1,
		protocol.S2CNotify:    2, // 7 (harvest) + 1 (inv full)
	}, 5*time.Second)
	codes := decodeNotifies(t, pkts[protocol.S2CNotify])
	if len(codes) < 2 || codes[0] != protocol.NotifyHarvested || codes[1] != protocol.NotifyInvFull {
		t.Fatalf("harvest (7) sonra inventar-dolu (1) gəlməlidir: %v", codes)
	}

	// daş inventara GİRMƏMƏLİDİR: 1 torpaq at → geri yığılır → inventar
	// paketləri axınla tutulur → son vəziyyətdə daş OLMAMALIDIR.
	time.Sleep(300 * time.Millisecond)
	wsSend(t, conn, protocol.DropItem{SessionID: sessID, ItemID: 1, Count: 1}.Encode())
	var lastInv *protocol.Inventory
	drainSnapshots(t, conn, 30, func(data []byte) {
		if len(data) > 0 && data[0] == protocol.S2CInventory {
			if inv, err := protocol.DecodeInventory(data); err == nil {
				lastInv = inv
			}
		}
	})
	if lastInv == nil {
		t.Fatal("inventar paketi gəlməlidir")
	}
	if rock := invCount(lastInv, 3); rock != 0 {
		t.Fatalf("daş inventara GİRMƏMƏLİDİR: %d", rock)
	}
	if len(lastInv.Slots) != 2 {
		t.Fatalf("2 slot dolu olmalıdır: %+v", lastInv.Slots)
	}
	if dirt := invCount(lastInv, 1); dirt < 199 {
		t.Fatalf("torpaq atılıb-yığılır, ~200 qalmalıdır: %d", dirt)
	}
}
