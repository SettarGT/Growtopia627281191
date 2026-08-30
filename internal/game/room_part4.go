package game

// Room Part 4 (TDD §1-§7): kilidlər, ticarət, chat/komandalar, qapılar,
// dünya keçidi, mağaza, valyuta compress. BÜTÜN funksiyalar room actor
// goroutine-də çağrılır → döyüş yolu kilidsiz qalır, serializasiya zəmanəti
// actor-un özündədir.

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/settargt/gtcore/internal/protocol"
	"github.com/settargt/gtcore/internal/store"
)

// ---------------------------------------------------------------------------
// İcazə zənciri (TDD Part 4 §1) — hər punch/place üçün O(1)
// ---------------------------------------------------------------------------

// canBuild — TDD §1 icazə zənciri:
//  1. xana heç bir kilidin sahəsində deyil → HƏR KƏS icazəlidir;
//  2. xana kilid sahəsindədir → sahib və ya access list-də olan icazəlidir.
//
// World Lock varsa kiçik kilidlər PASİVDİR → EffectiveLockAt həmişə WL qaytarır.
func (r *Room) canBuild(pl *playerEnt, tx, ty int) bool {
	l := r.world.EffectiveLockAt(tx, ty)
	if l == nil {
		return true
	}
	return l.IsOwner(pl.name, pl.userID) || l.HasAccess(pl.name)
}

// denyTile — icazəsiz punch/place: qırmızı "punch effect" + notify (TDD §1).
func (r *Room) denyTile(sess SessionRef, tx, ty int) {
	r.mgr.punchesRejected.Add(1)
	sess.Send(protocol.TileDeny{TileX: uint16(tx), TileY: uint16(ty)}.Encode())
	sess.Send(protocol.Notify{Code: protocol.NotifyLocked}.Encode())
}

// lockInfoPacket — kiliddən LockInfo paketi qurur.
func lockInfoPacket(l *Lock) []byte {
	li := protocol.LockInfo{
		TileX:     uint16(l.TileX),
		TileY:     uint16(l.TileY),
		LockItem:  l.Item,
		OwnerName: l.OwnerName,
	}
	for name := range l.Access {
		if len(li.Access) >= protocol.MaxAccessNames {
			break
		}
		li.Access = append(li.Access, name)
	}
	return li.Encode()
}

// broadcastLockInfo — kilid vəziyyətini dünyadakı hamıya göndərir.
func (r *Room) broadcastLockInfo(l *Lock) {
	pkt := lockInfoPacket(l)
	for _, s := range r.sessions {
		s.Send(pkt)
	}
}

// sendLockInfos — join zamanı mövcud kilidləri yeni sessiyaya göndərir.
// LockItem=0 → kilid silindi (klient sahə rəngləməsini təmizləyir).
func (r *Room) sendLockInfos(sess SessionRef) {
	for _, l := range r.world.Locks {
		sess.Send(lockInfoPacket(l))
	}
}

// placeLock — kilid blokunu qoyur (TDD §1 qaydaları ilə):
//   - WL: dünyada artıq WL varsa rədd; qoyulunca kiçik kilidlər pasivləşir;
//   - Small/Big/Huge: mərkəz xanası başqa (özün olmayan) kilid sahəsindədirsə rədd;
//   - hamısı üçün: hədəf xana boş olmalıdır (fg), cooldown icazəlidir.
func (r *Room) placeLock(sess SessionRef, pl *playerEnt, p protocol.Place, tx, ty int) {
	reject := func() {
		r.mgr.placesRejected.Add(1)
		sess.Send(protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: p.Layer,
			BlockID: r.world.LayerTile(p.Layer, tx, ty)}.Encode())
	}
	// yalnız boş fg xanasına qoyulur
	if r.world.LayerTile(LayerFG, tx, ty) != BlockAir {
		reject()
		return
	}
	if p.Layer != LayerFG {
		reject()
		return
	}
	// mərkəz xanasının kilid vəziyyəti
	if cur := r.world.EffectiveLockAt(tx, ty); cur != nil {
		if !cur.IsOwner(pl.name, pl.userID) {
			// başqasının kilid sahəsinə kilid qoyulmur
			r.denyTile(sess, tx, ty)
			return
		}
	}
	// World Lock: dünyada yalnız BİR WL ola bilər
	if p.ItemID == ItemWorldLock && r.world.WorldLock() != nil {
		sess.Send(protocol.Notify{Code: protocol.NotifyLocked}.Encode())
		reject()
		return
	}
	// öz kilidinin üstünə üst-üstə kilid yox
	if r.world.LockAtTile(tx, ty) != nil {
		reject()
		return
	}
	// ATOMİK çıxarış — uğursuzsa kilid də qoyulmur
	if !pl.inv.RemoveItem(p.ItemID, 1) {
		reject()
		return
	}
	pl.invDirty = true
	l := r.world.PlaceLock(tx, ty, p.ItemID, pl.userID, pl.name)
	if l == nil {
		// nəzəri olaraq mümkün deyil — item geri qaytar
		pl.inv.AddItem(r.mgr.db, p.ItemID, 1)
		reject()
		return
	}
	r.dirty = true
	r.statDirty.Store(true)
	r.mgr.locksPlaced.Add(1)
	r.mgr.placesAccepted.Add(1)

	// hamıya: blok + kilid sahəsi
	bu := protocol.BlockUpdate{TileX: p.TileX, TileY: p.TileY, Layer: LayerFG, BlockID: byte(p.ItemID)}.Encode()
	for _, s := range r.sessions {
		s.Send(bu)
	}
	r.broadcastLockInfo(l)
	r.sendInventory(sess, pl)
	r.log.Info("lock placed", "by", pl.name, "item", r.mgr.db.ItemName(p.ItemID), "tx", tx, "ty", ty)
}

