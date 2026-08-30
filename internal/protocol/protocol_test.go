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
