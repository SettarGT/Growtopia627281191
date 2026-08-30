package game

// TDD Part 4 unit testləri — kilid icazə zənciri, atomik trade, mağaza,
// compress, chat/komandalar, dünya keçidi. Handlerlər birbaşa çağrılır
// (aktyor goroutine-i yoxdur → test single-threaded, deterministik).

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// fakeSess — test sessiyası: göndərilən paketləri yadda saxlayır.
type fakeSess struct {
	id       uint32
	uid      int64
	name     string
	room     *Room
	out      [][]byte
	role     byte // Part 5: RBAC testləri üçün
	hwid     string
	kickCode byte // Part 5: Kick qeydi
	kickMsg  string
	kicked   bool
}

func (f *fakeSess) ID() uint32       { return f.id }
func (f *fakeSess) UserID() int64    { return f.uid }
func (f *fakeSess) Username() string { return f.name }
func (f *fakeSess) Token() string    { return "tok" }
func (f *fakeSess) Kind() string     { return "ws" }
func (f *fakeSess) Role() byte       { return f.role }
func (f *fakeSess) HWID() string     { return f.hwid }
func (f *fakeSess) SetRoom(r *Room)  { f.room = r }
func (f *fakeSess) Kick(code byte, msg string) {
	f.kickCode, f.kickMsg, f.kicked = code, msg, true
}
func (f *fakeSess) Send(b []byte) bool { f.out = append(f.out, append([]byte(nil), b...)); return true }

func (f *fakeSess) clear() { f.out = nil }

// has — bu paket id göndərilmişmi?
func (f *fakeSess) has(id byte) bool {
	for _, b := range f.out {
		if len(b) > 0 && b[0] == id {
			return true
		}
	}
	return false
}

// lastOf — sonuncu bu id-li paket.
func (f *fakeSess) lastOf(id byte) []byte {
	var last []byte
	for _, b := range f.out {
		if len(b) > 0 && b[0] == id {
			last = b
		}
	}
	return last
}

// newTestManagerPart4 — FileStore ilə manager + iki sessiya.
func newTestManagerPart4(t *testing.T) (*Manager, *Room, *fakeSess, *fakeSess) {
	t.Helper()
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	m := NewManager(fs, fs, logger, Options{SimRate: 30, SnapshotEvery: 1, SaveInterval: time.Hour, UnloadAfter: time.Hour})
	world := NewDefaultWorld("start", m.db)
	room := newRoom(m, world)
	m.mu.Lock()
	m.rooms[world.Name] = room // broadcast/switch m.rooms üzərindən işləyir
	m.mu.Unlock()
	a := &fakeSess{id: 101, uid: 1, name: "Ali"}
	b := &fakeSess{id: 102, uid: 2, name: "Veli"}
	a.SetRoom(room)
	b.SetRoom(room)
	return m, room, a, b
}

// findAirSurface — torpaq səthinin üstündəki boş fg xanası (aşağıdan yuxarı
// axtarılır ki, platformalar deyil, ƏSAS səth tapılsın).
func findAirSurface(w *World) (int, int) {
	for y := w.H - 4; y >= 1; y-- {
		for x := 2; x < w.W-2; x++ {
			if w.Tile(x, y) == BlockAir && w.Tile(x, y+1) == BlockDirt {
				return x, y
			}
		}
	}
	return 5, 1
}

// --------------------------------------------------------------------------- locks