// punchLock — kilid blokuna vuruldu: yalnız SAHİB qıra bilər (TDD §1).
// Kiçik kilidin sahibi ayrıca: WL varsa WL sahibi qıra bilər (pasiv kilidlər
// WL sahibinin nəzarətindədir).
func (r *Room) punchLock(sess SessionRef, pl *playerEnt, tx, ty int, l *Lock) {
	canBreak := l.IsOwner(pl.name, pl.userID)
	if !canBreak && l.Item != ItemWorldLock {
		// pasiv kiçik kilid: WL sahibi qıra bilər
		if wl := r.world.WorldLock(); wl != nil && wl.IsOwner(pl.name, pl.userID) {
			canBreak = true
		}
	}
	if !canBreak {
		r.denyTile(sess, tx, ty)
		// proqnozu geri al — blok yerində qalır
		sess.Send(protocol.BlockUpdate{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG,
			BlockID: byte(l.Item)}.Encode())
		return
	}
	r.world.RemoveLock(tx, ty)
	r.dirty = true
	r.statDirty.Store(true)
	r.mgr.locksBroken.Add(1)

	// hamıya: blok yoxa çıxdı + kilid silindi siqnalı
	bu := protocol.BlockUpdate{TileX: uint16(tx), TileY: uint16(ty), Layer: LayerFG, BlockID: BlockAir}.Encode()
	rm := protocol.LockInfo{TileX: uint16(tx), TileY: uint16(ty), LockItem: 0}.Encode()
	for _, s := range r.sessions {
		s.Send(bu)
		s.Send(rm)
	}
	// kilid item-i drop kimi düşür
	r.spawnDrop(l.Item, 1, float64(tx)*TileSize+TileSize/2, float64(ty)*TileSize+TileSize/2-2)
	r.log.Info("lock broken", "by", pl.name, "item", r.mgr.db.ItemName(l.Item), "tx", tx, "ty", ty)
}

// lockManage — C2S 0x0D: access ver/ləğv (yalnız sahib; pasiv kilidlərdə WL sahibi).
func (r *Room) lockManage(sess SessionRef, p protocol.LockManage) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	l := r.world.LockAtTile(tx, ty)
	if l == nil {
		r.sysChat(sess, "bu xanada kilid yoxdur")
		return
	}
	canManage := l.IsOwner(pl.name, pl.userID)
	if !canManage && l.Item != ItemWorldLock {
		if wl := r.world.WorldLock(); wl != nil && wl.IsOwner(pl.name, pl.userID) {
			canManage = true
		}
	}
	if !canManage {
		r.denyTile(sess, tx, ty)
		return
	}
	name := strings.TrimSpace(p.Username)
	switch p.Action {
	case protocol.LockAddAccess:
		if !validUsernameShape(name) {
			r.sysChat(sess, "istifadəçi adı yanlışdır")
			return
		}
		if len(l.Access) >= protocol.MaxAccessNames {
			r.sysChat(sess, "access list doludur")
			return
		}
		if strings.EqualFold(name, l.OwnerName) {
			r.sysChat(sess, "sahib artıq tam icazəlidir")
			return
		}
		l.Access[strings.ToLower(name)] = struct{}{}
		r.dirty = true
		r.sysChat(sess, "access verildi: "+name)
	case protocol.LockRemoveAccess:
		if _, ok := l.Access[strings.ToLower(name)]; !ok {
			r.sysChat(sess, "bu oyunçunun access-i yoxdur")
			return
		}
		delete(l.Access, strings.ToLower(name))
		r.dirty = true
		r.sysChat(sess, "access ləğv edildi: "+name)
	default:
		return
	}
	r.broadcastLockInfo(l)
}

// validUsernameShape — 3-16 simvol, hərf/rəqəm (login qaydası ilə eyni).
func validUsernameShape(s string) bool {
	if len(s) < protocol.MinUsernameLen || len(s) > protocol.MaxUsernameLen {
		return false
	}
	for _, c := range s {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			return false
		}
	}
	return true
}

