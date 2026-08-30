package game

import (
	"encoding/json"
	"fmt"
	"sort"
)

// ---------------------------------------------------------------------------
// Server-Side Inventory (TDD Part 3 §2)
//
// İnventar məhdud sayda slotdan ibarətdir (standart 16, təkmilləşdirmə ilə
// 36). Hər slot (Item_ID, Count) cütlüyü saxlayır; say Max_Stack ilə
// məhdudlaşır (standart 200).
//
// ATOMİKLİK: bütün əməliyyatlar otaq AKTYORU-nun goroutine-unda icra olunur
// (hər dünya üçün TƏK sahib goroutine) — bir slotda eyni anda iki yazma
// struktur olaraq mümkün deyil. Add/Remove funksiyaları tək çağırışda
// tam uğursuz ya tam uğurludur (all-or-nothing), yəni dupe/itme xətası
// yaranmır.
// ---------------------------------------------------------------------------

// Slot — inventarın bir gözü.
type Slot struct {
	Item  uint16 `json:"i"`
	Count uint16 `json:"c"`
}

// Inventory — slot massivi (actor-owned, mutexsiz — aktyor tək sahibdir).
type Inventory struct {
	slots []Slot
	cap   int
}

// NewInventory — müəyyən tutumlu boş inventar.
func NewInventory(capacity int) *Inventory {
	if capacity <= 0 {
		capacity = DefaultMaxSlots
	}
	return &Inventory{slots: make([]Slot, 0, capacity), cap: capacity}
}

// Capacity — slot sayı.
func (inv *Inventory) Capacity() int { return inv.cap }

// Len — dolu slot sayı.
func (inv *Inventory) Len() int { return len(inv.slots) }

// Slots — dolu slotların surəti (item id artan sırada).
func (inv *Inventory) Slots() []Slot {
	out := make([]Slot, len(inv.slots))
	copy(out, inv.slots)
	sort.Slice(out, func(i, j int) bool { return out[i].Item < out[j].Item })
	return out
}

// Count — bir itemdən cəmi neçə ədəd var.
func (inv *Inventory) Count(item uint16) uint16 {
	var total uint16
	for i := range inv.slots {
		if inv.slots[i].Item == item {
			total += inv.slots[i].Count
		}
	}
	return total
}

// Empty — inventar tamamilə boşdur?
func (inv *Inventory) Empty() bool { return len(inv.slots) == 0 }

// maxStackOf — itemin bir slotdakı maksimum sayı.
func maxStackOf(db *ItemDB, item uint16) int {
	if d := db.Get(item); d != nil && d.MaxStack > 0 {
		return d.MaxStack
	}
	return 200
}

// AddItem — item əlavə et: mövcud stack-ləri doldurur, sonra boş slot açır.
// Qaytarır: (yerləşən say, yerləşməyən qalıq). Yerləşməyən hissə YERDƏ
// QALIR (overflow handling, TDD §2) — çağıran tərəf drop-u silməməlidir.
func (inv *Inventory) AddItem(db *ItemDB, item uint16, count uint16) (added uint16, leftover uint16) {
	if db == nil || !db.Known(item) || count == 0 {
		return 0, count
	}
	max := maxStackOf(db, item)
	rest := count
	// 1) eyni itemli stack-ləri doldur
	for i := range inv.slots {
		if inv.slots[i].Item != item || inv.slots[i].Count >= uint16(max) {
			continue
		}
		space := uint16(max) - inv.slots[i].Count
		take := space
		if rest < space {
			take = rest
		}
		inv.slots[i].Count += take
		rest -= take
		if rest == 0 {
			return count, 0
		}
	}
	// 2) yeni slotlar aç (tutum çatarsa dayan)
	for rest > 0 && len(inv.slots) < inv.cap {
		take := uint16(max)
		if rest < take {
			take = rest
		}
		inv.slots = append(inv.slots, Slot{Item: item, Count: take})
		rest -= take
	}
	return count - rest, rest
}

