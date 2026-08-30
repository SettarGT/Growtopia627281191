package server

// TDD Part 4 — MILESTONE e2e testləri (kilidlər, atomik trade, mağaza,
// compress, chat, dünya keçidi). İki "kompüter" = iki WebSocket bağlantısı.

import (
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/settargt/gtcore/internal/protocol"
)

// part4ItemsJSON — Part 4 e2e konfiqurasiyası: kilidlər, store, compress.
func part4ItemsJSON(t *testing.T) string {
	t.Helper()
	return `{
  "version": 2, "max_slots": 16,
  "items": [
    {"id": 1,  "name": "Torpaq", "type": "block", "rarity": 1, "max_stack": 200, "hits": 1, "layer": 0, "solid": true, "drop_self": true, "color": "#c99b62", "edge": "#a97e4b"},
    {"id": 3,  "name": "Daş", "type": "block", "rarity": 1, "max_stack": 200, "hits": 3, "layer": 0, "solid": true, "drop_self": true, "color": "#8a8a8a", "edge": "#6d6d6d"},
    {"id": 8,  "name": "Qapı", "type": "block", "rarity": 12, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "color": "#b98b4e", "edge": "#8a6437"},
    {"id": 10, "name": "Gems", "type": "currency", "rarity": 1, "max_stack": 9999, "hits": 0, "layer": 2, "solid": false, "color": "#7ef0c0", "edge": "#4cc793"},
    {"id": 20, "name": "World Lock", "type": "lock", "rarity": 90, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "lock_radius": 0, "packs_into": 21, "packs_count": 100, "color": "#d4b106", "edge": "#8f7603"},
    {"id": 21, "name": "Diamond Lock", "type": "lock", "rarity": 95, "max_stack": 200, "hits": 0, "layer": 0, "solid": false, "drop_self": true, "packs_into": 22, "packs_count": 100, "color": "#7ad6f0", "edge": "#48a3c2"},
    {"id": 22, "name": "Blue Gem Lock", "type": "lock", "rarity": 99, "max_stack": 200, "hits": 0, "layer": 0, "solid": false, "drop_self": true, "color": "#4169e1", "edge": "#2a48a8"},
    {"id": 23, "name": "Small Lock", "type": "lock", "rarity": 30, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "lock_radius": 2, "color": "#7fb069", "edge": "#5a8549"},
    {"id": 24, "name": "Big Lock", "type": "lock", "rarity": 50, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "lock_radius": 5, "color": "#6aa9c9", "edge": "#4a7a94"},
    {"id": 25, "name": "Huge Lock", "type": "lock", "rarity": 70, "max_stack": 200, "hits": 3, "layer": 0, "solid": false, "drop_self": true, "lock_radius": 10, "color": "#c98ac9", "edge": "#946394"},
    {"id": 101, "name": "Torpaq Toxumu", "type": "seed", "rarity": 1, "max_stack": 200, "grow_time": 2, "grows_item": 1, "color": "#c99b62", "edge": "#a97e4b"}
  ],
  "splices": [],
  "starter_kit": {"1": 600, "10": 5000, "20": 200, "23": 1, "8": 2},
  "store": {"20": 2000},
  "broadcast_cost": 50
}`
}

// invCountAll — bütün slotlarda item cəmi (200/slot həddi var).
func invCountAll(inv *protocol.Inventory, item uint16) uint16 {
	sum := uint16(0)
	for _, s := range inv.Slots {
		if s.ItemID == item {
			sum += s.Count
		}
	}
	return sum
}

// waitChatWhere — predikata uyğun chat paketi gələnə qədər oxuyur
// (axında köhnə chat paketləri qala bilər → yalnız şərtə baxırıq;
// tək deadline — timeout-dan sonra eyni bağlantıdan OXUMURUQ).
func waitChatWhere(t *testing.T, conn *websocket.Conn, timeout time.Duration, pred func(*protocol.ChatMsg) bool) *protocol.ChatMsg {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("chat oxuma xətası: %v", err)
		}
		if mt != websocket.BinaryMessage || len(data) < 1 || data[0] != protocol.S2CChat {
			continue
		}
		cm, e := protocol.DecodeChatMsg(data)
		if e == nil && pred(cm) {
			return cm
		}
	}
}