// TDD Part 4 §1 — MILESTONE ssenarisi: WL qoyulur → başqası qıra bilmir →
// access verilir → qıra bilir → access ləğv → yenidən rədd.
func TestLockPermissionChain(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	// inventarları təmizlə və lazımi itemləri ver
	aPl, bPl := r.players[a.id], r.players[b.id]
	tx, ty := findAirSurface(r.world)
	// A-nı hədəf xananın yanına qoy (reach ±2)
	aPl.state.X = float64(tx)*32 + 16
	aPl.state.Y = float64(ty)*32 + 16
	bPl.state.X = float64(tx)*32 + 16
	bPl.state.Y = float64(ty)*32 + 16

	// 1. A WL qoyur
	r.place(a, protocol.Place{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG, ItemID: ItemWorldLock})
	if l := r.world.WorldLock(); l == nil || l.OwnerName != "Ali" {
		t.Fatal("WL qoyulmalıdır (sahib: Ali)")
	}
	if !a.has(protocol.S2CLockInfo) {
		t.Fatal("LockInfo broadcast olunmalıdır")
	}
	if r.world.Tile(tx, ty) != BlockWorldLock {
		t.Fatal("WL tile-da görünməlidir")
	}

	// 2. B WL sahəsində torpaq qırmağa çalışır → RƏDD (TileDeny + Notify)
	// hədəf: səthin ALTINDAKI qatı torpaq xanası (tx, ty+1)
	a.clear()
	b.clear()
	bx, by := tx, ty+1 // qatı blok, eyni WL sahəsində
	// B-nin inventarına torpaq qoy (place testi üçün)
	bPl.inv.AddItem(r.mgr.db, 1, 5)
	bPl.invDirty = true
	time.Sleep(210 * time.Millisecond) // punch cooldown
	r.punch(b, protocol.Punch{TileX: uint16(bx), TileY: uint16(by), Layer: LayerFG})
	if !b.has(protocol.S2CTileDeny) || !b.has(protocol.S2CNotify) {
		t.Fatal("icazəsiz punch → TileDeny + Notify gözlənilir")
	}
	if r.world.Tile(bx, by) == BlockAir {
		t.Fatal("blok qırılmamalıdır")
	}
	// 3. B place etməyə çalışır → RƏDD (səth üstündəki boş xana, WL içində)
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.place(b, protocol.Place{TileX: uint16(tx), TileY: uint16(ty - 1), Layer: LayerFG, ItemID: 1})
	if !b.has(protocol.S2CTileDeny) {
		t.Fatal("icazəsiz place → TileDeny gözlənilir")
	}
	if r.world.Tile(tx, ty-1) != BlockAir {
		t.Fatal("blok qoyulmamalıdır")
	}

	// 4. B WL blokunun özünə vurur → RƏDD (yalnız sahib qıra bilər)
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG})
	if !b.has(protocol.S2CTileDeny) || r.world.WorldLock() == nil {
		t.Fatal("WL qırılmamalıdır (yalnız sahib)")
	}

	// 5. A B-yə access verir
	a.clear()
	r.lockManage(a, protocol.LockManage{TileX: uint16(tx), TileY: uint16(ty),
		Action: protocol.LockAddAccess, Username: "Veli"})
	wl := r.world.WorldLock()
	if !wl.HasAccess("veli") {
		t.Fatal("access verilməli idi")
	}
	if !a.has(protocol.S2CLockInfo) {
		t.Fatal("access dəyişikliyi LockInfo ilə yayımlanmalıdır")
	}

	// 6. B indi qıra bilir (blok qırılır → BlockUpdate air)
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: uint16(bx), TileY: uint16(by), Layer: LayerFG})
	if b.has(protocol.S2CTileDeny) {
		t.Fatal("access-li oyunçu qıra bilməlidir")
	}
	if r.world.Tile(bx, by) != BlockAir {
		t.Fatalf("blok qırılmalı idi: %d", r.world.Tile(bx, by))
	}

	// 7. A access-i ləğv edir → B yenidən rədd
	r.lockManage(a, protocol.LockManage{TileX: uint16(tx), TileY: uint16(ty),
		Action: protocol.LockRemoveAccess, Username: "Veli"})
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty + 2), Layer: LayerFG})
	if !b.has(protocol.S2CTileDeny) {
		t.Fatal("access ləğvindən sonra punch rədd edilməlidir")
	}

	// 8. A öz WL-ni qırır → kilid silinir, item düşür
	time.Sleep(210 * time.Millisecond)
	a.clear()
	r.punch(a, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG})
	if r.world.WorldLock() != nil {
		t.Fatal("WL silinməlidir")
	}
	if !a.has(protocol.S2CDropSpawn) {
		t.Fatal("kilid item-i drop kimi düşməlidir")
	}
}

// Kiçik kilid: yalnız 4×4 sahə; kənarda icazə sərbəstdir; WL gələndə pasivləşir.
func TestSmallLockAndWorldLockPassive(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl, bPl := r.players[a.id], r.players[b.id]
	tx, ty := 50, 54 // səth üstü (torpaq 55-də başlayır)
	aPl.inv.AddItem(r.mgr.db, ItemSmallLock, 1)
	aPl.state.X, aPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	bPl.state.X, bPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	// A small lock qoyur
	r.place(a, protocol.Place{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG, ItemID: ItemSmallLock})
	if l := r.world.SmallLockAt(50, 56); l == nil {
		t.Fatal("small lock radius 2 → (50,56) daxildir")
	}
	if l := r.world.SmallLockAt(53, 54); l != nil {
		t.Fatal("(53,54) small lock sahəsindən kənardır")
	}
	// B kənar xanada qıra bilir (icazə sərbəst) — torpaq (55,55), kiliddən uzaq
	bPl.state.X, bPl.state.Y = float64(55)*32+16, float64(54)*32+16
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: 55, TileY: 55, Layer: LayerFG})
	if b.has(protocol.S2CTileDeny) {
		t.Fatal("kilid sahəsindən kənarda hər kəs sərbəstdir")
	}
	if r.world.Tile(55, 55) != BlockAir {
		t.Fatalf("kilid xaricində blok qırılmalı idi: %d", r.world.Tile(55, 55))
	}
	// B small lock-un öz tile-ına vurur → rədd (sahib deyil)
	bPl.state.X, bPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG})
	if !b.has(protocol.S2CTileDeny) || r.world.LockAtTile(tx, ty) == nil {
		t.Fatal("small lock-u yalnız sahibi qıra bilər")
	}
	// A WL qoyur (başqa yerdə, boş xanada)
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 1)
	wx, wy := 60, 54 // boş səth xanası
	aPl.state.X, aPl.state.Y = float64(wx)*32+16, float64(wy)*32+16
	r.place(a, protocol.Place{TileX: uint16(wx), TileY: uint16(wy), Layer: LayerFG, ItemID: ItemWorldLock})
	if r.world.WorldLock() == nil {
		t.Fatal("WL qoyulmalıdır")
	}
	// kiçik kilid pasiv: B small lock tile-ına vursa da WL qaydaları tətbiq olunur
	time.Sleep(210 * time.Millisecond)
	b.clear()
	r.punch(b, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG})
	if !b.has(protocol.S2CTileDeny) {
		t.Fatal("WL varkən B small lock-u qıra bilməz (pasiv, WL sahibinin nəzarətində)")
	}
	// WL sahibi small lock-u qıra bilər
	time.Sleep(210 * time.Millisecond)
	aPl.state.X, aPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	a.clear()
	r.punch(a, protocol.Punch{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG})
	if r.world.LockAtTile(tx, ty) != nil {
		t.Fatal("WL sahibi pasiv small lock-u qıra bilər")
	}
}

