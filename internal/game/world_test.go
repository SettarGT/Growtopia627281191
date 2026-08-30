package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"
)

func TestDefaultWorldShape(t *testing.T) {
	w := NewDefaultWorld("start")
	if w.W != 100 || w.H != 60 {
		t.Fatalf("ölçü: %dx%d", w.W, w.H)
	}
	if w.Tile(50, 59) != BlockBedrock {
		t.Fatal("ən altda bedrock olmalıdır")
	}
	if w.Tile(0, 30) != BlockBedrock || w.Tile(99, 30) != BlockBedrock {
		t.Fatal("yan divarlar bedrock olmalıdır")
	}
	if !Breakable(w.Tile(50, 56)) {
		t.Fatal("səth torpaq olmalıdır")
	}
	// lava hovuzu: col 20, row 55 (4 blok enində)
	if w.Tile(20, 55) != BlockLava || w.Tile(23, 55) != BlockLava {
		t.Fatal("lava hovuzu gözlənilən yerdə deyil")
	}
	// obsidian: col 55, rows 52-54
	if w.Tile(55, 53) != BlockObsidian {
		t.Fatal("obsidian sütunu gözlənilən yerdə deyil")
	}
	// qapı overlay-də, öz xanası boş (platform üstündə ola bilər → y-i tap)
	doorY := -1
	for y := 0; y < w.H; y++ {
		if w.LayerTile(LayerOverlay, DoorCol, y) == BlockDoor {
			doorY = y
			break
		}
	}
	if doorY < 0 {
		t.Fatal("main door overlay-də tapılmadı")
	}
	if w.Tile(DoorCol, doorY) != BlockAir {
		t.Fatalf("qapının fg xanası boş olmalıdır (y=%d)", doorY)
	}
	if !w.SolidAt(DoorCol, doorY+1) {
		t.Fatalf("qapı altında solid blok olmalıdır (y=%d)", doorY+1)
	}
	// bg divar yerləşir və solid deyil
	if w.LayerTile(LayerBG, 50, 55) != BlockBgDirt {
		t.Fatal("bg divar gözlənilən yerdə deyil")
	}
	if w.SolidAt(50, 55) != true {
		t.Fatal("row 55 torpaq solid olmalıdır")
	}
}

func TestWorldBlobV2Roundtrip(t *testing.T) {
	w := NewDefaultWorld("start")
	w.SetLayerTile(LayerFG, 10, 20, BlockDirt)
	w.SetLayerTile(LayerBG, 10, 20, BlockBgDirt)
	w.SetLayerTile(LayerOverlay, 12, 21, BlockDoor)
	w.Revision = 42

	blob, err := w.EncodeBlob()
	if err != nil {
		t.Fatal(err)
	}
	// sıxılma sübutu: raw 3-layer blob-dan kiçik olmalıdır
	if len(blob) >= 5+LayerCount*w.W*w.H {
		t.Fatalf("zlib sıxılma işləmədi: raw=%d blob=%d", 5+LayerCount*w.W*w.H, len(blob))
	}

	got, err := DecodeBlob("start", blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.W != w.W || got.H != w.H {
		t.Fatalf("ölçü fərqi: %dx%d", got.W, got.H)
	}
	for l := 0; l < LayerCount; l++ {
		if !bytes.Equal(got.Layers[l], w.Layers[l]) {
			t.Fatalf("layer %d fərqlidir", l)
		}
	}
	if got.LayerTile(LayerFG, 10, 20) != BlockDirt || got.LayerTile(LayerBG, 10, 20) != BlockBgDirt {
		t.Fatal("dəyişdirilən tile-lər qayıtmadı")
	}
	if got.LayerTile(LayerOverlay, 12, 21) != BlockDoor {
		t.Fatal("overlay tile qayıtmadı")
	}
}

// v1 blob-ların (köhnə DB) v2-yə miqrasiyası.
func TestWorldBlobV1Migration(t *testing.T) {
	w, h := 4, 3
	tiles := []byte{1, 1, 1, 1, 3, 3, 3, 3, 1, 1, 1, 1}
	var raw bytes.Buffer
	var hdr [4]byte
	binary.LittleEndian.PutUint16(hdr[0:2], uint16(w))
	binary.LittleEndian.PutUint16(hdr[2:4], uint16(h))
	raw.Write(hdr[:])
	raw.Write(tiles)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(raw.Bytes())
	zw.Close()

	got, err := DecodeBlob("legacy", z.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if got.W != w || got.H != h {
		t.Fatalf("ölçü: %dx%d", got.W, got.H)
	}
	if got.LayerTile(LayerFG, 1, 1) != 3 {
		t.Fatalf("v1 fg miqrasiya olunmadı: %d", got.LayerTile(LayerFG, 1, 1))
	}
	if got.LayerTile(LayerBG, 0, 1) != 0 || got.LayerTile(LayerOverlay, 0, 1) != 0 {
		t.Fatal("miqrasiyada bg/overlay dolmamalıdır")
	}
	// bedrock çərçivə miqrasiyada əlavə olunur
	if got.Tile(0, 1) != BlockBedrock || got.Tile(1, 2) != BlockBedrock {
		t.Fatal("miqrasiya bedrock çərçivəni gücləndirməlidir")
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
	if !w.SolidAt(50, 60) {
		t.Fatal("böyük Y solid olmalıdır")
	}
	// lava non-solid hazard-dır
	if w.SolidAt(20, 55) {
		t.Fatal("lava non-solid olmalıdır (içindən düşmək olar)")
	}
}

func TestEnsureDoor(t *testing.T) {
	w := NewDefaultWorld("start")
	// qapını sil və üstünü bağla
	doorY := -1
	for y := 0; y < w.H; y++ {
		if w.LayerTile(LayerOverlay, DoorCol, y) == BlockDoor {
			doorY = y
			break
		}
	}
	if doorY < 0 {
		t.Fatal("qapı tapılmadı")
	}
	w.SetLayerTile(LayerOverlay, DoorCol, doorY, 0)
	w.EnsureDoor()
	if w.LayerTile(LayerOverlay, DoorCol, doorY) != BlockDoor {
		t.Fatal("EnsureDoor overlay qapını bərpa etməlidir")
	}
	if w.Tile(DoorCol, doorY) != 0 {
		t.Fatal("EnsureDoor qapı xanasını boşaltmalıdır")
	}
}

func TestBlockRegistry(t *testing.T) {
	if Blocks[BlockDirt].Hits != 1 || Blocks[BlockRock].Hits != 3 || Blocks[BlockObsidian].Hits != 10 {
		t.Fatal("vuruş sayı TDD ilə üst-üstə düşmür")
	}
	if Breakable(BlockBedrock) || Breakable(BlockDoor) {
		t.Fatal("bedrock/qapı qırılmaz olmalıdır")
	}
	if SolidBlock(BlockLava) || SolidBlock(BlockBgDirt) {
		t.Fatal("lava və bg divar solid deyil")
	}
	if !Blocks[BlockLava].Hazard {
		t.Fatal("lava hazard-dır")
	}
	if PlaceableOn(BlockBgDirt, LayerFG) || !PlaceableOn(BlockBgDirt, LayerBG) {
		t.Fatal("bg divar yalnız bg layer-ə qoyula bilər")
	}
	if PlaceableOn(BlockDoor, LayerOverlay) {
		t.Fatal("qapı item kimi qoyula bilməz (world obyektidir)")
	}
}
