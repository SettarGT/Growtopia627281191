package game

import (
	"os"
	"path/filepath"
	"testing"
)

// TDD Part 3 §1 — Item DB: hər əşya tam təriflə, xarici JSON-dan.

func TestDefaultItemDB(t *testing.T) {
	db := DefaultItemDB()
	// starter kit: dirt 20, rock 10, lava 2, cavebg 10, dirt seed 5, cavebg seed 5
	kit := db.StarterKit()
	want := map[uint16]uint16{1: 20, 3: 10, 5: 2, 7: 10, 101: 5, 107: 5}
	if len(kit) != len(want) {
		t.Fatalf("starter kit ölçüsü %d olmalıdır: %v", len(want), kit)
	}
	for id, n := range want {
		if kit[id] != n {
			t.Fatalf("starter kit[%d] = %d, %d olmalıdır", id, kit[id], n)
		}
	}
}

func TestItemDBSeedAndSplice(t *testing.T) {
	db := DefaultItemDB()
	// toxum tanınması
	if !db.IsSeed(101) || !db.IsSeed(107) {
		t.Fatal("101/107 toxum olmalıdır")
	}
	if db.IsSeed(1) || db.IsSeed(10) {
		t.Fatal("blok/gems toxum deyil")
	}
	// milestone calaqı: dirt seed + cave bg seed → door seed
	if got := db.SpliceTarget(101, 107); got != 106 {
		t.Fatalf("101+107 → %d, 106 olmalıdır", got)
	}
	// simmetrik olmalıdır
	if got := db.SpliceTarget(107, 101); got != 106 {
		t.Fatalf("calaq simmetrik olmalıdır: %d", got)
	}
	// ikinci resept: 101+103 → 104
	if got := db.SpliceTarget(101, 103); got != 104 {
		t.Fatalf("101+103 → %d, 104 olmalıdır", got)
	}
	// uyğunsuz calaq 0 qaytarmalıdır
	if got := db.SpliceTarget(103, 107); got != 0 {
		t.Fatalf("uyğunsuz calaq 0 olmalıdır: %d", got)
	}
	if got := db.SpliceTarget(101, 101); got != 0 {
		t.Fatalf("eyni toxumun calaqı 0 olmalıdır: %d", got)
	}
}

func TestItemDBGrowParams(t *testing.T) {
	db := DefaultItemDB()
	cases := map[uint16]int{101: 30, 103: 60, 104: 120, 105: 90, 106: 45, 107: 30}
	for seed, sec := range cases {
		if got := db.GrowSeconds(seed); got != sec {
			t.Fatalf("toxum %d böyümə %ds olmalıdır, %d geldi", seed, sec, got)
		}
	}
	if db.GrowSeconds(1) != 0 {
		t.Fatal("blokun böyümə vaxtı yoxdur")
	}
}

func TestItemDBJSONRoundTrip(t *testing.T) {
	src := DefaultItemDB()
	// JSON → fayl → geri yüklə → eyni parametrlər
	dir := t.TempDir()
	path := filepath.Join(dir, "items.json")
	if err := os.WriteFile(path, src.JSON(), 0o644); err != nil {
		t.Fatal(err)
	}
	dst, err := LoadItemDBFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if dst.MaxSlots() != src.MaxSlots() {
		t.Fatalf("max_slots %d olmalıdır", src.MaxSlots())
	}
	for _, id := range []uint16{1, 7, 8, 10, 101, 106, 107} {
		a, b := src.Get(id), dst.Get(id)
		if a == nil || b == nil {
			t.Fatalf("item %d hər ikisində olmalıdır", id)
		}
		if a.Rarity != b.Rarity || a.GrowTime != b.GrowTime || a.Hits != b.Hits ||
			a.MaxStack != b.MaxStack || a.GrowsItem != b.GrowsItem || a.Type != b.Type {
			t.Fatalf("item %d parametrləri fərqli: %+v vs %+v", id, a, b)
		}
	}
	if dst.SpliceTarget(101, 107) != src.SpliceTarget(101, 107) {
		t.Fatal("calaq reseptləri saxlanmalıdır")
	}
	if dst.StarterKit()[101] != src.StarterKit()[101] {
		t.Fatal("starter kit saxlanmalıdır")
	}
}

func TestItemDBCustomConfig(t *testing.T) {
	// xarici konfiqurasiya: recompile olmadan yeni əşya
	dir := t.TempDir()
	path := filepath.Join(dir, "custom.json")
	raw := `{
	  "version": 1, "max_slots": 2,
	  "items": [
	    {"id": 1, "name": "Torpaq", "type": "block", "rarity": 1, "max_stack": 200, "hits": 1, "layer": 0, "solid": true, "color": "#000", "edge": "#000"},
	    {"id": 201, "name": "Test Toxumu", "type": "seed", "rarity": 50, "max_stack": 200, "grow_time": 2, "grows_item": 1, "color": "#000", "edge": "#000"},
	    {"id": 202, "name": "İkinci Toxum", "type": "seed", "rarity": 10, "max_stack": 200, "grow_time": 5, "grows_item": 1, "color": "#000", "edge": "#000"},
	    {"id": 203, "name": "Calaq Nəticəsi", "type": "seed", "rarity": 60, "max_stack": 200, "grow_time": 8, "grows_item": 1, "color": "#000", "edge": "#000"}
	  ],
	  "splices": [{"a": 201, "b": 202, "target": 203}],
	  "starter_kit": {"1": 5, "201": 3}
	}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := LoadItemDBFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if db.MaxSlots() != 2 {
		t.Fatalf("max_slots 2 olmalıdır: %d", db.MaxSlots())
	}
	if !db.Known(201) {
		t.Fatal("xüsusi item 201 tanınmalıdır")
	}
	if db.GrowSeconds(201) != 2 {
		t.Fatal("böyümə 2s olmalıdır")
	}
	if db.Known(101) {
		t.Fatal("köhnə bazanın itemi xüsusi konfiqdə olmamalıdır")
	}
	if kit := db.StarterKit(); kit[201] != 3 {
		t.Fatalf("starter kit[201] = 3 olmalıdır: %v", kit)
	}
	if got := db.SpliceTarget(202, 201); got != 203 {
		t.Fatalf("xüsusi calaq 203 verməlidir: %d", got)
	}
}

func TestItemDBLoadErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadItemDBFile(filepath.Join(dir, "yoxdur.json")); err == nil {
		t.Fatal("olmayan fayl xəta verməlidir")
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`{"items": [{"id": 1}]} `), 0o644) // type yoxdur
	if _, err := LoadItemDBFile(bad); err == nil {
		t.Fatal("yarımçıq item xəta verməlidir")
	}
}
