package protocol

import (
	"bytes"
	"testing"
)

func TestLoginRoundtrip(t *testing.T) {
	p := &Login{Version: 1, Mode: LoginModeRegister, Username: "Settar", Secret: "parol123", HWID: "web-abc"}
	b := p.Encode()
	got, err := DecodeLogin(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "Settar" || got.Secret != "parol123" || got.HWID != "web-abc" || got.Mode != LoginModeRegister {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
}

func TestSnapshotRoundtrip(t *testing.T) {
	p := Snapshot{
		ServerTick: 4242, LastInputSeq: 991,
		AckX: -320, AckY: 1200, AckVX: 96, AckVY: -300,
		Entities: []Entity{
			{ID: 7, X: 100, Y: 200, State: StateFacingRight | StateOnGround},
			{ID: 8, X: -100, Y: -200, State: StateMoving},
		},
	}
	got, err := DecodeSnapshot(p.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if got.ServerTick != p.ServerTick || got.LastInputSeq != p.LastInputSeq {
		t.Fatalf("tick/seq mismatch: %+v", got)
	}
	if got.AckX != -320 || got.AckY != 1200 || got.AckVY != -300 {
		t.Fatalf("ack mismatch: %+v", got)
	}
	if len(got.Entities) != 2 || got.Entities[0].ID != 7 || got.Entities[1].X != -100 {
		t.Fatalf("entities mismatch: %+v", got.Entities)
	}
	if got.Entities[0].State != (StateFacingRight|StateOnGround) {
		t.Fatalf("state mismatch: %b", got.Entities[0].State)
	}
}

func TestSmallPackets(t *testing.T) {
	// input: id + u32 + u32 + u8 = 10 bytes
	in := Input{SessionID: 3, Seq: 42, Mask: InputLeft | InputJump}
	if len(in.Encode()) != 10 {
		t.Fatalf("input packet should be 10 bytes, got %d", len(in.Encode()))
	}
	got, err := DecodeInput(in.Encode())
	if err != nil || got.Seq != 42 || got.Mask != (InputLeft|InputJump) {
		t.Fatalf("input roundtrip failed: %+v %v", got, err)
	}

	pg := Pong{ClientTime: 123456, ServerTime: 654321}
	if len(pg.Encode()) != 9 {
		t.Fatalf("pong should be 9 bytes, got %d", len(pg.Encode()))
	}

	bu := BlockUpdate{TileX: 55, TileY: 44, Layer: 1, BlockID: BlockAirProbe}
	if len(bu.Encode()) != 7 {
		t.Fatalf("block update should be 7 bytes, got %d", len(bu.Encode()))
	}
	gotBU, err := DecodeBlockUpdate(bu.Encode())
	if err != nil || gotBU.Layer != LayerBG || gotBU.BlockID != 0 {
		t.Fatalf("block update roundtrip failed: %+v %v", gotBU, err)
	}
}

const BlockAirProbe byte = 0

func TestMalformedPackets(t *testing.T) {
	if _, err := NewReader(nil); err == nil {
		t.Fatal("empty packet must fail")
	}
	if _, err := DecodeInput([]byte{C2SInput, 1, 2}); err == nil {
		t.Fatal("truncated input must fail")
	}
	// oversized packet
	big := make([]byte, MaxPacketSize+100)
	if _, err := NewReader(big); err == nil {
		t.Fatal("oversized packet must fail")
	}
	// wrong packet id
	if _, err := DecodeInput((&Ping{}).Encode()); err == nil {
		t.Fatal("wrong id must fail")
	}
}

func TestWorldDataCarriesBlob(t *testing.T) {
	wd := WorldData{Name: "start", W: 100, H: 54, Zlib: []byte{1, 2, 3, 4, 5}}
	b := wd.Encode()
	// header: id + nameLen + name + w + h then raw rest
	if !bytes.HasSuffix(b, wd.Zlib) {
		t.Fatal("world blob must be the packet tail")
	}
	r, _ := NewReader(b)
	_ = r.ID()
	name, _ := r.Str(MaxNameLen)
	w, _ := r.U16()
	h, _ := r.U16()
	if name != "start" || w != 100 || h != 54 {
		t.Fatalf("world header mismatch: %s %d %d", name, w, h)
	}
}

// ---------------------------------------------------------------------------
// Part 4 (protokol v4) — roundtrip testləri
// ---------------------------------------------------------------------------

func TestV4Roundtrips(t *testing.T) {
	// Chat
	c := Chat{SessionID: 7, Text: "salam dünya /ping"}
	if c2, err := DecodeChat(c.Encode()); err != nil || c2.Text != c.Text || c2.SessionID != 7 {
		t.Fatalf("chat roundtrip: %v %+v", err, c2)
	}
	// S2C chat
	cm := ChatMsg{EntityID: 7, Name: "Ali", Text: "salamlar", Kind: ChatBroadcast}
	if cm2, err := DecodeChatMsg(cm.Encode()); err != nil || cm2.Kind != ChatBroadcast || cm2.Name != "Ali" {
		t.Fatalf("chatmsg roundtrip: %v %+v", err, cm2)
	}
	// Trade
	tr := TradeReq{SessionID: 1, Target: 2}
	if tr2, err := DecodeTradeReq(tr.Encode()); err != nil || tr2.Target != 2 {
		t.Fatalf("tradereq roundtrip: %v %+v", err, tr2)
	}
	to := TradeOffer{SessionID: 1, Action: TradeOfferAdd, ItemID: 20, Count: 10}
	if to2, err := DecodeTradeOffer(to.Encode()); err != nil || to2.Action != TradeOfferAdd || to2.Count != 10 {
		t.Fatalf("tradeoffer roundtrip: %v %+v", err, to2)
	}
	ta := TradeAccept{SessionID: 1, Phase: TradePhaseLock}
	if ta2, err := DecodeTradeAccept(ta.Encode()); err != nil || ta2.Phase != TradePhaseLock {
		t.Fatalf("tradeaccept roundtrip: %v %+v", err, ta2)
	}
	tc := TradeCancel{SessionID: 1}
	if tc2, err := DecodeTradeCancel(tc.Encode()); err != nil || tc2.SessionID != 1 {
		t.Fatalf("tradecancel roundtrip: %v %+v", err, tc2)
	}
	ti := TradeInvite{FromEntity: 9, FromName: "Veli"}
	if ti2, err := DecodeTradeInvite(ti.Encode()); err != nil || ti2.FromName != "Veli" {
		t.Fatalf("tradeinvite roundtrip: %v %+v", err, ti2)
	}
	te := TradeEnd{Result: TradePartnerLeft}
	if te2, err := DecodeTradeEnd(te.Encode()); err != nil || te2.Result != TradePartnerLeft {
		t.Fatalf("tradeend roundtrip: %v %+v", err, te2)
	}
	// Locks
	lm := LockManage{SessionID: 1, TileX: 10, TileY: 12, Action: LockAddAccess, Username: "Veli"}
	if lm2, err := DecodeLockManage(lm.Encode()); err != nil || lm2.Username != "Veli" || lm2.Action != LockAddAccess {
		t.Fatalf("lockmanage roundtrip: %v %+v", err, lm2)
	}
	li := LockInfo{TileX: 10, TileY: 12, LockItem: 20, OwnerName: "Ali", Access: []string{"Veli", "Aysel"}}
	li2, err := DecodeLockInfo(li.Encode())
	if err != nil || len(li2.Access) != 2 || li2.Access[1] != "Aysel" || li2.OwnerName != "Ali" {
		t.Fatalf("lockinfo roundtrip: %v %+v", err, li2)
	}
	td := TileDeny{TileX: 5, TileY: 6, Reason: 0}
	if td2, err := DecodeTileDeny(td.Encode()); err != nil || td2.TileX != 5 {
		t.Fatalf("tiledeny roundtrip: %v %+v", err, td2)
	}
	// Doors
	ds := DoorSet{SessionID: 1, TileX: 4, TileY: 5, TargetWorld: "dunya2", DoorID: "qapi1", Password: "sirre"}
	if ds2, err := DecodeDoorSet(ds.Encode()); err != nil || ds2.TargetWorld != "dunya2" || ds2.Password != "sirre" {
		t.Fatalf("doorset roundtrip: %v %+v", err, ds2)
	}
	de := DoorEnter{SessionID: 1, TileX: 4, TileY: 5, Password: "sirre"}
	if de2, err := DecodeDoorEnter(de.Encode()); err != nil || de2.Password != "sirre" {
		t.Fatalf("doorenter roundtrip: %v %+v", err, de2)
	}
	di := DoorInfo{TileX: 4, TileY: 5, TargetWorld: "dunya2", DoorID: "q1", HasPassword: 1, Owned: 1}
	if di2, err := DecodeDoorInfo(di.Encode()); err != nil || di2.HasPassword != 1 || di2.Owned != 1 {
		t.Fatalf("doorinfo roundtrip: %v %+v", err, di2)
	}
	// World switch / store / compress
	sw := SwitchWorld{SessionID: 1, WorldName: "BUYUK"}
	if sw2, err := DecodeSwitchWorld(sw.Encode()); err != nil || sw2.WorldName != "BUYUK" {
		t.Fatalf("switchworld roundtrip: %v %+v", err, sw2)
	}
	sb := StoreBuy{SessionID: 1, ItemID: 20, Count: 3}
	if sb2, err := DecodeStoreBuy(sb.Encode()); err != nil || sb2.Count != 3 {
		t.Fatalf("storebuy roundtrip: %v %+v", err, sb2)
	}
	cp := Compress{SessionID: 1, ItemID: 20, Action: 1, Count: 2}
	if cp2, err := DecodeCompress(cp.Encode()); err != nil || cp2.Action != 1 {
		t.Fatalf("compress roundtrip: %v %+v", err, cp2)
	}
}

func TestV4TradeStateRoundtrip(t *testing.T) {
	ts := TradeState{
		Phase: TradePhaseLock, PartnerName: "Veli", YouAccepted: 1, TheyAccepted: 0,
		YouItems:   []TradeItem{{20, 10}, {1, 500}},
		TheyItems:  []TradeItem{{3, 7}},
	}
	ts2, err := DecodeTradeState(ts.Encode())
	if err != nil {
		t.Fatalf("tradestate roundtrip xətası: %v", err)
	}
	if ts2.Phase != TradePhaseLock || ts2.PartnerName != "Veli" || ts2.YouAccepted != 1 {
		t.Fatalf("tradestate sahələri: %+v", ts2)
	}
	if len(ts2.YouItems) != 2 || ts2.YouItems[1].ItemID != 1 || ts2.YouItems[1].Count != 500 {
		t.Fatalf("youItems: %+v", ts2.YouItems)
	}
	if len(ts2.TheyItems) != 1 || ts2.TheyItems[0].Count != 7 {
		t.Fatalf("theyItems: %+v", ts2.TheyItems)
	}
}

func TestV4Malformed(t *testing.T) {
	// kəsilmiş paketlər rədd edilməlidir
	if _, err := DecodeChat([]byte{C2SChat, 1, 2}); err == nil {
		t.Fatal("truncated chat must fail")
	}
	if _, err := DecodeTradeState([]byte{S2CTradeState, 0}); err == nil {
		t.Fatal("truncated tradestate must fail")
	}
	if _, err := DecodeLockInfo([]byte{S2CLockInfo, 0, 1, 2, 3, 4, 5, 6, 7, 2, 3, 'a'}); err == nil {
		t.Fatal("truncated lockinfo must fail")
	}
	if _, err := DecodeTradeOffer((&Chat{}).Encode()); err == nil {
		t.Fatal("wrong id must fail")
	}
}
