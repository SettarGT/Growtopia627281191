package game

import "testing"

// TDD Part 3 §2 — təhlükəsiz inventar: 16 slot, atomik əməliyyatlar, overflow.

func TestInventoryAddRemove(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())

	added, leftover := inv.AddItem(db, 1, 20)
	if added != 20 || leftover != 0 {
		t.Fatalf("20 torpaq tam əlavə olunmalıdır: %d/%d", added, leftover)
	}
	if inv.Count(1) != 20 {
		t.Fatalf("say 20 olmalıdır: %d", inv.Count(1))
	}
	if !inv.RemoveItem(1, 15) {
		t.Fatal("15 çıxarış uğurlu olmalıdır")
	}
	if inv.Count(1) != 5 {
		t.Fatalf("qalan 5 olmalıdır: %d", inv.Count(1))
	}
	if inv.RemoveItem(1, 6) {
		t.Fatal("6 çıxarış (5 var) UĞURSUZ olmalıdır — atomik")
	}
	if inv.Count(1) != 5 {
		t.Fatalf("uğursuz çıxarış sayı dəyişməməlidir: %d", inv.Count(1))
	}
}

func TestInventoryStackMerge(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())
	// eyni item eyni slota yığılır
	inv.AddItem(db, 3, 10)
	inv.AddItem(db, 3, 10)
	if inv.Len() != 1 {
		t.Fatalf("bir slot kifayət etməlidir: %d slot", inv.Len())
	}
	if inv.Count(3) != 20 {
		t.Fatalf("20 daş olmalıdır: %d", inv.Count(3))
	}
	// max_stack aşanda yeni slot açılır
	inv.AddItem(db, 3, 195) // 20 + 195 = 215 → 200 + 15
	if inv.Count(3) != 215 {
		t.Fatalf("215 olmalıdır: %d", inv.Count(3))
	}
	if inv.Len() != 2 {
		t.Fatalf("iki slot lazımdır: %d", inv.Len())
	}
}

func TestInventoryOverflowStaysOut(t *testing.T) {
	db := DefaultItemDB()
	// xüsusi konfiq: 2 slot, max_stack 200
	inv := NewInventory(2)
	inv.AddItem(db, 1, 200) // slot 1 dolu
	inv.AddItem(db, 3, 200) // slot 2 dolu

	// inventar doludur → heç bir şey girməməlidir
	added, leftover := inv.AddItem(db, 5, 5)
	if added != 0 || leftover != 5 {
		t.Fatalf("dolu inventara item GİRMƏMƏLİDİR: added=%d leftover=%d", added, leftover)
	}
	if inv.Count(5) != 0 {
		t.Fatal("lava inventara girməmiş olmalıdır (yerdə qalır)")
	}
	// qismən sığan hal: 1 slot boş, 250 item → 200 girir, 50 yerdə
	inv.RemoveItem(3, 200)
	added, leftover = inv.AddItem(db, 5, 250)
	if added != 200 || leftover != 50 {
		t.Fatalf("200 girib 50 yerdə qalmalıdır: added=%d leftover=%d", added, leftover)
	}
}

func TestInventoryZeroAndUnknown(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())
	if added, _ := inv.AddItem(db, 1, 0); added != 0 {
		t.Fatal("sıfır say əlavə olunmamalıdır")
	}
	if inv.RemoveItem(99, 1) {
		t.Fatal("olmayan item çıxarıla bilməz")
	}
}

func TestInventoryJSONRoundTrip(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())
	inv.AddItem(db, 1, 20)
	inv.AddItem(db, 101, 5)
	inv.AddItem(db, 10, 120) // gems

	raw, err := inv.EncodeJSON()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeInventoryJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Capacity() != inv.Capacity() {
		t.Fatalf("tutum saxlanmalıdır: %d", got.Capacity())
	}
	for _, id := range []uint16{1, 101, 10} {
		if got.Count(id) != inv.Count(id) {
			t.Fatalf("item %d sayı fərqli: %d vs %d", id, got.Count(id), inv.Count(id))
		}
	}
	// çıxarış əməliyyatları kodlanmış formada da işləməlidir
	if !got.RemoveItem(1, 20) || got.Count(1) != 0 {
		t.Fatal("decode sonrası çıxarış işləməlidir")
	}
}

func TestInventoryLegacyMapMigration(t *testing.T) {
	// Part 2-nin köhnə map formatı: {"1":20,"3":10}
	raw := `{"1": 20, "3": 10}`
	inv, err := DecodeInventoryJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Count(1) != 20 || inv.Count(3) != 10 {
		t.Fatalf("köhnə format miqrasiya olunmalıdır: %v", inv.Slots())
	}
	if inv.Len() != 2 {
		t.Fatalf("2 slot olmalıdır: %d", inv.Len())
	}
}

func TestInventoryCanFit(t *testing.T) {
	db := DefaultItemDB()
	// yeganə slot doludur → heç nə sığmır
	inv := NewInventory(1)
	inv.AddItem(db, 1, 200)
	if inv.CanFit(db, 1, 1) {
		t.Fatal("dolu slota eyni item sığmır")
	}
	if inv.CanFit(db, 3, 1) {
		t.Fatal("boş slot yoxdur")
	}
	// ikinci slot açıqdır
	inv2 := NewInventory(2)
	inv2.AddItem(db, 1, 200)
	if !inv2.CanFit(db, 3, 200) {
		t.Fatal("ikinci slot açıla bilir")
	}
	if inv2.CanFit(db, 3, 201) {
		t.Fatal("201 daş üçün slotlar çatmır")
	}
}

func TestInventoryLegacyOversizedStack(t *testing.T) {
	// köhnə formatda bir slotda 500 say ola bilərdi — underflow OLMAMALI.
	// 16 dolu slot (hər biri 500) → boş slot yoxdur, heç nə sığmır.
	raw := `[{"i":1,"c":500}`
	for i := 0; i < 15; i++ {
		raw += `,{"i":1,"c":500}`
	}
	raw += `]`
	inv, err := DecodeInventoryJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	db := DefaultItemDB()
	if inv.Capacity() != 16 || inv.Len() != 16 {
		t.Fatalf("16 slot dolu olmalıdır: cap=%d len=%d", inv.Capacity(), inv.Len())
	}
	if inv.CanFit(db, 1, 1) {
		t.Fatal("500/200 slot doludur, +1 sığmır (underflow qoruması)")
	}
	if inv.Count(1) != 500*16 {
		t.Fatalf("say qorunmalıdır: %d", inv.Count(1))
	}
}

func TestInventoryMaxStackFromDB(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())
	// gems max_stack 9999
	added, leftover := inv.AddItem(db, 10, 9999)
	if added != 9999 || leftover != 0 {
		t.Fatalf("gems 9999 bir slota sığmalıdır: %d/%d", added, leftover)
	}
	if inv.Len() != 1 {
		t.Fatalf("bir slot kifayətdir: %d", inv.Len())
	}
}

func TestInventoryAddFromMap(t *testing.T) {
	db := DefaultItemDB()
	inv := NewInventory(db.MaxSlots())
	// köhnə starter kit map-i
	inv.AddFromMap(db, map[byte]uint16{1: 20, 3: 10, 5: 2, 7: 10})
	if inv.Count(1) != 20 || inv.Count(7) != 10 {
		t.Fatal("map-dən köçürmə işləməlidir")
	}
}