// validWorldNameShape — dünya adı: 1-20, hərf/rəqəz/_ (TDD §6).
func validWorldNameShape(s string) bool {
	if len(s) < 1 || len(s) > 20 {
		return false
	}
	for _, c := range s {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '_' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Ticarət (TDD Part 4 §4) — room actorunda, tam serializasiya olunmuş
// ---------------------------------------------------------------------------

// tradeState — bir aktiv ticarət (iki iştirakçı).
type tradeState struct {
	a, b   uint32 // entity id-lər
	offerA map[uint16]uint16
	offerB map[uint16]uint16
	accA   bool // offer mərhələsi təsdiqi
	accB   bool
	confA  bool // "DO YOU AGREE?" son təsdiq
	confB  bool
	locked bool // Lock mərhələsi: itemlər dəyişməz
}

// tradeInvite — gözləyən dəvət (30 saniyə etibarlı).
type tradeInvite struct {
	fromID   uint32
	fromName string
	expires  time.Time
}

const tradeInviteTTL = 30 * time.Second

// sysChat — sistem mesajı (yalnız bu sessiyaya).
func (r *Room) sysChat(sess SessionRef, text string) {
	sess.Send(protocol.ChatMsg{Name: "SYSTEM", Text: text, Kind: protocol.ChatSystem}.Encode())
}

// tradeReq — C2S 0x09: dəvət göndər / qəbul et (qarşı tərəf onsuz da dəvət
// edibsə → dərhal ticarət başlayır).
func (r *Room) tradeReq(sess SessionRef, p protocol.TradeReq) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	me := sess.ID()
	if p.Target == me {
		return
	}
	// hədəf bu dünyada onlayndırmı?
	target, ok := r.players[p.Target]
	if !ok {
		r.sysChat(sess, "bu oyunçu dünyada deyil")
		return
	}
	// onsuzda ticarətdəmi?
	if _, busy := r.trades[me]; busy {
		r.sysChat(sess, "artıq ticarətdəsan")
		return
	}
	if _, busy := r.trades[p.Target]; busy {
		r.sysChat(sess, "bu oyunçu artıq ticarətdədir")
		return
	}
	// qarşı tərəf məni dəvət edibsə → START
	if inv, ok := r.tradeInvites[me]; ok && inv.fromID == p.Target {
		delete(r.tradeInvites, me)
		r.startTrade(me, p.Target)
		return
	}
	// dəvəti yaz + bildir
	r.tradeInvites[p.Target] = tradeInvite{
		fromID:   me,
		fromName: pl.name,
		expires:  time.Now().Add(tradeInviteTTL),
	}
	if ts, ok := r.sessions[p.Target]; ok {
		ts.Send(protocol.TradeInvite{FromEntity: me, FromName: pl.name}.Encode())
	}
	_ = target
}

// startTrade — iki oyunçu arasında ticarət pəncərəsi açılır.
func (r *Room) startTrade(a, b uint32) {
	t := &tradeState{
		a:      a,
		b:      b,
		offerA: map[uint16]uint16{},
		offerB: map[uint16]uint16{},
	}
	r.trades[a] = t
	r.trades[b] = t
	// köhnə dəvətləri təmizlə
	delete(r.tradeInvites, a)
	delete(r.tradeInvites, b)
	r.sendTradeState(t, a)
	r.sendTradeState(t, b)
	r.log.Info("trade started", "a", a, "b", b)
}

// tradeStateFor — iştirakçı üçün paket (you/they perspektivi ilə).
func (r *Room) tradeStateFor(t *tradeState, me uint32) protocol.TradeState {
	ts := protocol.TradeState{Phase: protocol.TradePhaseOffer}
	youA := t.a == me
	if youA {
		ts.PartnerName = r.playerName(t.b)
		ts.YouAccepted = b2u8(t.accA)
		ts.TheyAccepted = b2u8(t.accB)
		ts.YouItems = offerToItems(t.offerA)
		ts.TheyItems = offerToItems(t.offerB)
	} else {
		ts.PartnerName = r.playerName(t.a)
		ts.YouAccepted = b2u8(t.accB)
		ts.TheyAccepted = b2u8(t.accA)
		ts.YouItems = offerToItems(t.offerB)
		ts.TheyItems = offerToItems(t.offerA)
	}
	if t.locked {
		ts.Phase = protocol.TradePhaseLock
	}
	return ts
}

func b2u8(b bool) byte {
	if b {
		return 1
	}
	return 0
}

func offerToItems(m map[uint16]uint16) []protocol.TradeItem {
	items := make([]protocol.TradeItem, 0, len(m))
	for id, c := range m {
		if c > 0 {
			items = append(items, protocol.TradeItem{ItemID: id, Count: c})
		}
	}
	return items
}

func (r *Room) playerName(id uint32) string {
	if pl, ok := r.players[id]; ok {
		return pl.name
	}
	return "?"
}

// sendTradeState — iştirakçılara cari vəziyyəti göndərir.
func (r *Room) sendTradeState(t *tradeState, only uint32) {
	for _, id := range []uint32{t.a, t.b} {
		if only != 0 && id != only {
			continue
		}
		if s, ok := r.sessions[id]; ok {
			s.Send(r.tradeStateFor(t, id).Encode())
		}
	}
}

// tradeOffer — C2S 0x0A: təklifi dəyiş (yalnız Offer mərhələsində;
// hər dəyişiklik İKİ tərəfin accept-ini sıfırlayır — TDD §4).
func (r *Room) tradeOffer(sess SessionRef, p protocol.TradeOffer) {
	me := sess.ID()
	t, ok := r.trades[me]
	if !ok {
		return
	}
	if t.locked {
		// Lock mərhələsində item dəyişməz — yalnız vəziyyəti geri göndər
		r.sendTradeState(t, me)
		return
	}
	pl := r.players[me]
	if pl == nil {
		return
	}
	myOffer, theirOffer := t.offerA, t.offerB
	if me == t.b {
		myOffer, theirOffer = t.offerB, t.offerA
	}
	switch p.Action {
	case protocol.TradeOfferAdd:
		if p.Count == 0 || !r.mgr.db.Known(p.ItemID) {
			return
		}
		// təklif + inventar həddi: təklifdəki mövcud + yeni ≤ inventarda olan
		invCount := pl.inv.Count(p.ItemID)
		cur := myOffer[p.ItemID]
		if uint32(cur)+uint32(p.Count) > uint32(invCount) {
			// kifayət etmir — yalnız resync
			r.sendTradeState(t, me)
			return
		}
		if _, exists := myOffer[p.ItemID]; !exists && len(myOffer) >= protocol.MaxTradeItems {
			r.sysChat(sess, "təklifdə maksimum 10 item növü ola bilər")
			return
		}
		myOffer[p.ItemID] = cur + p.Count
	case protocol.TradeOfferRemove:
		cur := myOffer[p.ItemID]
		if p.Count >= cur {
			delete(myOffer, p.ItemID)
		} else {
			myOffer[p.ItemID] = cur - p.Count
		}
	case protocol.TradeOfferClear:
		if me == t.a {
			t.offerA = map[uint16]uint16{}
		} else {
			t.offerB = map[uint16]uint16{}
		}
	default:
		return
	}
	_ = theirOffer
	// hər hansı dəyişiklik → accept-lər sıfırlanır
	t.accA, t.accB = false, false
	r.sendTradeState(t, 0)
}

// tradeAccept — C2S 0x0B.
// Phase=Offer: accept toggle (ikisi də accept → Lock mərhələsi);
// Phase=Lock : son "DO YOU AGREE?" təsdiqi — ikisi də təsdiqləsə ATOMİK icra.
func (r *Room) tradeAccept(sess SessionRef, p protocol.TradeAccept) {
	me := sess.ID()
	t, ok := r.trades[me]
	if !ok {
		return
	}
	switch p.Phase {
	case protocol.TradePhaseOffer:
		if t.locked {
			return
		}
		if me == t.a {
			t.accA = !t.accA
		} else {
			t.accB = !t.accB
		}
		if t.accA && t.accB {
			t.locked = true
			t.confA, t.confB = false, false
		}
		r.sendTradeState(t, 0)
	case protocol.TradePhaseLock:
		if !t.locked {
			return
		}
		if me == t.a {
			t.confA = true
		} else {
			t.confB = true
		}
		if t.confA && t.confB {
			r.executeTrade(t)
		} else {
			r.sendTradeState(t, 0)
		}
	}
}

// tradeCancel — C2S 0x0C: ləğv (rollback — heç nə köçməyib).
func (r *Room) tradeCancel(sess SessionRef, _ protocol.TradeCancel) {
	me := sess.ID()
	if t, ok := r.trades[me]; ok {
		r.endTrade(t, protocol.TradeCancelled)
	}
}

// cancelTradeFor — iştirakçı ayrıldı (disconnect/dünya keçidi) → rollback.
func (r *Room) cancelTradeFor(id uint32, result byte) {
	if t, ok := r.trades[id]; ok {
		r.endTrade(t, result)
	}
}

// clearInvitesFor — oyunçuya aid gözləyən dəvətləri sil.
func (r *Room) clearInvitesFor(id uint32) {
	delete(r.tradeInvites, id)
	for k, inv := range r.tradeInvites {
		if inv.fromID == id {
			delete(r.tradeInvites, k)
		}
	}
}

// endTrade — ticarəti bitirən və iştirakçılara bildirən ümumi yol.
// İştirakçıya TradeEnd + cari inventar (resync) göndərilir — rollback
// halında klient dərhal doğru vəziyyəti görür (TDD §4).
func (r *Room) endTrade(t *tradeState, result byte) {
	pkt := protocol.TradeEnd{Result: result}.Encode()
	for _, id := range []uint32{t.a, t.b} {
		if s, ok := r.sessions[id]; ok {
			s.Send(pkt)
			if pl, ok := r.players[id]; ok {
				r.sendInventory(s, pl)
			}
		}
		delete(r.trades, id)
	}
	if result != protocol.TradeDone {
		r.mgr.tradesFailed.Add(1)
	}
}

// executeTrade — ATOMİK transfer (TDD §4: millisaniyə, actor serializasiyası):
//  1. VERIFY — hər iki tərəfin təklifi cari inventarla üst-üstə düşürmü?
//  2. REMOVE — hər iki tərəfdən bütün təklif itemləri çıxarılır;
//  3. TRANSFER — əks tərəfə yazılır; overflow yerə drop olur (itki YOXDUR).
//
// Verify uğursuzsa → heç nə toxunulmur, TradeError + rollback.
func (r *Room) executeTrade(t *tradeState) {
	plA, okA := r.players[t.a]
	plB, okB := r.players[t.b]
	if !okA || !okB {
		r.endTrade(t, protocol.TradeError)
		return
	}
	// --- 1. VERIFY ---
	for id, c := range t.offerA {
		if plA.inv.Count(id) < c {
			r.endTrade(t, protocol.TradeError)
			r.sysChat(r.sessions[t.a], "ticarət ləğv edildi: itemlər artıq yoxdur")
			return
		}
	}
	for id, c := range t.offerB {
		if plB.inv.Count(id) < c {
			r.endTrade(t, protocol.TradeError)
			r.sysChat(r.sessions[t.b], "ticarət ləğv edildi: itemlər artıq yoxdur")
			return
		}
	}
	// --- 2. REMOVE (verify-dən sonra uğursuz ola bilməz) ---
	for id, c := range t.offerA {
		plA.inv.RemoveItem(id, c)
	}
	for id, c := range t.offerB {
		plB.inv.RemoveItem(id, c)
	}
	// --- 3. TRANSFER (overflow → drop, itki yoxdur) ---
	giveAll := func(from *playerEnt, to *playerEnt, toID uint32, offer map[uint16]uint16) {
		for id, c := range offer {
			added, leftover := to.inv.AddItem(r.mgr.db, id, c)
			_ = added
			if leftover > 0 {
				r.spawnDrop(id, leftover, to.state.X, to.state.Y-8)
			}
		}
		to.invDirty = true
		_ = from
		_ = toID
	}
	giveAll(plA, plB, t.b, t.offerA)
	giveAll(plB, plA, t.a, t.offerB)
	plA.invDirty = true
	plB.invDirty = true

	// Part 5 (TDD §4): "kim kimə nə verdi" audit qeydləri
	offerStr := func(offer map[uint16]uint16) string {
		parts := make([]string, 0, len(offer))
		for id, c := range offer {
			parts = append(parts, fmt.Sprintf("%s×%d", r.mgr.db.ItemName(id), c))
		}
		return strings.Join(parts, ", ")
	}
	if sa, ok := r.sessions[t.a]; ok {
		r.auditFor(sa, "trade", plB.name, 0, 0,
			"A verdi: ["+offerStr(t.offerA)+"] · A aldı: ["+offerStr(t.offerB)+"]")
	}

	if s, ok := r.sessions[t.a]; ok {
		r.sendInventory(s, plA)
	}
	if s, ok := r.sessions[t.b]; ok {
		r.sendInventory(s, plB)
	}
	r.mgr.tradesDone.Add(1)
	r.endTrade(t, protocol.TradeDone)
	if sa, ok := r.sessions[t.a]; ok {
		r.checkWealth(sa, plA)
	}
	if sb, ok := r.sessions[t.b]; ok {
		r.checkWealth(sb, plB)
	}
	r.log.Info("trade completed", "a", plA.name, "b", plB.name,
		"aItems", len(t.offerA), "bItems", len(t.offerB))
}

// ---------------------------------------------------------------------------
// Chat + komandalar (TDD Part 4 §5)
// ---------------------------------------------------------------------------

// chatRadiusPx — lokal chat üçün maksimum məsafə (6 xana).
const chatRadiusPx = 6 * TileSize

// chatCooldown — spam filtri.
const chatCooldown = 300 * time.Millisecond

// chat — C2S 0x08: normal mesaj (radius) və ya /komanda.
func (r *Room) chat(sess SessionRef, p protocol.Chat) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	text := strings.TrimSpace(p.Text)
	if text == "" || len(text) > protocol.MaxChatLen {
		sess.Send(protocol.Notify{Code: protocol.NotifyBadChat}.Encode())
		return
	}
	now := time.Now()
	if now.Sub(pl.lastChat) < chatCooldown {
		sess.Send(protocol.Notify{Code: protocol.NotifyBadChat}.Encode())
		return
	}
	// Part 5 (TDD §3): mute-li oyunçu chatda yaza bilməz
	if until := r.mgr.mutedUntil(pl.userID); !until.IsZero() {
		sess.Send(protocol.Notify{Code: protocol.NotifyMuted}.Encode())
		r.sysChat(sess, "siz mute-lənibsiz — "+until.Format("15:04:05")+" qədər")
		return
	}
	pl.lastChat = now
	r.mgr.chatsSeen.Add(1)

	if strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		// Part 5: admin əmrləri əvvəlcədən yoxlanılır (RBAC)
		if len(fields) > 0 && r.adminCommand(sess, pl, fields) {
			return
		}
		r.command(sess, pl, text)
		return
	}
	// lokal chat: radius daxilindəki oyunçular (+ Part 5 rolu)
	pkt := protocol.ChatMsg{EntityID: sess.ID(), Name: pl.name, Text: text,
		Kind: protocol.ChatLocal, Role: pl.role}.Encode()
	r2 := chatRadiusPx * chatRadiusPx // distPx kvadrat qaytarır
	for id, other := range r.players {
		if s, ok := r.sessions[id]; ok {
			if id == sess.ID() || distPx(other.state.X, other.state.Y, pl.state.X, pl.state.Y) <= r2 {
				s.Send(pkt)
			}
		}
	}
}