// lastTradeState — collect nəticəsindən son TradeState.
func lastTradeState(t *testing.T, raws [][]byte) *protocol.TradeState {
	t.Helper()
	if len(raws) == 0 {
		t.Fatal("TradeState paketi yoxdur")
	}
	ts, err := protocol.DecodeTradeState(raws[len(raws)-1])
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// ---------------------------------------------------------------------------
// MILESTONE §1: 1-ci kompüter WL qoyur → 2-ci qıra bilmir → icazə ver → qırır
// ---------------------------------------------------------------------------

func TestPart4LocksE2E(t *testing.T) {
	srv := newTestServerItems(t, part4ItemsJSON(t))

	// iki "kompüter"
	cA := wsDial(t, srv)
	sessA, _ := loginWS(t, cA, protocol.LoginModeRegister, "Ali", "parol123", "hw-1")
	cB := wsDial(t, srv)
	sessB, _ := loginWS(t, cB, protocol.LoginModeRegister, "Veli", "parol123", "hw-2")

	// hər ikisi spawn yaxınlığındadır (platforma ÜSTÜNDƏ dayanırlar).
	// standTile ayaq altındaki PLATFORMA xanasını qaytarır → WL bir xana YUXARI.
	tx, ty := standTile(t, cA)
	wlX, wlY := tx+1, ty-1 // (51,45): platforma üstündəki boş hava xanası
	wsSend(t, cA, protocol.Place{SessionID: sessA, TileX: wlX, TileY: wlY,
		Layer: protocol.LayerFG, ItemID: 20}.Encode())

	// A: kilid qoyuldu → LockInfo broadcast; B: inventar + LockInfo
	got := collect(t, cA, map[byte]int{protocol.S2CLockInfo: 1, protocol.S2CBlockUpdate: 1}, 3*time.Second)
	li, err := protocol.DecodeLockInfo(got[protocol.S2CLockInfo][0])
	if err != nil {
		t.Fatal(err)
	}
	if li.LockItem != 20 || li.OwnerName != "Ali" {
		t.Fatalf("WL LockInfo yanlışdır: %+v", li)
	}
	collect(t, cB, map[byte]int{protocol.S2CLockInfo: 1}, 3*time.Second)

	// --- B qıra bilmir: platforma daşına (51,46) vurur → TileDeny + Notify(8) ---
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cB, protocol.Punch{SessionID: sessB, TileX: wlX, TileY: wlY + 1,
		Layer: protocol.LayerFG}.Encode())
	got = collect(t, cB, map[byte]int{protocol.S2CTileDeny: 1, protocol.S2CNotify: 1}, 3*time.Second)
	td, _ := protocol.DecodeTileDeny(got[protocol.S2CTileDeny][0])
	if td.TileX != wlX || td.TileY != wlY+1 {
		t.Fatalf("TileDeny koordinatı yanlışdır: %+v", td)
	}
	n, _ := protocol.DecodeNotify(got[protocol.S2CNotify][0])
	if n.Code != protocol.NotifyLocked {
		t.Fatalf("NotifyLocked gözlənilir: %d", n.Code)
	}

	// --- B qoy da bilmir ---
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cB, protocol.Place{SessionID: sessB, TileX: wlX + 1, TileY: wlY,
		Layer: protocol.LayerFG, ItemID: 1}.Encode())
	collect(t, cB, map[byte]int{protocol.S2CTileDeny: 1}, 3*time.Second)

	// --- B WL blokunun özünə vurur → yenə rədd (yalnız sahib qırar) ---
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cB, protocol.Punch{SessionID: sessB, TileX: wlX, TileY: wlY,
		Layer: protocol.LayerFG}.Encode())
	collect(t, cB, map[byte]int{protocol.S2CTileDeny: 1}, 3*time.Second)

	// --- A B-yə access verir ---
	wsSend(t, cA, protocol.LockManage{SessionID: sessA, TileX: wlX, TileY: wlY,
		Action: protocol.LockAddAccess, Username: "Veli"}.Encode())
	got = collect(t, cA, map[byte]int{protocol.S2CLockInfo: 1, protocol.S2CChat: 1}, 3*time.Second)
	li2, _ := protocol.DecodeLockInfo(got[protocol.S2CLockInfo][0])
	if len(li2.Access) != 1 || li2.Access[0] != "veli" {
		t.Fatalf("access listə Veli əlavə olunmalıdır: %+v", li2.Access)
	}
	collect(t, cB, map[byte]int{protocol.S2CLockInfo: 1}, 3*time.Second)

	// --- B indi qıra bilir: daş (3 vuruş) → BlockUpdate air ---
	for i := 0; i < 3; i++ {
		time.Sleep(250 * time.Millisecond)
		wsSend(t, cB, protocol.Punch{SessionID: sessB, TileX: wlX, TileY: wlY + 1,
			Layer: protocol.LayerFG}.Encode())
	}
	got = collect(t, cB, map[byte]int{protocol.S2CBlockUpdate: 1}, 3*time.Second)
	bu, _ := protocol.DecodeBlockUpdate(got[protocol.S2CBlockUpdate][0])
	if bu.BlockID != 0 {
		t.Fatalf("bloq qırılmalı idi: %+v", bu)
	}

	// --- A access-i ləğv edir → B yenidən rədd ---
	wsSend(t, cA, protocol.LockManage{SessionID: sessA, TileX: wlX, TileY: wlY,
		Action: protocol.LockRemoveAccess, Username: "Veli"}.Encode())
	collect(t, cA, map[byte]int{protocol.S2CLockInfo: 1}, 3*time.Second)
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cB, protocol.Punch{SessionID: sessB, TileX: wlX + 1, TileY: wlY + 1,
		Layer: protocol.LayerFG}.Encode())
	collect(t, cB, map[byte]int{protocol.S2CTileDeny: 1}, 3*time.Second)

	// --- A öz WL-ni qırır → kilid silinir, item düşür ---
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cA, protocol.Punch{SessionID: sessA, TileX: wlX, TileY: wlY,
		Layer: protocol.LayerFG}.Encode())
	got = collect(t, cA, map[byte]int{protocol.S2CDropSpawn: 1, protocol.S2CLockInfo: 1, protocol.S2CBlockUpdate: 1}, 3*time.Second)
	li3, _ := protocol.DecodeLockInfo(got[protocol.S2CLockInfo][0])
	if li3.LockItem != 0 {
		t.Fatalf("kilid silinməsi LockInfo(0) ilə bildirilməlidir: %+v", li3)
	}
	ds, _ := protocol.DecodeDropSpawn(got[protocol.S2CDropSpawn][0])
	if ds.ItemID != 20 {
		t.Fatalf("qırılan kilid item kimi düşməlidir: %+v", ds)
	}

	// --- B artıq sərbəstdir (kilid yoxdur → hər kəs qırır) ---
	time.Sleep(250 * time.Millisecond)
	wsSend(t, cB, protocol.Punch{SessionID: sessB, TileX: wlX + 1, TileY: wlY + 1,
		Layer: protocol.LayerFG}.Encode())
	collect(t, cB, map[byte]int{protocol.S2CTileDamage: 1}, 3*time.Second)
}