// CanFit — count ədəd item tam yarışa bilərmi (dəyişikliksiz yoxlama)?
func (inv *Inventory) CanFit(db *ItemDB, item uint16, count uint16) bool {
	if db == nil || !db.Known(item) || count == 0 {
		return false
	}
	max := maxStackOf(db, item)
	free := 0
	for i := range inv.slots {
		if inv.slots[i].Item == item && int(inv.slots[i].Count) < max {
			free += max - int(inv.slots[i].Count)
		}
	}
	// boş slot sayına görə (hər biri max_stack qədər)
	if n := inv.cap - len(inv.slots); n > 0 {
		free += n * max
	}
	return free >= int(count)
}

// RemoveItem — itemdən count ədəd çıxar. Çatmırsa HEÇ NƏ çıxarmır
// (atomik uğursuzluq) və false qaytarır.
func (inv *Inventory) RemoveItem(item uint16, count uint16) bool {
	if count == 0 || inv.Count(item) < count {
		return false
	}
	rest := count
	for i := 0; i < len(inv.slots) && rest > 0; {
		if inv.slots[i].Item != item {
			i++
			continue
		}
		if inv.slots[i].Count <= rest {
			rest -= inv.slots[i].Count
			inv.slots = append(inv.slots[:i], inv.slots[i+1:]...)
			continue // eyni indeksə keçmiş element gəldi
		}
		inv.slots[i].Count -= rest
		rest = 0
	}
	return true
}

// AddFromMap — köhnə (Part 2) map[byte]uint16 formatından doldurur
// (miqrasiya: köhnə hesablar slotlu sistemə keçir).
func (inv *Inventory) AddFromMap(db *ItemDB, m map[byte]uint16) {
	ids := make([]int, 0, len(m))
	for id := range m {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, id := range ids {
		inv.AddItem(db, uint16(id), m[byte(id)])
	}
}

// ---------------------------------------------------------------------------
// Sənədləşmə (persistence) — JSON slot massivi; köhnə map formatı da oxunur
// ---------------------------------------------------------------------------

// MarshalJSON — [{"i":1,"c":20}, ...] formatında.
func (inv *Inventory) MarshalJSON() ([]byte, error) {
	return json.Marshal(inv.slots)
}

// UnmarshalJSON — həm yeni massiv, həm köhnə map formatını qəbul edir.
func (inv *Inventory) UnmarshalJSON(b []byte) error {
	// yeni format: massiv
	var slots []Slot
	if err := json.Unmarshal(b, &slots); err == nil {
		inv.slots = slots
		if inv.cap < len(slots) {
			inv.cap = len(slots)
		}
		return nil
	}
	// köhnə format: {"1":20, "3":10}
	var legacy map[string]uint16
	if err := json.Unmarshal(b, &legacy); err != nil {
		return fmt.Errorf("inventar JSON formatı tanınmadı: %w", err)
	}
	keys := make([]int, 0, len(legacy))
	for k := range legacy {
		var id int
		if _, err := fmt.Sscanf(k, "%d", &id); err != nil {
			continue
		}
		keys = append(keys, id)
	}
	sort.Ints(keys)
	inv.slots = make([]Slot, 0, len(keys))
	for _, id := range keys {
		if c := legacy[fmt.Sprintf("%d", id)]; c > 0 {
			inv.slots = append(inv.slots, Slot{Item: uint16(id), Count: c})
		}
	}
	if inv.cap < len(inv.slots) {
		inv.cap = len(inv.slots)
	}
	return nil
}

// EncodeJSON — sətir kimi saxlama üçün.
func (inv *Inventory) EncodeJSON() (string, error) {
	b, err := json.Marshal(inv.slots)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// DecodeInventoryJSON — saxlanmış inventarı oxuyur ("" = heç vaxt saxlanmayıb).
func DecodeInventoryJSON(raw string) (*Inventory, error) {
	if raw == "" || raw == "null" {
		return nil, nil
	}
	inv := &Inventory{}
	if err := inv.UnmarshalJSON([]byte(raw)); err != nil {
		return nil, err
	}
	// saxlanmış format tutumu daşımır — standart tutum (server join-da
	// db.MaxSlots() ilə yenidən təyin edir)
	if inv.cap < DefaultMaxSlots {
		inv.cap = DefaultMaxSlots
	}
	return inv, nil
}