// İkinci WL qoyulması rədd edilməlidir.
func TestSecondWorldLockRejected(t *testing.T) {
	_, r, a, _ := newTestManagerPart4(t)
	r.joinAt(a, "")
	aPl := r.players[a.id]
	tx, ty := 40, 20
	aPl.state.X, aPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	r.place(a, protocol.Place{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG, ItemID: ItemWorldLock})
	if r.world.WorldLock() == nil {
		t.Fatal("birinci WL qoyulmalıdır")
	}
	// ikinci WL: başqa boş xana
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 1)
	x2, y2 := 45, 20
	aPl.state.X, aPl.state.Y = float64(x2)*32+16, float64(y2)*32+16
	r.place(a, protocol.Place{TileX: uint16(x2), TileY: uint16(y2), Layer: LayerFG, ItemID: ItemWorldLock})
	if len(r.world.Locks) != 1 {
		t.Fatalf("dünyada yalnız 1 WL ola bilər: %d", len(r.world.Locks))
	}
}

// --------------------------------------------------------------------------- trade

// TDD Part 4 §4 MILESTONE: 10 WL ↔ 500 torpaq — atomik, itkisiz.
func TestTradeAtomicExecution(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl, bPl := r.players[a.id], r.players[b.id]
	// hazırlıq: A-da 10 WL, B-də 500 torpaq
	aPl.inv = NewInventory(16)
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 10)
	bPl.inv = NewInventory(16)
	bPl.inv.AddItem(r.mgr.db, 1, 500)

	// dəvət: A → B, sonra B → A (qəbul)
	r.tradeReq(a, protocol.TradeReq{SessionID: a.id, Target: b.id})
	if !b.has(protocol.S2CTradeInvite) {
		t.Fatal("B dəvət almalıdır")
	}
	r.tradeReq(b, protocol.TradeReq{SessionID: b.id, Target: a.id})
	if _, ok := r.trades[a.id]; !ok {
		t.Fatal("qarşılıqlı dəvətdən sonra ticarət başlamalıdır")
	}

	// təkliflər: A 10 WL, B 500 torpaq
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 10})
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferAdd, ItemID: 1, Count: 200})
	// B 500-ü bir addımda verə bilməzmi? offer add count u16 — 500 OK
	b.clear()
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferRemove, ItemID: 1, Count: 200})
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferAdd, ItemID: 1, Count: 500})
	ts := r.tradeStateFor(r.trades[a.id], a.id)
	if len(ts.TheyItems) != 1 || ts.TheyItems[0].Count != 500 {
		t.Fatalf("B təklifi 500 torpaq olmalıdır: %+v", ts.TheyItems)
	}

	// offer dəyişəndə accept-lər sıfırlanır
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseOffer})
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferRemove, ItemID: 1, Count: 100}) // 500→400
	st := r.trades[a.id]
	if stAcc(st, a.id) {
		t.Fatal("offer dəyişikliyi accept-ləri sıfırlamalıdır")
	}
	// geri 400→500
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferAdd, ItemID: 1, Count: 100})

	// hər iki tərəf offer-i qəbul edir → Lock mərhələsi
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseOffer})
	r.tradeAccept(b, protocol.TradeAccept{SessionID: b.id, Phase: protocol.TradePhaseOffer})
	if !r.trades[a.id].locked {
		t.Fatal("hər iki accept → Lock mərhələsi")
	}
	// Lock mərhələsində offer dəyişməz
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 5})
	myOffer := stOffer(r.trades[a.id], a.id)
	if myOffer[ItemWorldLock] != 10 {
		t.Fatalf("Lock mərhələsində təklif dəyişməz: %v", myOffer)
	}

	// son təsdiqlər → ATOMİK icra
	a.clear()
	b.clear()
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseLock})
	r.tradeAccept(b, protocol.TradeAccept{SessionID: b.id, Phase: protocol.TradePhaseLock})

	if !a.has(protocol.S2CTradeEnd) || !b.has(protocol.S2CTradeEnd) {
		t.Fatal("hər iki tərəf TradeEnd almalıdır")
	}
	te, _ := protocol.DecodeTradeEnd(a.lastOf(protocol.S2CTradeEnd))
	if te.Result != protocol.TradeDone {
		t.Fatalf("nəticə TradeDone olmalıdır: %d", te.Result)
	}
	// yoxlamalar: A-da 500 torpaq, B-də 10 WL
	if c := aPl.inv.Count(1); c != 500 {
		t.Fatalf("A 500 torpaq almalıdır: %d", c)
	}
	if c := aPl.inv.Count(ItemWorldLock); c != 0 {
		t.Fatalf("A WL-ləri verməli idi: %d", c)
	}
	if c := bPl.inv.Count(ItemWorldLock); c != 10 {
		t.Fatalf("B 10 WL almalıdır: %d", c)
	}
	if c := bPl.inv.Count(1); c != 0 {
		t.Fatalf("B torpağı verməli idi: %d", c)
	}
	if _, ok := r.trades[a.id]; ok {
		t.Fatal("ticarət bitəndən sonra state təmizlənməlidir")
	}
}

