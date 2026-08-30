package game

import (
	"bytes"
	"testing"
)

func TestDefaultWorldShape(t *testing.T) {
	w := NewDefaultWorld("start")
	if w.W != 100 || w.H != 54 {
		t.Fatalf("ölçü: %dx%d", w.W, w.H)
	}
	if w.Tile(50, 53) != BlockBedrock {
		t.Fatal("ən altda bedrock olmalıdır")
	}
	if !Breakable(w.Tile(50, 49)) {
		t.Fatal("səth torpaq olmalıdır")
	}
}

func TestWorldBlobRoundtrip(t *testing.T) {
	w := NewDefaultWorld("start")
	w.SetTile(10, 20, BlockDirt)
	w.Revision = 42

	blob, err := w.EncodeBlob()
	if err != nil {
		t.Fatal(err)
	}
	// sıxılma sübutu: 5404 raw bayt daha kiçik blob-a düşməlidir
	if len(blob) >= 4+w.W*w.H {
		t.Fatalf("zlib sıxılma işləmədi: raw=%d blob=%d", 4+w.W*w.H, len(blob))
	}

	got, err := DecodeBlob("start", blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.W != w.W || got.H != w.H {
		t.Fatalf("ölçü fərqi: %dx%d", got.W, got.H)
	}
	if !bytes.Equal(got.Tiles, w.Tiles) {
		t.Fatal("tile-lər fərqlidir")
	}
	if got.Tile(10, 20) != BlockDirt {
		t.Fatal("dəyişdirilən tile qayıtmadı")
	}
}

func TestWorldBlobRejectsGarbage(t *testing.T) {
	if _, err := DecodeBlob("x", []byte("not-zlib")); err == nil {
		t.Fatal("zibillə rədd edilməlidir")
	}
	if _, err := DecodeBlob("x", nil); err == nil {
		t.Fatal("boş blob rədd edilməlidir")
	}
}

func TestSolidAtBounds(t *testing.T) {
	w := NewDefaultWorld("start")
	if !w.SolidAt(-1, 10) {
		t.Fatal("sol divar solid olmalıdır")
	}
	if !w.SolidAt(100, 10) {
		t.Fatal("sağ divar solid olmalıdır")
	}
	if w.SolidAt(50, -5) {
		t.Fatal("göy açıq olmalıdır")
	}
}