func distPx(x1, y1, x2, y2 float64) float64 {
	dx, dy := x1-x2, y1-y2
	return dx*dx + dy*dy
}

// command — /ping /respawn /find /trade /bc /help (TDD §5).
func (r *Room) command(sess SessionRef, pl *playerEnt, text string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/ping":
		r.sysChat(sess, "pong")
	case "/respawn":
		spawnX, spawnY := r.world.DoorSpawn()
		pl.state.X = spawnX
		pl.state.Y = spawnY
		pl.queue = pl.queue[:0]
		r.sysChat(sess, "respawn edildin")
	case "/find":
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /find <oyunçu>")
			return
		}
		name := fields[1]
		world, found := r.mgr.findPlayer(name)
		if !found {
			r.sysChat(sess, name+" onlayn deyil")
			return
		}
		r.sysChat(sess, name+" → "+world)
	case "/trade":
		if len(fields) < 2 {
			r.sysChat(sess, "istifadə: /trade <oyunçu>")
			return
		}
		name := strings.ToLower(fields[1])
		var targetID uint32
		found := false
		for id, other := range r.players {
			if id != sess.ID() && strings.EqualFold(other.name, name) {
				targetID, found = id, true
				break
			}
		}
		if !found {
			r.sysChat(sess, "bu oyunçu dünyada deyil")
			return
		}
		r.tradeReq(sess, protocol.TradeReq{SessionID: sess.ID(), Target: targetID})
	case "/bc":
		msg := strings.TrimSpace(strings.TrimPrefix(text, "/bc"))
		if msg == "" {
			r.sysChat(sess, "istifadə: /bc <mesaj>")
			return
		}
		cost := r.mgr.db.BroadcastCost()
		if !pl.inv.RemoveItem(ItemGems, uint16(cost)) {
			sess.Send(protocol.Notify{Code: protocol.NotifyNotEnoughGems}.Encode())
			r.sysChat(sess, fmt.Sprintf("/bc üçün %d gems lazımdır", cost))
			return
		}
		pl.invDirty = true
		r.sendInventory(sess, pl)
		r.mgr.broadcastChat(pl.name, msg)
		r.mgr.broadcasts.Add(1)
		r.log.Info("broadcast", "by", pl.name, "cost", cost)
	case "/help":
		r.sysChat(sess, "komandalar: /ping /respawn /find <ad> /trade <ad> /bc <mesaj>")
	default:
		r.sysChat(sess, "naməlum komanda: "+cmd+" (kömək üçün /help)")
	}
}