// Disconnect → rollback: heç nə itmir, heç nə köçmür (TDD §4).
func TestTradeDisconnectRollback(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl, bPl := r.players[a.id], r.players[b.id]
	aPl.inv = NewInventory(16)
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 10)
	bPl.inv = NewInventory(16)
	bPl.inv.AddItem(r.mgr.db, 1, 500)

	r.tradeReq(a, protocol.TradeReq{SessionID: a.id, Target: b.id})
	r.tradeReq(b, protocol.TradeReq{SessionID: b.id, Target: a.id})
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 10})
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferAdd, ItemID: 1, Count: 500})
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseOffer})
	r.tradeAccept(b, protocol.TradeAccept{SessionID: b.id, Phase: protocol.TradePhaseOffer})
	// A son təsdiqi verir, B hələ verməyib → B disconnect
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseLock})
	a.clear()
	r.remove(b.id) // disconnect yolu

	if !a.has(protocol.S2CTradeEnd) {
		t.Fatal("qalan tərəf TradeEnd almalıdır")
	}
	te, _ := protocol.DecodeTradeEnd(a.lastOf(protocol.S2CTradeEnd))
	if te.Result != protocol.TradePartnerLeft {
		t.Fatalf("nəticə TradePartnerLeft olmalıdır: %d", te.Result)
	}
	if c := aPl.inv.Count(ItemWorldLock); c != 10 {
		t.Fatalf("rollback: A WL-lərini saxlamalıdır: %d", c)
	}
	if c := bPl.inv.Count(1); c != 500 {
		// b artıq silinib — amma inventar obyekti qalır
		t.Fatalf("rollback: B torpağı saxlamalıdır: %d", c)
	}
}

// Verify uğursuzluğu: təklif itemləri əskikdə TradeError + tam rollback.
func TestTradeVerifyFail(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl, bPl := r.players[a.id], r.players[b.id]
	aPl.inv = NewInventory(16)
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 10)
	bPl.inv = NewInventory(16)
	bPl.inv.AddItem(r.mgr.db, 1, 500)

	r.tradeReq(a, protocol.TradeReq{SessionID: a.id, Target: b.id})
	r.tradeReq(b, protocol.TradeReq{SessionID: b.id, Target: a.id})
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 10})
	r.tradeOffer(b, protocol.TradeOffer{SessionID: b.id, Action: protocol.TradeOfferAdd, ItemID: 1, Count: 500})
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseOffer})
	r.tradeAccept(b, protocol.TradeAccept{SessionID: b.id, Phase: protocol.TradePhaseOffer})

	// A təsdiqləyir, amma B təsdiqləməzdən əvvəl itemlərini kənara atır
	r.tradeAccept(a, protocol.TradeAccept{SessionID: a.id, Phase: protocol.TradePhaseLock})
	bPl.inv.RemoveItem(1, 400) // yalnız 100 qaldı
	a.clear()
	b.clear()
	r.tradeAccept(b, protocol.TradeAccept{SessionID: b.id, Phase: protocol.TradePhaseLock})

	te, _ := protocol.DecodeTradeEnd(a.lastOf(protocol.S2CTradeEnd))
	if te == nil || te.Result != protocol.TradeError {
		t.Fatalf("verify uğursuzluğu TradeError verməlidir: %+v", te)
	}
	if c := aPl.inv.Count(ItemWorldLock); c != 10 {
		t.Fatalf("rollback: A WL saxlamalıdır: %d", c)
	}
	if c := bPl.inv.Count(1); c != 100 {
		t.Fatalf("rollback: B 100 torpaq saxlamalıdır: %d", c)
	}
}

