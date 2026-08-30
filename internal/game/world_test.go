package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"
	"time"
)

// db — testlər üçün standart item bazası.
func db() *ItemDB { return DefaultItemDB() }

func TestDefaultWorldShape(t *testing.T) {
	w := NewDefaultWorld("start", db())
	if w.W != 100 || w.H != 60 {
		t.Fatalf("ölçü: %dx%d", w.W, w.H)
	}
	if w.Tile(50, 59) != BlockBedrock {
		t.Fatal("ən altda bedrock olmalıdır")
	}
	if w.Tile(0, 30) != BlockBedrock || w.Tile(99, 30) != BlockBedrock {
		t.Fatal("yan divarlar bedrock olmalıdır")
	}
	if d := db(); d.TileHits(w.Tile(50, 56)) <= 0 {
		t.Fatal("səth torpaq olmalıdır (qırıla bilən)")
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
	w := NewDefaultWorld("start", db())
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

	got, err := DecodeBlob("start", blob, db())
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

	got, err := DecodeBlob("legacy", z.Bytes(), db())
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
	if _, err := DecodeBlob("x", []byte("not-zlib"), db()); err == nil {
		t.Fatal("zibillə rədd edilməlidir")
	}
	if _, err := DecodeBlob("x", nil, db()); err == nil {
		t.Fatal("boş blob rədd edilməlidir")
	}
}

func TestSolidAtBounds(t *testing.T) {
	w := NewDefaultWorld("start", db())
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
	w := NewDefaultWorld("start", db())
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
	d := db()
	if d.TileHits(BlockDirt) != 1 || d.TileHits(BlockRock) != 3 || d.TileHits(BlockObsidian) != 10 {
		t.Fatal("vuruş sayı TDD ilə üst-üstə düşmür")
	}
	if d.TileHits(BlockBedrock) != 0 || d.TileHits(BlockDoor) != 0 {
		t.Fatal("bedrock/əsas qapı qırılmaz olmalıdır")
	}
	if d.TileSolid(BlockLava) || d.TileSolid(BlockBgDirt) {
		t.Fatal("lava və bg divar solid deyil")
	}
	if !d.TileHazard(BlockLava) {
		t.Fatal("lava hazard-dır")
	}
	if d.IsPlaceable(uint16(BlockBgDirt), LayerFG) || !d.IsPlaceable(uint16(BlockBgDirt), LayerBG) {
		t.Fatal("bg divar yalnız bg layer-ə qoyula bilər")
	}
	if d.IsPlaceable(uint16(BlockDoor), LayerOverlay) {
		t.Fatal("əsas qapı item kimi qoyula bilməz (world obyektidir)")
	}
	if !d.IsPlaceable(uint16(BlockDoorPlc), LayerFG) {
		t.Fatal("qoyula bilən qapı bloku fg-yə qoyula bilməlidir")
	}
	if d.TileSolid(BlockDoorPlc) {
		t.Fatal("qapı bloku keçilə olmalıdır (non-solid)")
	}
}

// ---------------------------------------------------------------------------
// Part 4 — kilidlər, qapılar, blob v4
// ---------------------------------------------------------------------------

func TestLockGridAndEffective(t *testing.T) {
	db := DefaultItemDB()
	w := NewDefaultWorld("locktest", db)
	// kiçik kilid (50,30) → radius 2 → xanalar 48..52 × 28..32
	w.PlaceLock(50, 30, ItemSmallLock, 7, "Ali")
	if l := w.SmallLockAt(50, 30); l == nil || l.OwnerName != "Ali" {
		t.Fatal("kilid mərkəzi öz sahəsində olmalıdır")
	}
	if l := w.SmallLockAt(52, 32); l == nil {
		t.Fatal("radius 2 → (52,32) sahə daxilindədir")
	}
	if l := w.SmallLockAt(53, 32); l != nil {
		t.Fatal("(53,32) sahə xaricidir")
	}
	// WL yoxdur → effective = small lock
	if l := w.EffectiveLockAt(52, 32); l == nil || l.Item != ItemSmallLock {
		t.Fatal("WL olmayanda effective = small lock")
	}
	// WL qoyulur → kiçik kilid PASİV, effective hər yerdə WL
	w.PlaceLock(10, 10, ItemWorldLock, 8, "Veli")
	if l := w.EffectiveLockAt(52, 32); l == nil || l.Item != ItemWorldLock {
		t.Fatal("WL qoyulanda kiçik kilidlər pasivləşir — effective = WL")
	}
	if l := w.EffectiveLockAt(0, 0); l == nil || l.Item != ItemWorldLock {
		t.Fatal("WL bütün dünyanı əhatə edir")
	}
	// WL silinir → small lock yenidən aktiv
	w.RemoveLock(10, 10)
	if l := w.EffectiveLockAt(52, 32); l == nil || l.Item != ItemSmallLock {
		t.Fatal("WL silinəndə small lock bərpa olunur")
	}
	// kilid bloku tile-da görünür
	if w.Tile(50, 30) != BlockSmallLock {
		t.Fatalf("kilid tile-ı yanlışdır: %d", w.Tile(50, 30))
	}
}

func TestBlobV4LockDoorRoundtrip(t *testing.T) {
	db := DefaultItemDB()
	w := NewDefaultWorld("v4rt", db)
	l1 := w.PlaceLock(50, 30, ItemSmallLock, 7, "Ali")
	l1.Access["veli"] = struct{}{}
	l1.Access["aysel"] = struct{}{}
	w.PlaceLock(10, 10, ItemWorldLock, 8, "Veli")
	w.SetDoorAttr(30, 25, &DoorAttr{TargetWorld: "dunya2", DoorID: "q1", Password: "sirre"})
	// plant da qoyaq ki, v3+v4 qarışığı olsun
	w.SetPlant(20, 20, &Plant{Item: 101, PlantedAt: time.Now(), HarvestAt: time.Now().Add(time.Hour)})

	blob, err := w.EncodeBlob()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	w2, err := DecodeBlob("v4rt", blob, db)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(w2.Locks) != 2 {
		t.Fatalf("kilid sayı 2 olmalıdır: %d", len(w2.Locks))
	}
	var small, wl *Lock
	for _, l := range w2.Locks {
		if l.Item == ItemSmallLock {
			small = l
		}
		if l.Item == ItemWorldLock {
			wl = l
		}
	}
	if small == nil || wl == nil {
		t.Fatal("hər iki kilid gözlənilir")
	}
	if small.OwnerName != "Ali" || small.OwnerID != 7 || len(small.Access) != 2 {
		t.Fatalf("small lock sahələri: %+v", small)
	}
	if !small.HasAccess("Veli") || !small.HasAccess("AYSEL") {
		t.Fatal("access case-insensitive olmalıdır")
	}
	if wl.OwnerName != "Veli" {
		t.Fatalf("WL sahibi: %s", wl.OwnerName)
	}
	// grid bərpası
	if w2.EffectiveLockAt(60, 40) == nil || w2.EffectiveLockAt(60, 40).Item != ItemWorldLock {
		t.Fatal("decode-dan sonra WL grid-i bərpa olunmalıdır")
	}
	if w2.EffectiveLockAt(52, 32) == nil || w2.EffectiveLockAt(52, 32).Item != ItemWorldLock {
		t.Fatal("WL varkən small lock pasiv qalmalıdır (decode sonrası)")
	}
	// qapı
	d := w2.DoorAt(30, 25)
	if d == nil || d.TargetWorld != "dunya2" || d.DoorID != "q1" || d.Password != "sirre" {
		t.Fatalf("qapı atributları: %+v", d)
	}
	// plant qorunub
	if w2.PlantAt(20, 20) == nil {
		t.Fatal("plant v4 blob-da qorunmalıdır")
	}
	// kilid tile-ları qorunub
	if w2.Tile(50, 30) != BlockSmallLock || w2.Tile(10, 10) != BlockWorldLock {
		t.Fatal("kilid tile-ları blob-da qorunmalıdır")
	}
}

func TestBlobV3MigrationToV4(t *testing.T) {
	// v3 blob (kilid/qapısız) düzgün dekod olunmalı
	db := DefaultItemDB()
	w := NewDefaultWorld("v3mig", db)
	w.SetPlant(10, 10, &Plant{Item: 101, PlantedAt: time.Now(), HarvestAt: time.Now().Add(time.Hour)})
	blob, err := w.EncodeBlob()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	w2, err := DecodeBlob("v3mig", blob, db)
	if err != nil {
		t.Fatalf("v3 decode: %v", err)
	}
	if len(w2.Locks) != 0 || len(w2.Doors) != 0 {
		t.Fatal("v3 blob-da kilid/qapı olmamalıdır")
	}
	if w2.PlantAt(10, 10) == nil {
		t.Fatal("v3 plant qorunmalıdır")
	}
}