// ---------------------------------------------------------------------------
// Qapılar (TDD Part 4 §6)
// ---------------------------------------------------------------------------

// doorSet — C2S 0x0E: qapı atributlarını təyin et.
func (r *Room) doorSet(sess SessionRef, p protocol.DoorSet) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	if !r.world.InBounds(tx, ty) {
		return
	}
	block := r.world.LayerTile(LayerFG, tx, ty)
	if block != BlockDoorPlc {
		r.sysChat(sess, "bu xanada qapı yoxdur")
		return
	}
	attr := r.world.DoorAt(tx, ty)
	// redaktə haqqı: qapının SAHİBİ və ya kilid (varsa) üzərindən icazə
	if attr == nil || !attr.IsDoorOwner(pl.name, pl.userID) {
		if l := r.world.EffectiveLockAt(tx, ty); l == nil || !(l.IsOwner(pl.name, pl.userID) || l.HasAccess(pl.name)) {
			r.sysChat(sess, "bu qapını yalnız sahibi redaktə edə bilər")
			return
		}
	}
	target := strings.TrimSpace(p.TargetWorld)
	if target != "" && !validWorldNameShape(target) {
		r.sysChat(sess, "dünya adı yanlışdır (1-20, hərf/rəqəm/_)")
		return
	}
	doorID := strings.TrimSpace(p.DoorID)
	pass := p.Password
	ownerID, ownerName := int64(0), ""
	if attr != nil {
		ownerID, ownerName = attr.OwnerID, attr.OwnerName
	}
	r.world.SetDoorAttr(tx, ty, &DoorAttr{TargetWorld: target, DoorID: doorID, Password: pass,
		OwnerID: ownerID, OwnerName: ownerName})
	r.dirty = true
	r.sysChat(sess, "qapı təyin edildi")
	r.log.Info("door set", "by", pl.name, "tx", tx, "ty", ty, "target", target, "pass", pass != "")
}