// Offer inventardakı sayı aşarsa rədd edilir.
func TestTradeOfferCappedByInventory(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl := r.players[a.id]
	aPl.inv = NewInventory(16)
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 3)
	r.tradeReq(a, protocol.TradeReq{SessionID: a.id, Target: b.id})
	r.tradeReq(b, protocol.TradeReq{SessionID: b.id, Target: a.id})
	// 10 təklif et, 3 var → rədd
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 10})
	st := r.trades[a.id]
	if _, ok := stOffer(st, a.id)[ItemWorldLock]; ok {
		t.Fatal("inventardan çox təklif qəbul edilməz")
	}
	// 3 təklif et → qəbul
	r.tradeOffer(a, protocol.TradeOffer{SessionID: a.id, Action: protocol.TradeOfferAdd, ItemID: ItemWorldLock, Count: 3})
	if stOffer(st, a.id)[ItemWorldLock] != 3 {
		t.Fatal("3 təklif qəbul edilməlidir")
	}
}

// --------------------------------------------------------------------------- store/compress

// TDD Part 4 §3 — 2000 gems → 1 WL; 100 WL → 1 DL; 1 DL → 100 WL.
func TestStoreBuyAndCompress(t *testing.T) {
	_, r, a, _ := newTestManagerPart4(t)
	r.joinAt(a, "")
	aPl := r.players[a.id]
	aPl.inv = NewInventory(16)
	aPl.inv.AddItem(r.mgr.db, ItemGems, 2000)

	// 1. gems catdırmır
	a.clear()
	r.storeBuy(a, protocol.StoreBuy{ItemID: ItemWorldLock, Count: 2})
	if c := aPl.inv.Count(ItemWorldLock); c != 0 {
		t.Fatal("gems çatmadıqda satış OLMAMALIdır")
	}
	if !a.has(protocol.S2CNotify) {
		t.Fatal("not-enough-gems notify gözlənilir")
	}
	// 2. dəqiq alış: 2000 gems → 1 WL
	a.clear()
	r.storeBuy(a, protocol.StoreBuy{ItemID: ItemWorldLock, Count: 1})
	if c := aPl.inv.Count(ItemWorldLock); c != 1 {
		t.Fatalf("1 WL alınmalıdır: %d", c)
	}
	if c := aPl.inv.Count(ItemGems); c != 0 {
		t.Fatalf("gems 0 olmalıdır: %d", c)
	}
	// 3. pack: 100 WL lazımdır, 1 var → rədd
	aPl.inv.AddItem(r.mgr.db, ItemWorldLock, 99) // cəmi 100
	a.clear()
	r.compress(a, protocol.Compress{ItemID: ItemWorldLock, Action: 1, Count: 2})
	if c := aPl.inv.Count(ItemWorldLock); c != 100 {
		t.Fatalf("pack uğursuz olmalıdır (200 lazımdır): %d", c)
	}
	// 4. pack: 100 WL → 1 DL
	a.clear()
	r.compress(a, protocol.Compress{ItemID: ItemWorldLock, Action: 0, Count: 1})
	if c := aPl.inv.Count(ItemWorldLock); c != 0 {
		t.Fatalf("100 WL xərclənməlidir: %d", c)
	}
	if c := aPl.inv.Count(ItemDiamLock); c != 1 {
		t.Fatalf("1 DL alınmalıdır: %d", c)
	}
	// 5. unpack: 1 DL → 100 WL
	r.compress(a, protocol.Compress{ItemID: ItemDiamLock, Action: 1, Count: 1})
	if c := aPl.inv.Count(ItemWorldLock); c != 100 {
		t.Fatalf("100 WL geri alınmalıdır: %d", c)
	}
	if c := aPl.inv.Count(ItemDiamLock); c != 0 {
		t.Fatalf("DL xərclənməlidir: %d", c)
	}
}

// --------------------------------------------------------------------------- chat