// ---------------------------------------------------------------------------
// MILESTONE §2: Trade — 10 WL ↔ 500 torpaq, atomik; disconnect → rollback
// ---------------------------------------------------------------------------

func TestPart4TradeE2E(t *testing.T) {
	srv := newTestServerItems(t, part4ItemsJSON(t))

	cA := wsDial(t, srv)
	sessA, _ := loginWS(t, cA, protocol.LoginModeRegister, "TraderA", "parol123", "hw-a")
	cB := wsDial(t, srv)
	sessB, _ := loginWS(t, cB, protocol.LoginModeRegister, "TraderB", "parol123", "hw-b")

	// dəvət A → B
	wsSend(t, cA, protocol.TradeReq{SessionID: sessA, Target: sessB}.Encode())
	inv := collect(t, cB, map[byte]int{protocol.S2CTradeInvite: 1}, 3*time.Second)
	ti, _ := protocol.DecodeTradeInvite(inv[protocol.S2CTradeInvite][0])
	if ti.FromName != "TraderA" {
		t.Fatalf("dəvət TraderA-dan gəlməlidir: %+v", ti)
	}
	// B qəbul edir (əks sorğu) → hər ikisində TradeState
	wsSend(t, cB, protocol.TradeReq{SessionID: sessB, Target: sessA}.Encode())
	gotA := collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	ts := lastTradeState(t, gotA[protocol.S2CTradeState])
	if ts.Phase != protocol.TradePhaseOffer || ts.PartnerName != "TraderB" {
		t.Fatalf("ticarət offer mərhələsində başlamalıdır: %+v", ts)
	}
	collect(t, cB, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)

	// təkliflər: A 10 WL, B 500 torpaq
	wsSend(t, cA, protocol.TradeOffer{SessionID: sessA, Action: protocol.TradeOfferAdd,
		ItemID: 20, Count: 10}.Encode())
	collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	wsSend(t, cB, protocol.TradeOffer{SessionID: sessB, Action: protocol.TradeOfferAdd,
		ItemID: 1, Count: 500}.Encode())
	gotA = collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	ts = lastTradeState(t, gotA[protocol.S2CTradeState])
	if len(ts.YouItems) != 1 || ts.YouItems[0].ItemID != 20 || ts.YouItems[0].Count != 10 {
		t.Fatalf("A təklifi 10 WL olmalıdır: %+v", ts.YouItems)
	}
	if len(ts.TheyItems) != 1 || ts.TheyItems[0].ItemID != 1 || ts.TheyItems[0].Count != 500 {
		t.Fatalf("B təklifi 500 torpaq olmalıdır: %+v", ts.TheyItems)
	}

	// hər ikisi offer-i qəbul edir → Lock mərhələsi ("DO YOU AGREE?")
	wsSend(t, cA, protocol.TradeAccept{SessionID: sessA, Phase: protocol.TradePhaseOffer}.Encode())
	collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	wsSend(t, cB, protocol.TradeAccept{SessionID: sessB, Phase: protocol.TradePhaseOffer}.Encode())
	gotA = collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	ts = lastTradeState(t, gotA[protocol.S2CTradeState])
	if ts.Phase != protocol.TradePhaseLock {
		t.Fatalf("hər iki accept-dən sonra Lock mərhələsi: %+v", ts)
	}
	collect(t, cB, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)

	// Lock mərhələsində təklif dəyişməz
	wsSend(t, cA, protocol.TradeOffer{SessionID: sessA, Action: protocol.TradeOfferAdd,
		ItemID: 20, Count: 5}.Encode())
	gotA = collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	ts = lastTradeState(t, gotA[protocol.S2CTradeState])
	if len(ts.YouItems) != 1 || ts.YouItems[0].Count != 10 {
		t.Fatalf("Lock mərhələsində təklif DƏYİŞMƏMƏLİdir: %+v", ts.YouItems)
	}

	// son təsdiqlər → ATOMİK icra → TradeEnd(done) + inventarlar
	wsSend(t, cA, protocol.TradeAccept{SessionID: sessA, Phase: protocol.TradePhaseLock}.Encode())
	collect(t, cA, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	wsSend(t, cB, protocol.TradeAccept{SessionID: sessB, Phase: protocol.TradePhaseLock}.Encode())
	gotA = collect(t, cA, map[byte]int{protocol.S2CTradeEnd: 1, protocol.S2CInventory: 1}, 3*time.Second)
	te, _ := protocol.DecodeTradeEnd(gotA[protocol.S2CTradeEnd][0])
	if te.Result != protocol.TradeDone {
		t.Fatalf("ticarət uğurla bitməlidir: %+v", te)
	}
	invA, _ := protocol.DecodeInventory(gotA[protocol.S2CInventory][0])
	if c := invCountAll(invA, 1); c != 1100 { // 600 starter + 500 alınan
		t.Fatalf("A 1100 torpaq almalıdır: %d", c)
	}
	if c := invCountAll(invA, 20); c != 190 { // 200 starter - 10 verilən
		t.Fatalf("A 190 WL saxlamalıdır: %d", c)
	}
	gotB := collect(t, cB, map[byte]int{protocol.S2CTradeEnd: 1, protocol.S2CInventory: 1}, 3*time.Second)
	teB, _ := protocol.DecodeTradeEnd(gotB[protocol.S2CTradeEnd][0])
	if teB.Result != protocol.TradeDone {
		t.Fatalf("B də uğur görməlidir: %+v", teB)
	}
	invB, _ := protocol.DecodeInventory(gotB[protocol.S2CInventory][0])
	if c := invCountAll(invB, 20); c != 210 { // 200 starter + 10 alınan
		t.Fatalf("B 210 WL almalıdır: %d", c)
	}
	if c := invCountAll(invB, 1); c != 100 { // 600 starter - 500 verilən
		t.Fatalf("B 100 torpaq saxlamalıdır: %d", c)
	}
}

// Disconnect → rollback: təsdiq gözləyərkən tərəf bağlanır — item itkisi YOX.
func TestPart4TradeDisconnectRollbackE2E(t *testing.T) {
	srv := newTestServerItems(t, part4ItemsJSON(t))

	cC := wsDial(t, srv)
	sessC, _ := loginWS(t, cC, protocol.LoginModeRegister, "TraderC", "parol123", "hw-c")
	cD := wsDial(t, srv)
	sessD, _ := loginWS(t, cD, protocol.LoginModeRegister, "TraderD", "parol123", "hw-d")

	// ticarət başlayır
	wsSend(t, cC, protocol.TradeReq{SessionID: sessC, Target: sessD}.Encode())
	collect(t, cD, map[byte]int{protocol.S2CTradeInvite: 1}, 3*time.Second)
	wsSend(t, cD, protocol.TradeReq{SessionID: sessD, Target: sessC}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	// təkliflər
	wsSend(t, cC, protocol.TradeOffer{SessionID: sessC, Action: protocol.TradeOfferAdd,
		ItemID: 20, Count: 10}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	wsSend(t, cD, protocol.TradeOffer{SessionID: sessD, Action: protocol.TradeOfferAdd,
		ItemID: 1, Count: 500}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	// offer accept-ləri → lock
	wsSend(t, cC, protocol.TradeAccept{SessionID: sessC, Phase: protocol.TradePhaseOffer}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	wsSend(t, cD, protocol.TradeAccept{SessionID: sessD, Phase: protocol.TradePhaseOffer}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	// C son təsdiqi verir; D hələ təsdiqləməyib → D BAĞLANIR
	wsSend(t, cC, protocol.TradeAccept{SessionID: sessC, Phase: protocol.TradePhaseLock}.Encode())
	collect(t, cC, map[byte]int{protocol.S2CTradeState: 1}, 3*time.Second)
	cD.Close()

	got := collect(t, cC, map[byte]int{protocol.S2CTradeEnd: 1, protocol.S2CInventory: 1}, 3*time.Second)
	te, _ := protocol.DecodeTradeEnd(got[protocol.S2CTradeEnd][0])
	if te.Result != protocol.TradePartnerLeft {
		t.Fatalf("disconnect → TradePartnerLeft gözlənilir: %+v", te)
	}
	invC, _ := protocol.DecodeInventory(got[protocol.S2CInventory][0])
	if c := invCountAll(invC, 20); c != 200 {
		t.Fatalf("rollback: C bütün WL-lərini saxlamalıdır: %d", c)
	}
	if c := invCountAll(invC, 1); c != 600 {
		t.Fatalf("rollback: C torpağı saxlamalıdır: %d", c)
	}
}

// ---------------------------------------------------------------------------
// §3: Store (2000 gems → 1 WL) + compress (100 WL ↔ 1 DL)
// ---------------------------------------------------------------------------

func TestPart4StoreCompressE2E(t *testing.T) {
	srv := newTestServerItems(t, part4ItemsJSON(t))
	cE := wsDial(t, srv)
	sessE, _ := loginWS(t, cE, protocol.LoginModeRegister, "Alverci", "parol123", "hw-e")

	// 1. kifayət etməyən alış → NotifyNotEnoughGems
	wsSend(t, cE, protocol.StoreBuy{SessionID: sessE, ItemID: 20, Count: 3}.Encode()) // 6000 gems lazım
	got := collect(t, cE, map[byte]int{protocol.S2CNotify: 1, protocol.S2CChat: 1}, 3*time.Second)
	n, _ := protocol.DecodeNotify(got[protocol.S2CNotify][0])
	if n.Code != protocol.NotifyNotEnoughGems {
		t.Fatalf("gems çatmır → NotifyNotEnoughGems: %d", n.Code)
	}
	// 2. dəqiq alış: 2000 gems → 1 WL
	wsSend(t, cE, protocol.StoreBuy{SessionID: sessE, ItemID: 20, Count: 1}.Encode())
	got = collect(t, cE, map[byte]int{protocol.S2CInventory: 1}, 3*time.Second)
	inv, _ := protocol.DecodeInventory(got[protocol.S2CInventory][0])
	if c := invCountAll(inv, 20); c != 201 {
		t.Fatalf("201 WL olmalıdır (200 starter + 1 alınan): %d", c)
	}
	if c := invCountAll(inv, 10); c != 3000 {
		t.Fatalf("3000 gems qalmalıdır: %d", c)
	}
	// 3. pack: 100 WL → 1 DL
	wsSend(t, cE, protocol.Compress{SessionID: sessE, ItemID: 20, Action: 0, Count: 1}.Encode())
	got = collect(t, cE, map[byte]int{protocol.S2CInventory: 1}, 3*time.Second)
	inv, _ = protocol.DecodeInventory(got[protocol.S2CInventory][0])
	if c := invCountAll(inv, 21); c != 1 {
		t.Fatalf("1 DL alınmalıdır: %d", c)
	}
	if c := invCountAll(inv, 20); c != 101 {
		t.Fatalf("101 WL qalmalıdır: %d", c)
	}
	// 4. unpack: 1 DL → 100 WL
	wsSend(t, cE, protocol.Compress{SessionID: sessE, ItemID: 21, Action: 1, Count: 1}.Encode())
	got = collect(t, cE, map[byte]int{protocol.S2CInventory: 1}, 3*time.Second)
	inv, _ = protocol.DecodeInventory(got[protocol.S2CInventory][0])
	if c := invCountAll(inv, 20); c != 201 {
		t.Fatalf("201 WL geri alınmalıdır: %d", c)
	}
	if c := invCountAll(inv, 21); c != 0 {
		t.Fatalf("DL xərclənməlidir: %d", c)
	}
	// 5. kifayət etməyən pack → NotifyNotEnoughItems
	wsSend(t, cE, protocol.Compress{SessionID: sessE, ItemID: 20, Action: 0, Count: 5}.Encode())
	got = collect(t, cE, map[byte]int{protocol.S2CNotify: 1}, 3*time.Second)
	n, _ = protocol.DecodeNotify(got[protocol.S2CNotify][0])
	if n.Code != protocol.NotifyNotEnoughItems {
		t.Fatalf("pack üçün item çatmır → NotifyNotEnoughItems: %d", n.Code)
	}
}

// ---------------------------------------------------------------------------
// §5 + §6: chat (/ping, /bc) və qapı ilə dünya keçidi
// ---------------------------------------------------------------------------

func TestPart4ChatAndWorldSwitchE2E(t *testing.T) {
	srv := newTestServerItems(t, part4ItemsJSON(t))

	cA := wsDial(t, srv)
	sessA, _ := loginWS(t, cA, protocol.LoginModeRegister, "Seyyah", "parol123", "hw-s")
	cB := wsDial(t, srv)
	sessB, _ := loginWS(t, cB, protocol.LoginModeRegister, "Dinleyici", "parol123", "hw-d")

	// lokal chat: B alır (spawn yaxınlığı)
	wsSend(t, cA, protocol.Chat{SessionID: sessA, Text: "salam dunya"}.Encode())
	cm := waitChatWhere(t, cB, 3*time.Second, func(c *protocol.ChatMsg) bool {
		return c.Text == "salam dunya"
	})
	if cm.Name != "Seyyah" || cm.Kind != protocol.ChatLocal {
		t.Fatalf("lokal chat paketi yanlışdır: %+v", cm)
	}
	// /ping → sistem cavabı
	time.Sleep(350 * time.Millisecond)
	wsSend(t, cA, protocol.Chat{SessionID: sessA, Text: "/ping"}.Encode())
	cm = waitChatWhere(t, cA, 3*time.Second, func(c *protocol.ChatMsg) bool {
		return c.Text == "pong"
	})
	if cm.Kind != protocol.ChatSystem {
		t.Fatalf("/ping → pong gözlənilir: %+v", cm)
	}
	// /bc → pullu broadcast, hər yerdə görünür
	time.Sleep(350 * time.Millisecond)
	wsSend(t, cA, protocol.Chat{SessionID: sessA, Text: "/bc buyurun baza"}.Encode())
	cm = waitChatWhere(t, cB, 3*time.Second, func(c *protocol.ChatMsg) bool {
		return c.Kind == protocol.ChatBroadcast && c.Text == "buyurun baza"
	})
	_ = cm
	// gems xərcləndi (A öz inventarını görür)
	collect(t, cA, map[byte]int{protocol.S2CInventory: 1}, 3*time.Second)

	// --- qapı qoy → hədəf təyin et → keç ---
	tx, ty := standTile(t, cA)
	doorX, doorY := tx+1, ty-1 // platforma üstündəki boş hava xanası
	wsSend(t, cA, protocol.Place{SessionID: sessA, TileX: doorX, TileY: doorY,
		Layer: protocol.LayerFG, ItemID: 8}.Encode())
	collect(t, cA, map[byte]int{protocol.S2CBlockUpdate: 1, protocol.S2CInventory: 1}, 3*time.Second)
	wsSend(t, cA, protocol.DoorSet{SessionID: sessA, TileX: doorX, TileY: doorY,
		TargetWorld: "dunya2"}.Encode())
	waitChatWhere(t, cA, 3*time.Second, func(c *protocol.ChatMsg) bool {
		return c.Text == "qapı təyin edildi"
	})

	// qapıdan keç → yeni LoginOK (dunya2) + WorldData
	wsSend(t, cA, protocol.DoorEnter{SessionID: sessA, TileX: doorX, TileY: doorY}.Encode())
	got := collect(t, cA, map[byte]int{protocol.S2CLoginOK: 1, protocol.S2CWorldData: 1, protocol.S2CInventory: 1}, 5*time.Second)
	r, _ := protocol.NewReader(got[protocol.S2CLoginOK][0])
	r.U32() // session
	r.U32() // player
	r.Str(protocol.MaxTokenLen)
	r.I16() // spawn x
	r.I16() // spawn y
	worldName, _ := r.Str(protocol.MaxNameLen)
	if worldName != "dunya2" {
		t.Fatalf("qapı dunya2-yə keçirməlidir: %s", worldName)
	}
	// WorldData header-i: [id][name][u16 w][u16 h][zlib...]
	wr, _ := protocol.NewReader(got[protocol.S2CWorldData][0])
	_ = wr.ID()
	wdName, _ := wr.Str(protocol.MaxNameLen)
	if wdName != "dunya2" {
		t.Fatalf("WorldData dunya2 olmalıdır: %s", wdName)
	}

	// /find: B Seyyah-ın yeni dünyasını görür
	time.Sleep(350 * time.Millisecond)
	wsSend(t, cB, protocol.Chat{SessionID: sessB, Text: "/find Seyyah"}.Encode())
	cm = waitChatWhere(t, cB, 3*time.Second, func(c *protocol.ChatMsg) bool {
		return c.Text == "Seyyah → dunya2"
	})
	_ = cm
}