// doorEnter — C2S 0x0F: qapıdan keç.
// Atributsız qapı + redaktə haqqı → klientə edit paneli üçün DoorInfo;
// şifrəli qapı → şifrə yoxlaması; atributlu → dünya keçidi.
func (r *Room) doorEnter(sess SessionRef, p protocol.DoorEnter) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	tx, ty := int(p.TileX), int(p.TileY)
	if !r.world.InBounds(tx, ty) {
		return
	}
	block := r.world.LayerTile(LayerFG, tx, ty)
	if block != BlockDoorPlc && block != BlockDoor {
		return
	}
	// yaxınlıq: qapıya toxunmalı (reach ±3 xana)
	if !inReachLoose(pl.state.X, pl.state.Y, tx, ty, 3) {
		return
	}
	attr := r.world.DoorAt(tx, ty)
	// redaktə haqqı: qapının SAHİBİ və ya kilid (varsa) üzərindən icazə
	canEdit := attr.IsDoorOwner(pl.name, pl.userID)
	if !canEdit {
		if l := r.world.EffectiveLockAt(tx, ty); l != nil && (l.IsOwner(pl.name, pl.userID) || l.HasAccess(pl.name)) {
			canEdit = true
		}
	}

	// əsas qapı və ya atributsuz qapı → dünya seçim paneli / edit
	if attr == nil || attr.TargetWorld == "" {
		if block == BlockDoor {
			// əsas qapı: həmişə dünya seçim paneli (keçid Sorğu dünyaya)
			sess.Send(protocol.DoorInfo{TileX: p.TileX, TileY: p.TileY}.Encode())
			return
		}
		if canEdit {
			hp := byte(0)
			tw, did := "", ""
			if attr != nil {
				tw, did = attr.TargetWorld, attr.DoorID
				if attr.Password != "" {
					hp = 1
				}
			}
			sess.Send(protocol.DoorInfo{TileX: p.TileX, TileY: p.TileY,
				TargetWorld: tw, DoorID: did, HasPassword: hp, Owned: 1}.Encode())
		} else {
			r.sysChat(sess, "bu qapının hədəfi təyin edilməyib")
		}
		return
	}

	// şifrə yoxlaması — yalnız qapının SAHİBİ şifrəsiz keçir (TDD §6)
	if attr.Password != "" && !attr.IsDoorOwner(pl.name, pl.userID) && p.Password != attr.Password {
		if p.Password == "" {
			sess.Send(protocol.DoorInfo{TileX: p.TileX, TileY: p.TileY,
				TargetWorld: attr.TargetWorld, HasPassword: 1}.Encode())
		} else {
			sess.Send(protocol.Notify{Code: protocol.NotifyDoorWrongPass}.Encode())
		}
		return
	}

	// keçid!
	r.mgr.SwitchPlayer(r, sess, attr.TargetWorld, attr.DoorID)
}

// inReachLoose — punch reach-indən bir az geniş toxunma radiusu.
func inReachLoose(px, py float64, tx, ty int, tiles int) bool {
	cx := float64(tx)*TileSize + TileSize/2
	cy := float64(ty)*TileSize + TileSize/2
	lim := float64(tiles) * TileSize
	return px > cx-lim && px < cx+lim && py > cy-lim-PlayerH && py < cy+lim+PlayerH
}

