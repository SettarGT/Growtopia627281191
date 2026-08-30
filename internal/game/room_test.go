package game

import (
	"math/rand"
	"testing"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
)

// TDD Part 3 §3-§5 — bitki, calaq və RNG harvest testləri (saf hissələr).

func TestPlantGrowthStages(t *testing.T) {
	now := time.Now()
	p := &Plant{Item: 101, PlantedAt: now, HarvestAt: now.Add(30 * time.Second)}
	if p.Grown(now) {
		t.Fatal("t=0-da ağac böyüməmişdir")
	}
	if p.Grown(now.Add(29 * time.Second)) {
		t.Fatal("29 saniyədə hələ böyüməmişdir")
	}
	if !p.Grown(now.Add(30 * time.Second)) {
		t.Fatal("30 saniyədə tam böyümüş sayılır")
	}
	pr := p.Progress(now.Add(15 * time.Second))
	if pr < 0.49 || pr > 0.51 {
		t.Fatalf("15s-də progress ~0.5 olmalıdır: %f", pr)
	}
	if p.Progress(now) < 0 || p.Progress(now.Add(31*time.Second)) > 1 {
		t.Fatal("progress [0,1] aralığında olmalıdır")
	}
}

func TestWorldPlantRoundTrip(t *testing.T) {
	w := NewDefaultWorld("plant", db())
	// blob v3 vaxtları saniyə dəqiqliyində saxlayır
	now := time.Now().Truncate(time.Second)
	// səthdə boş xana tap (fg boş, altı solid)
	tx, ty := 10, 0
	for y := 0; y < w.H; y++ {
		if w.Tile(10, y) == BlockAir && w.Tile(10, y+1) != BlockAir {
			ty = y
			break
		}
	}
	w.SetPlant(tx, ty, &Plant{Item: 106, PlantedAt: now, HarvestAt: now.Add(45 * time.Second)})
	if w.PlantAt(tx, ty) == nil {
		t.Fatal("bitki yazılmalıdır")
	}
	// blob v3 encode → decode
	blob, err := w.EncodeBlob()
	if err != nil {
		t.Fatal(err)
	}
	w2, err := DecodeBlob("plant", blob, db())
	if err != nil {
		t.Fatal(err)
	}
	p2 := w2.PlantAt(tx, ty)
	if p2 == nil || p2.Item != 106 {
		t.Fatalf("bitki blob-dan saxlanmalıdır: %+v", p2)
	}
	if !p2.HarvestAt.Equal(now.Add(45 * time.Second)) {
		t.Fatalf("harvest vaxtı saxlanmalıdır: %v", p2.HarvestAt)
	}
	// silmə
	w2.SetPlant(tx, ty, nil)
	if w2.PlantAt(tx, ty) != nil {
		t.Fatal("bitki silinməlidir")
	}
}

func TestWorldPlantOverwriteAndBounds(t *testing.T) {
	w := NewDefaultWorld("p2", db())
	if w.PlantAt(-1, 0) != nil || w.PlantAt(0, -1) != nil {
		t.Fatal("sərhəd xarici bitki yoxdur")
	}
	w.SetPlant(-1, 0, &Plant{Item: 101})
	if w.PlantAt(-1, 0) != nil {
		t.Fatal("sərhəd xaricinə bitki yazılmamalıdır")
	}
}

func rollStats(t *testing.T, seed uint16, runs int) (blocks, seedDrops, gemRuns, maxBlocks, maxGems int) {
	t.Helper()
	db := DefaultItemDB()
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < runs; i++ {
		drops := rollHarvest(db, seed, rng)
		for _, d := range drops {
			switch d.item {
			case db.Get(seed).GrowsItem:
				blocks++
				if int(d.count) > maxBlocks {
					maxBlocks = int(d.count)
				}
			case seed:
				seedDrops++
			case ItemGems:
				gemRuns++
				if int(d.count) > maxGems {
					maxGems = int(d.count)
				}
			}
		}
	}
	return
}