func TestChatLocalRadiusAndCommands(t *testing.T) {
	_, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	r.joinAt(b, "")
	aPl, bPl := r.players[a.id], r.players[b.id]
	// A və B yan-yana
	aPl.state.X, aPl.state.Y = 500, 700
	bPl.state.X, bPl.state.Y = 560, 700

	// lokal chat: B alır
	a.clear()
	b.clear()
	aPl.lastChat = time.Time{}
	r.chat(a, protocol.Chat{SessionID: a.id, Text: "salam"})
	if !b.has(protocol.S2CChat) {
		t.Fatal("yaxın oyunçu lokal chat almalıdır")
	}
	cm, _ := protocol.DecodeChatMsg(b.lastOf(protocol.S2CChat))
	if cm.Name != "Ali" || cm.Text != "salam" || cm.Kind != protocol.ChatLocal {
		t.Fatalf("chat paketi yanlışdır: %+v", cm)
	}

	// uzaq oyunçu almır
	bPl.state.X, bPl.state.Y = 5000, 700
	a.clear()
	b.clear()
	aPl.lastChat = time.Time{}
	r.chat(a, protocol.Chat{SessionID: a.id, Text: "sən eşitməməlisən"})
	if b.has(protocol.S2CChat) {
		t.Fatal("uzaq oyunçu lokal chat ALMAMALIdır")
	}
	bPl.state.X, bPl.state.Y = 560, 700

	// /ping
	a.clear()
	aPl.lastChat = time.Time{}
	r.chat(a, protocol.Chat{SessionID: a.id, Text: "/ping"})
	cm, _ = protocol.DecodeChatMsg(a.lastOf(protocol.S2CChat))
	if cm == nil || cm.Text != "pong" || cm.Kind != protocol.ChatSystem {
		t.Fatalf("/ping → sistem 'pong' gözlənilir: %+v", cm)
	}
	// /find
	aPl.lastChat = time.Time{}
	r.chat(a, protocol.Chat{SessionID: a.id, Text: "/find Veli"})
	cm, _ = protocol.DecodeChatMsg(a.lastOf(protocol.S2CChat))
	if cm == nil || cm.Text != "Veli → start" {
		t.Fatalf("/find nəticəsi: %+v", cm)
	}
	// /bc: gems xərclənir, mesaj gedir — AKTYOR üzərindən (broadcast eventlə)
	aPl.inv.AddItem(r.mgr.db, ItemGems, 100)
	a.clear()
	b.clear()
	go r.Run()                         // broadcast room eventləri ilə yayılır → aktyor lazımdır
	time.Sleep(350 * time.Millisecond) // /find-dən qalan chat cooldown-u keçsin
	r.push(event{kind: evChat, sess: a, p4: protocol.Chat{SessionID: a.id, Text: "/bc hamıya salam"}})
	pktB := waitFor(t, b, protocol.S2CChat, 2*time.Second, "/bc broadcast")
	cmB, _ := protocol.DecodeChatMsg(pktB)
	if cmB.Kind != protocol.ChatBroadcast || cmB.Text != "hamıya salam" || cmB.Name != "Ali" {
		t.Fatalf("broadcast paketi: %+v", cmB)
	}
	// gems xərci: A-nın Inventory paketindən yoxla
	invPktA := waitFor(t, a, protocol.S2CInventory, 2*time.Second, "/bc sonrası inventory")
	invA, _ := protocol.DecodeInventory(invPktA)
	gemsNow := uint16(0)
	for _, sl := range invA.Slots {
		if sl.ItemID == ItemGems {
			gemsNow += sl.Count
		}
	}
	if gemsNow != 2100-uint16(r.mgr.db.BroadcastCost()) { // 2000 starter + 100 əlavə - bc xərci
		t.Fatalf("/bc gems xərcməlidir: %d", gemsNow)
	}
	// gems yoxdursa /bc işləmir (system mesajı gəlir, broadcast yox)
	time.Sleep(350 * time.Millisecond)                    // chat cooldown
	aPl.inv.RemoveItem(ItemGems, aPl.inv.Count(ItemGems)) // aktyor A-nın invinə toxunmur artıq
	aPl.invDirty = true
	r.push(event{kind: evChat, sess: a, p4: protocol.Chat{SessionID: a.id, Text: "/bc tekrar"}})
	var lastSys string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pkt := a.lastOf(protocol.S2CChat); pkt != nil {
			if m, _ := protocol.DecodeChatMsg(pkt); m != nil && m.Kind == protocol.ChatSystem {
				lastSys = m.Text
				if strings.Contains(lastSys, "gems") {
					break
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(lastSys, "gems") {
		t.Fatalf("gems olmadan /bc xəta mesajı verməlidir: %q", lastSys)
	}
	// spam filtri (aktyor söz-sözsüz işləyir: 2 tez mesaj → ikisi rədd/rate-limit
	// izi). Bu hissədə yalnız system informasiya axını yoxlanılır.
	if gemsNow < 2000 {
		t.Fatalf("gems hesablanmalıdır: %d", gemsNow)
	}
}

func TestDoorAndWorldSwitch(t *testing.T) {
	m, r, a, b := newTestManagerPart4(t)
	r.joinAt(a, "")
	// A qapı qoyur (2 ədəd — ikincisi dunya2-də lazım olacaq)
	aPl := r.players[a.id]
	tx, ty := 30, 20
	aPl.state.X, aPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	aPl.inv.AddItem(r.mgr.db, BlockDoorItem, 3)
	r.place(a, protocol.Place{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG, ItemID: BlockDoorItem})
	if r.world.Tile(tx, ty) != BlockDoorPlc {
		t.Fatal("qapı qoyulmalıdır")
	}
	// atribut təyin et: hədəf dunya2 + şifrə
	r.doorSet(a, protocol.DoorSet{TileX: uint16(tx), TileY: uint16(ty), TargetWorld: "dunya2", Password: "sirre"})
	d := r.world.DoorAt(tx, ty)
	if d == nil || d.TargetWorld != "dunya2" || d.Password != "sirre" {
		t.Fatal("qapı atributları yazılmalıdır")
	}
	// doorID markerli qapı: dunya2-dən qayıdanda BURADA spawn olunacaq
	time.Sleep(210 * time.Millisecond) // place cooldown
	r.place(a, protocol.Place{TileX: uint16(tx + 2), TileY: uint16(ty), Layer: LayerFG, ItemID: BlockDoorItem})
	r.doorSet(a, protocol.DoorSet{TileX: uint16(tx + 2), TileY: uint16(ty), DoorID: "qapimagaza"})

	// B qoşulur, qapıya toxunur
	r.joinAt(b, "")
	bPl := r.players[b.id]
	bPl.state.X, bPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	bPl.inv.AddItem(m.db, ItemGems, 77) // keçiddən sonra da qalmalıdır

	// 1. şifrəsiz cəhd → DoorInfo (şifrə sorğusu), keçid YOX
	b.clear()
	r.doorEnter(b, protocol.DoorEnter{TileX: uint16(tx), TileY: uint16(ty)})
	if !b.has(protocol.S2CDoorInfo) {
		t.Fatal("şifrəsiz cəhd → DoorInfo (şifrə sorğusu)")
	}
	di, _ := protocol.DecodeDoorInfo(b.lastOf(protocol.S2CDoorInfo))
	if di.HasPassword != 1 {
		t.Fatal("DoorInfo şifrəli olduğunu bildirməlidir")
	}
	// yanlış şifrə → notify
	b.clear()
	r.doorEnter(b, protocol.DoorEnter{TileX: uint16(tx), TileY: uint16(ty), Password: "yanlis"})
	if !b.has(protocol.S2CNotify) {
		t.Fatal("yanlış şifrə → notify")
	}
	if b.room != nil && b.room.name == "dunya2" {
		t.Fatal("yanlış şifrə ilə keçid OLMAMALIdır")
	}
	// düzgün şifrə → keçid (dunya2 otağının aktyoru avtomatik yaranır)
	b.clear()
	r.doorEnter(b, protocol.DoorEnter{TileX: uint16(tx), TileY: uint16(ty), Password: "sirre"})

	// B artıq yeni otaqdadır — paketlər üçün poll
	waitFor(t, b, protocol.S2CWorldData, 2*time.Second, "dunya2 WorldData")
	if !b.has(protocol.S2CLoginOK) {
		t.Fatal("yeni dünya üçün LoginOK gözlənilir")
	}
	// keçid LoginOK-da dünya adı daşıyır
	world, _, _ := loginOKInfo(b.lastOf(protocol.S2CLoginOK))
	if world != "dunya2" {
		t.Fatalf("LoginOK dunya2 deməlidir: %s", world)
	}
	// inventar daşındı: 77 gems (itki YOX)
	invPkt := waitFor(t, b, protocol.S2CInventory, 2*time.Second, "dunya2 Inventory")
	inv, _ := protocol.DecodeInventory(invPkt)
	gems := uint16(0)
	for _, sl := range inv.Slots {
		if sl.ItemID == ItemGems {
			gems += sl.Count
		}
	}
	if gems != 77+2000 { // starter kit 2000 gems + 77 əlavə
		t.Fatalf("dünya keçidində item İTMƏMƏLİdir: gems=%d", gems)
	}
	// köhnə otaqda B yoxdur (aktyorsuz otaq — təhlükəsiz oxu)
	if _, ok := r.players[b.id]; ok {
		t.Fatal("B köhnə otaqdan silinməlidir")
	}
	// /find yeni dünyanı göstərir
	m.presenceMu.Lock()
	worldNow := ""
	for _, e := range m.presence {
		if e.Name == "Veli" {
			worldNow = e.World
		}
	}
	m.presenceMu.Unlock()
	if worldNow != "dunya2" {
		t.Fatalf("presence dunya2 göstərməlidir: %q", worldNow)
	}

	// 2. A (qapının sahibi) şifrəsiz keçir
	aPl.state.X, aPl.state.Y = float64(tx)*32+16, float64(ty)*32+16
	a.clear()
	r.doorEnter(a, protocol.DoorEnter{TileX: uint16(tx), TileY: uint16(ty)})
	invP := waitFor(t, a, protocol.S2CInventory, 2*time.Second, "A dunya2 inventory")
	if iv, err := protocol.DecodeInventory(invP); err == nil {
		dr, dm := uint16(0), uint16(0)
		for _, sl := range iv.Slots {
			if sl.ItemID == BlockDoorItem {
				dr += sl.Count
			}
			if sl.ItemID == 1 {
				dm += sl.Count
			}
		}
	}
	waitFor(t, a, protocol.S2CWorldData, 2*time.Second, "A dunya2 WorldData")
	if a.room == nil || a.room.name != "dunya2" {
		t.Fatal("A da dunya2-yə keçməlidir")
	}

	// 3. dunya2-də (REAL AKTYOR) A qayıdış qapısı qoyur — hadisələrlə
	r2 := a.room
	_, spawnX, spawnY := loginOKInfo(a.lastOf(protocol.S2CLoginOK))
	spawnTx := spawnX / 32
	spawnTy := spawnY / 32
	_ = spawnTy
	// DIQQƏT: spawn sütununda ƏSAS qapı (overlay) durur → qonşu sütun.
	// A platforma üstündə spawn ola bilər → A-nın SƏTRİNDƏKİ boş xananı seç.
	dtx, dty := spawnTx+1, spawnTy
	if r2.world.Tile(dtx, dty) != BlockAir {
		for y := spawnTy - 2; y <= spawnTy+2; y++ {
			if y >= 1 && y < r2.world.H-1 && r2.world.Tile(dtx, y) == BlockAir {
				dty = y
				break
			}
		}
	}
	// NOTE: world oxuma aktyorla yarışa girə bilər, amma dunya2 təzə yaradılib —
	// strukturu yalnız join dəyişir; burada yalnız oxuyuruq (test məqsədi üçün qəbul).
	r2.push(event{kind: evPlace, sess: a, place: protocol.Place{
		TileX: uint16(dtx), TileY: uint16(dty), Layer: LayerFG, ItemID: BlockDoorItem}})
	bu := waitFor(t, a, protocol.S2CBlockUpdate, 2*time.Second, "dunya2 qapı BlockUpdate")
	if b, err := protocol.DecodeBlockUpdate(bu); err == nil && b.BlockID != BlockDoorPlc {
		t.Fatalf("qapı bloku qoyulmalıdır: %+v", b)
	}
	r2.push(event{kind: evDoorSet, sess: a, p4: protocol.DoorSet{
		TileX: uint16(dtx), TileY: uint16(dty), TargetWorld: "start", DoorID: "qapimagaza"}})
	waitFor(t, a, protocol.S2CChat, 2*time.Second, "door set cavabı")

	// "start" otağına aktyor başlat — geri qayıdış üçün
	go r.Run()

	// keçid: start-a, qapı id ilə
	a.clear()
	r2.push(event{kind: evDoorEnter, sess: a, p4: protocol.DoorEnter{
		TileX: uint16(dtx), TileY: uint16(dty)}})
	waitFor(t, a, protocol.S2CWorldData, 2*time.Second, "start WorldData (geri qayıdış)")
	world2, spawn2x, _ := loginOKInfo(a.lastOf(protocol.S2CLoginOK))
	if world2 != "start" {
		t.Fatalf("A start-a qayıtmalıdır: %s", world2)
	}
	// spawn hədəfi: LoginOK-dakı SpawnX marker qapının sütununda (tx+2) olmalıdır
	if abs64(float64(spawn2x)-float64(tx+2)*32-16) > 4*32 {
		t.Fatalf("doorID spawn marker qapının yanında olmalıdır: x=%d (qapı %d)", spawn2x, tx+2)
	}
}

// loginOKInfo — LoginOK paketindən dünya adı + spawn (test parseri).
func loginOKInfo(b []byte) (world string, spawnX, spawnY int) {
	r, err := protocol.NewReader(b)
	if err != nil {
		return "", 0, 0
	}
	r.U32() // session
	r.U32() // player
	r.Str(512)
	sx, _ := r.I16()
	sy, _ := r.I16()
	world, _ = r.Str(protocol.MaxNameLen)
	return world, int(sx), int(sy)
}

// waitFor — sessiyada bu id-li paket gələnə qədər gözlə (aktyor testləri üçün).
func waitFor(t *testing.T, f *fakeSess, id byte, timeout time.Duration, what string) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for i := len(f.out) - 1; i >= 0; i-- {
			if len(f.out[i]) > 0 && f.out[i][0] == id {
				return f.out[i]
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	ids := ""
	for _, pkt := range f.out {
		if len(pkt) > 0 {
			ids += fmt.Sprintf("0x%02x ", pkt[0])
		}
	}
	t.Fatalf(" gözləmə zaman aşdı: %s (0x%02x) — alınan: %s", what, id, ids)
	return nil
}

func abs64(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// stAcc — iştirakçının accept vəziyyəti (a/b adlandırmadan asılı olmayaraq).
func stAcc(t *tradeState, id uint32) bool {
	if t.a == id {
		return t.accA
	}
	return t.accB
}

// stOffer — iştirakçının təklif map-i.
func stOffer(t *tradeState, id uint32) map[uint16]uint16 {
	if t.a == id {
		return t.offerA
	}
	return t.offerB
}