// ---------------------------------------------------------------------------
// Dünya keçidi (TDD Part 4 §6) — Manager tərəfi
// ---------------------------------------------------------------------------

// presenceSet/presenceDel/findPlayer — /find üçün onlayn reyestr.
func (m *Manager) presenceSet(userID int64, name, world string) {
	m.presenceMu.Lock()
	m.presence[userID] = presenceEnt{Name: name, World: world, UserID: userID}
	m.presenceMu.Unlock()
}

func (m *Manager) presenceDel(userID int64) {
	m.presenceMu.Lock()
	delete(m.presence, userID)
	m.presenceMu.Unlock()
}

// findPlayer — adla onlayn axtarış (case-insensitive). Dünya adı qaytarır.
// Part 5: görünməz moderatorlar /find-da da gizli qalır.
func (m *Manager) findPlayer(name string) (string, bool) {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	for _, si := range m.sessIdx {
		if strings.EqualFold(si.Name, name) {
			if si.Invisible {
				return "", false
			}
			return si.World, true
		}
	}
	return "", false
}

// broadcastChat — /bc: bütün room-ların bütün sessiyalarına.
func (m *Manager) broadcastChat(from, msg string) {
	pkt := protocol.ChatMsg{Name: from, Text: msg, Kind: protocol.ChatBroadcast}.Encode()
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		r.push(event{kind: evBroadcast, raw: pkt})
	}
}

// SwitchPlayer — room actor-dan çağrılır (evDoorEnter/evSwitchWorld handlerı):
//  1. cari dünyada SİNXRON save + detach (ticarət/dəvətlər təmizlənir);
//  2. hədəf dünyaya Join (yeni room actor-u evJoin götürəndə fresh inventar
//     yükləyir — sync save təmin edir ki, heç nə itmir);
//  3. sessiyanın room göstəricisi yeni otağa rebind edilir.
func (m *Manager) SwitchPlayer(from *Room, sess SessionRef, worldName, doorID string) {
	worldName = strings.TrimSpace(worldName)
	if !validWorldNameShape(worldName) {
		if s := from.sessions[sess.ID()]; s != nil {
			fromRoomSysChat(s, "dünya adı yanlışdır (1-20, hərf/rəqəm/_)")
		}
		return
	}
	id := sess.ID()

	// eyni dünya → yalnız spawn-a teleport
	if from.name == worldName {
		if pl := from.players[id]; pl != nil {
			spawnX, spawnY := from.world.DoorSpawn()
			pl.state.X = spawnX
			pl.state.Y = spawnY
			pl.queue = pl.queue[:0]
			fromRoomSysChat(sess, "spawn-a teleport edildin")
		}
		return
	}

	// 1. sinxron save (dünya keçidində itki OLMAMALIdır)
	if pl := from.players[id]; pl != nil {
		from.saveInventorySync(pl, id)
	}
	from.detach(id)

	// 2. hədəf otaq (lazımsa yaradılır) + join hadisəsi
	room, err := m.joinRoom(worldName)
	if err != nil {
		// geri qayıt: yenidən qoşul
		m.log.Warn("switch world failed", "target", worldName, "err", err)
		fromRoomSysChat(sess, "hədəf dünyaya keçid alınmadı: "+err.Error())
		m.joinRoomPush(from.name, sess)
		return
	}
	room.push(event{kind: evJoin, sess: sess, spawnAt: doorID})
	// sessiya artıq yeni otağa bağlı — gələcək paketlər oraya gedir
	sess.SetRoom(room)
	m.worldSwitches.Add(1)
	// Part 5: cross-room reyestr + audit qeydi
	m.sessUpdateWorld(id, worldName)
	m.audit(store.AuditEntry{Event: "world_switch", Actor: sess.Username(),
		Target: worldName, IP: sessIP(sess), HWID: sess.HWID(),
		Details: "doorID=" + doorID})
	m.log.Info("world switch", "user", sess.Username(), "from", from.name, "to", worldName, "door", doorID)
}

// fromRoomSysChat — manager tərəfindən sessiyaya sistem mesajı.
func fromRoomSysChat(sess SessionRef, text string) {
	sess.Send(protocol.ChatMsg{Name: "SYSTEM", Text: text, Kind: protocol.ChatSystem}.Encode())
}

// joinRoom — otağı tap/yarat (Join-in kilidli hissəsi; push etmədən).
func (m *Manager) joinRoom(worldName string) (*Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	room := m.rooms[worldName]
	if room == nil {
		world, err := m.loadWorld(worldName)
		if err != nil {
			return nil, err
		}
		room = newRoom(m, world)
		m.rooms[worldName] = room
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			room.Run()
		}()
	}
	return room, nil
}

// joinRoomPush — mövcud otağa join hadisəsi (geri qayıdış üçün).
func (m *Manager) joinRoomPush(worldName string, sess SessionRef) {
	m.mu.RLock()
	room := m.rooms[worldName]
	m.mu.RUnlock()
	if room != nil {
		room.push(event{kind: evJoin, sess: sess})
	}
}

// switchWorld — C2S 0x10 handlerı: adı yoxla → SwitchPlayer.
func (r *Room) switchWorld(sess SessionRef, p protocol.SwitchWorld) {
	if pl := r.players[sess.ID()]; pl == nil {
		return
	}
	r.mgr.SwitchPlayer(r, sess, p.WorldName, "")
}