func TestRollHarvestRarityInverse(t *testing.T) {
	// zəif toxum (rarity 1) → maksimum 4 blok; güclü (rarity 75+) → maksimum 1
	_, _, _, maxWeak, _ := rollStats(t, 101, 2000) // dirt seed, rarity 1
	if maxWeak > 4 || maxWeak < 2 {
		t.Fatalf("zəif toxum 1-4 arası blok verməlidir (maks %d)", maxWeak)
	}
	// door seed 106 → rarity 12; yüksək rarity testi üçün xüsusi db
	db := NewItemDBTest(t)
	// rarity 80 toxum: maksimum 1 blok
	rng := rand.New(rand.NewSource(7))
	maxN := 0
	for i := 0; i < 500; i++ {
		for _, d := range rollHarvest(db, 801, rng) {
			if d.item == 1 && int(d.count) > maxN {
				maxN = int(d.count)
			}
		}
	}
	if maxN != 1 {
		t.Fatalf("rarity>=75 toxum maksimum 1 blok verməlidir: %d", maxN)
	}
}

// NewItemDBTest — xüsusi rarity testləri üçün kiçik db.
func NewItemDBTest(t *testing.T) *ItemDB {
	t.Helper()
	items := []ItemDef{
		{ID: 1, Name: "Torpaq", Type: TypeBlock, Rarity: 1, MaxStack: 200, Hits: 1, Layer: LayerFG, Solid: true, DropSelf: true},
		{ID: 801, Name: "Nadir Toxum", Type: TypeSeed, Rarity: 80, MaxStack: 200, GrowTime: 5, GrowsItem: 1},
		{ID: 851, Name: "Orta Toxum", Type: TypeSeed, Rarity: 50, MaxStack: 200, GrowTime: 5, GrowsItem: 1},
	}
	db, err := NewItemDB(items, nil, nil, 16)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestRollHarvestGemChance(t *testing.T) {
	db := NewItemDBTest(t)
	// rarity 80 → gems şansı ~min(0.95, 0.5+0.8) = 0.95
	rng := rand.New(rand.NewSource(1))
	gems := 0
	for i := 0; i < 2000; i++ {
		for _, d := range rollHarvest(db, 801, rng) {
			if d.item == ItemGems {
				gems++
				break
			}
		}
	}
	rate := float64(gems) / 2000
	if rate < 0.88 || rate > 0.99 {
		t.Fatalf("rarity 80 toxumda gems şansı ~0.95 olmalıdır: %f", rate)
	}
}

func TestRollHarvestSeedChance(t *testing.T) {
	// 35% toxum düşmə ehtimalı — 5000 run-da 0.30-0.40 aralığı
	_, seedDrops, _, _, _ := rollStats(t, 101, 5000)
	rate := float64(seedDrops) / 5000
	if rate < 0.30 || rate > 0.40 {
		t.Fatalf("toxum düşmə şansı ~0.35 olmalıdır: %f", rate)
	}
}

func TestRollHarvestInvalidSeed(t *testing.T) {
	db := DefaultItemDB()
	rng := rand.New(rand.NewSource(1))
	if rollHarvest(db, 1, rng) != nil {
		t.Fatal("blok id-si harvest roll-a girməməlidir")
	}
	if rollHarvest(db, 9999, rng) != nil {
		t.Fatal("naməlum item roll vermir")
	}
}

func TestPlantPacketFields(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	p := &Plant{Item: 106, PlantedAt: now, HarvestAt: now.Add(45 * time.Second)}
	raw := plantPacket(10, 20, p, now, 0)
	pu, err := protocol.DecodePlantUpdate(raw)
	if err != nil {
		t.Fatal("PlantUpdate decode olunmalıdır")
	}
	if pu.ItemID != 106 || pu.Flags != 0 {
		t.Fatalf("PlantUpdate sahələri yanlış: %+v", pu)
	}
	if pu.HarvestSec != uint32(now.Add(45*time.Second).Unix()) {
		t.Fatalf("harvest vaxtı: %d", pu.HarvestSec)
	}
	// silinmə paketi: itemID=0
	raw2 := plantRemovedPacket(10, 20, now, protocol.PlantFlagSplice)
	pu2, err := protocol.DecodePlantUpdate(raw2)
	if err != nil || pu2.ItemID != 0 || pu2.Flags != protocol.PlantFlagSplice {
		t.Fatalf("silinmə paketi: %+v err=%v", pu2, err)
	}
}