// saveInventorySync — bloklaşdıran save (dünya keçidində zəruri).
func (r *Room) saveInventorySync(pl *playerEnt, sessionID uint32) {
	if !pl.invDirty || r.mgr.inv == nil {
		return
	}
	sess := r.sessions[sessionID]
	if sess == nil {
		return
	}
	raw, err := pl.inv.EncodeJSON()
	if err != nil {
		r.log.Warn("inventory encode failed", "err", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.mgr.inv.SaveInventory(ctx, sess.UserID(), raw); err != nil {
		r.log.Warn("inventory sync save failed", "err", err, "uid", sess.UserID())
		return
	}
	pl.invDirty = false
}

// ---------------------------------------------------------------------------
// Mağaza + compress (TDD Part 4 §3)
// ---------------------------------------------------------------------------

// storeBuy — C2S 0x11: gems → item. Atomik: gems çıxmadan item girmir.
func (r *Room) storeBuy(sess SessionRef, p protocol.StoreBuy) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	price, ok := r.mgr.db.StorePrice(p.ItemID)
	if !ok {
		r.sysChat(sess, "bu item mağazada yoxdur")
		return
	}
	count := p.Count
	if count == 0 {
		count = 1
	}
	total := int64(price) * int64(count)
	if total > 65535 {
		r.sysChat(sess, "çox böyük miqdar")
		return
	}
	// ATOMİK: əvvəl ödəniş, uğursuzsa heç nə
	if !pl.inv.RemoveItem(ItemGems, uint16(total)) {
		sess.Send(protocol.Notify{Code: protocol.NotifyNotEnoughGems}.Encode())
		r.sysChat(sess, fmt.Sprintf("%d üçün %d gems lazımdır",
			count, total))
		return
	}
	pl.invDirty = true
	added, leftover := pl.inv.AddItem(r.mgr.db, p.ItemID, count)
	if leftover > 0 {
		r.spawnDrop(p.ItemID, leftover, pl.state.X, pl.state.Y-8)
	}
	r.sendInventory(sess, pl)
	r.sysChat(sess, fmt.Sprintf("satın alındı: %s ×%d (%d gems)",
		r.mgr.db.ItemName(p.ItemID), added, total))
	r.auditFor(sess, "store_buy", "", int(p.ItemID), int(count),
		fmt.Sprintf("%d gems ödənildi", total))
	r.checkWealth(sess, pl)
	r.log.Info("store buy", "by", pl.name, "item", p.ItemID, "count", count, "gems", total)
}

// compress — C2S 0x12: 100 WL → 1 DL → 100 BGL və əksinə (TDD §3).
// Item_Count hər addımda dəqiq yoxlanılır — yarım əməliyyat YOXDUR.
func (r *Room) compress(sess SessionRef, p protocol.Compress) {
	pl := r.players[sess.ID()]
	if pl == nil {
		return
	}
	count := p.Count
	if count == 0 {
		count = 1
	}
	switch p.Action {
	case 0: // pack: N × (PacksCount ədəd item) → N ədəd hədəf
		into, packs, ok := r.mgr.db.PackOf(p.ItemID)
		if !ok {
			r.sysChat(sess, "bu item compress olunmur")
			return
		}
		need := int64(packs) * int64(count)
		if need > 65535 {
			r.sysChat(sess, "çox böyük miqdar")
			return
		}
		if !pl.inv.RemoveItem(p.ItemID, uint16(need)) {
			sess.Send(protocol.Notify{Code: protocol.NotifyNotEnoughItems}.Encode())
			r.sysChat(sess, fmt.Sprintf("%d ədəd %s lazımdır", need, r.mgr.db.ItemName(p.ItemID)))
			return
		}
		pl.invDirty = true
		added, leftover := pl.inv.AddItem(r.mgr.db, into, count)
		if leftover > 0 {
			r.spawnDrop(into, leftover, pl.state.X, pl.state.Y-8)
		}
		r.sendInventory(sess, pl)
		r.sysChat(sess, fmt.Sprintf("%d × %s → %d × %s", need,
			r.mgr.db.ItemName(p.ItemID), added, r.mgr.db.ItemName(into)))
	case 1: // unpack: N ədəd item → N × PacksCount ədəd mənbə
		from, packs, ok := r.mgr.db.UnpackOf(p.ItemID)
		if !ok {
			r.sysChat(sess, "bu item açılmır")
			return
		}
		if !pl.inv.RemoveItem(p.ItemID, count) {
			sess.Send(protocol.Notify{Code: protocol.NotifyNotEnoughItems}.Encode())
			r.sysChat(sess, fmt.Sprintf("%d ədəd %s lazımdır", count, r.mgr.db.ItemName(p.ItemID)))
			return
		}
		pl.invDirty = true
		give := int64(packs) * int64(count)
		if give > 65535 {
			// uçurumun qarşısı: böyük açılışda hissə-hissə drop
			r.sysChat(sess, "miqdar çox böyükdür, azalt")
			pl.inv.AddItem(r.mgr.db, p.ItemID, count) // geri qaytar
			pl.invDirty = true
			return
		}
		added, leftover := pl.inv.AddItem(r.mgr.db, from, uint16(give))
		if leftover > 0 {
			r.spawnDrop(from, leftover, pl.state.X, pl.state.Y-8)
		}
		r.sendInventory(sess, pl)
		r.sysChat(sess, fmt.Sprintf("%d × %s → %d × %s", count,
			r.mgr.db.ItemName(p.ItemID), added, r.mgr.db.ItemName(from)))
	default:
		return
	}
	r.log.Info("compress", "by", pl.name, "item", p.ItemID, "action", p.Action, "count", count)
}
