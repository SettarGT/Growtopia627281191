package game

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// ---------------------------------------------------------------------------
// Item Database (TDD Part 3 §1)
//
// Hər bir əşya (blok, toxum, gems, gələcəkdə geyim/alət/kilid) VAHİD bir
// verilənlər bazası konfiqurasiyasından idarə olunur. Konfiqurasiya JSON
// faylından yüklənir — yeni əşya əlavə etmək üçün kodu yenidən derləmək
// lazım DEYİL, server başlayanda RAM-a yüklənir və /items.json üzərindən
// klientə də verilir.
// ---------------------------------------------------------------------------

// ItemType (Action_Type): əşyanın davranış sinifi.
type ItemType string

const (
	TypeBlock      ItemType = "block"       // yerə qoyulan blok
	TypeSeed       ItemType = "seed"        // əkilən toxum
	TypeCurrency   ItemType = "currency"    // gems kimi valyuta (qoyulmur)
	TypeWorldObject ItemType = "world"      // qırılmaz dünya obyekti (əsas qapı)
	// Part 4+: JSON-da qəbul olunur, davranışları sonrakı mərhələlərdə gəlir.
	TypeClothing   ItemType = "clothing"
	TypeTool       ItemType = "tool"
	TypeLock       ItemType = "lock"
	TypeConsumable ItemType = "consumable"
)

// ItemDef — bir əşyanın bütün struktur parametrləri (TDD §1).
type ItemDef struct {
	ID         uint16   `json:"id"`
	Name       string   `json:"name"`
	Type       ItemType `json:"type"`
	Rarity     int      `json:"rarity"`      // 1-99 (1 = adi, 99 = ən nadir)
	MaxStack   int      `json:"max_stack"`   // bir slotda maksimum say (standart 200)
	Hits       int      `json:"hits"`        // qırmaq üçün vuruş sayı (0 = qırılmaz)
	Layer      byte     `json:"layer"`       // blok üçün: 0=fg, 1=bg, 2=overlay
	Solid      bool     `json:"solid"`       // AABB collision-a girir (yalnız fg)
	Hazard     bool     `json:"hazard"`      // lava kimi zərər verir
	DropSelf   bool     `json:"drop_self"`   // qırılınca özü item kimi düşür
	GrowTime   int      `json:"grow_time"`   // toxum üçün: böyümə müddəti (saniyə)
	GrowsItem  uint16   `json:"grows_item"`  // toxum hansı blokun ağacını verir
	Color      string   `json:"color"`       // render üçün (klient istifadə edir)
	Edge       string   `json:"edge"`        // render kənar rəngi
}

// SpliceRecipe — iki toxumun calaq nəticəsi (TDD §4).
type SpliceRecipe struct {
	A      uint16 `json:"a"`
	B      uint16 `json:"b"`
	Target uint16 `json:"target"`
}

// spliceKey — simmetrik açar (A+B == B+A), hash map-də O(1) axtarış.
type spliceKey struct{ a, b uint16 }

func newSpliceKey(a, b uint16) spliceKey {
	if a > b {
		a, b = b, a
	}
	return spliceKey{a, b}
}

// itemFile is the on-disk JSON shape.
type itemFile struct {
	Version    int                      `json:"version"`
	MaxSlots   int                      `json:"max_slots"`   // inventar slot sayı (standart 16)
	Items      []ItemDef                `json:"items"`
	Splices    []SpliceRecipe           `json:"splices"`
	StarterKit map[string]uint16        `json:"starter_kit"` // itemID (string) -> count
}

// ItemDB — RAM-da saxlanan avtoritet baza + O(1) calaq xəritəsi.
type ItemDB struct {
	mu        sync.RWMutex
	items     map[uint16]*ItemDef
	splices   map[spliceKey]uint16
	byName    map[string]uint16
	maxSlots  int
	starterKit map[uint16]uint16

	// byte-id lookup cədvəlləri (dünya tile-ları 1 baytdır → massiv O(1)):
	tileSolid  [256]bool
	tileHits   [256]int
	tileHazard [256]bool
	tileDrop   [256]bool
	tileKnown  [256]bool
}

// DefaultMaxSlots — standart inventar tutumu (təkmilləşdirmə ilə 36-a qədər).
const DefaultMaxSlots = 16

// ---------------------------------------------------------------------------
// Baza (in-code default) — JSON faylı tapılmadıqda istifadə olunur və
// config/items.json ilə eyni məzmunu daşıyır.
// ---------------------------------------------------------------------------

// Item id-lər: bloklar 1-99, toxumlar 100+ (100 + blok id), gems 10.
const (
	ItemGems      uint16 = 10
	BlockDoorItem uint16 = 8 // qoyula bilən qapı bloku (əsas qapı id 6-dan fərqli)
)

func defaultItems() []ItemDef {
	return []ItemDef{
		// --- bloklar ---
		{ID: 1, Name: "Torpaq", Type: TypeBlock, Rarity: 1, MaxStack: 200, Hits: 1, Layer: LayerFG, Solid: true, DropSelf: true, Color: "#c99b62", Edge: "#a97e4b"},
		{ID: 2, Name: "Bedrock", Type: TypeBlock, Rarity: 99, MaxStack: 200, Hits: 0, Layer: LayerFG, Solid: true, Color: "#4a4a4e", Edge: "#333336"},
		{ID: 3, Name: "Daş", Type: TypeBlock, Rarity: 8, MaxStack: 200, Hits: 3, Layer: LayerFG, Solid: true, DropSelf: true, Color: "#9aa0a6", Edge: "#6f7579"},
		{ID: 4, Name: "Obsidian", Type: TypeBlock, Rarity: 30, MaxStack: 200, Hits: 10, Layer: LayerFG, Solid: true, DropSelf: true, Color: "#3b2a5a", Edge: "#241a3a"},
		{ID: 5, Name: "Lava", Type: TypeBlock, Rarity: 15, MaxStack: 200, Hits: 1, Layer: LayerFG, Solid: false, Hazard: true, DropSelf: true, Color: "#ff5a1f", Edge: "#c23c0c"},
		{ID: 6, Name: "Əsas Qapı", Type: TypeWorldObject, Rarity: 99, MaxStack: 200, Hits: 0, Layer: LayerOverlay, Color: "#8a5a2b", Edge: "#5e3c1a"},
		{ID: 7, Name: "Mağara Divarı", Type: TypeBlock, Rarity: 5, MaxStack: 200, Hits: 1, Layer: LayerBG, DropSelf: true, Color: "#8a6f4d", Edge: "#6b5538"},
		{ID: 8, Name: "Qapı", Type: TypeBlock, Rarity: 12, MaxStack: 200, Hits: 3, Layer: LayerFG, Solid: false, DropSelf: true, Color: "#8a5a2b", Edge: "#5e3c1a"},
		// --- valyuta ---
		{ID: ItemGems, Name: "Gems", Type: TypeCurrency, Rarity: 99, MaxStack: 9999, Color: "#37c8c3", Edge: "#1f8a86"},
		// --- toxumlar (100 + blok id) ---
		{ID: 101, Name: "Torpaq Toxumu", Type: TypeSeed, Rarity: 1, MaxStack: 200, GrowTime: 30, GrowsItem: 1, Color: "#8a6a3b", Edge: "#5e4526"},
		{ID: 103, Name: "Daş Toxumu", Type: TypeSeed, Rarity: 8, MaxStack: 200, GrowTime: 60, GrowsItem: 3, Color: "#7d838a", Edge: "#565b60"},
		{ID: 104, Name: "Obsidian Toxumu", Type: TypeSeed, Rarity: 30, MaxStack: 200, GrowTime: 120, GrowsItem: 4, Color: "#3b2a5a", Edge: "#241a3a"},
		{ID: 105, Name: "Lava Toxumu", Type: TypeSeed, Rarity: 15, MaxStack: 200, GrowTime: 90, GrowsItem: 5, Color: "#d84a12", Edge: "#93300a"},
		{ID: 106, Name: "Qapı Toxumu", Type: TypeSeed, Rarity: 12, MaxStack: 200, GrowTime: 45, GrowsItem: 8, Color: "#a5713a", Edge: "#6e4a20"},
		{ID: 107, Name: "Mağara Divarı Toxumu", Type: TypeSeed, Rarity: 5, MaxStack: 200, GrowTime: 30, GrowsItem: 7, Color: "#8a6f4d", Edge: "#6b5538"},
	}
}

func defaultSplices() []SpliceRecipe {
	return []SpliceRecipe{
		{A: 101, B: 107, Target: 106}, // torpaq + mağara divarı → qapı toxumu (milestone)
		{A: 101, B: 103, Target: 104}, // torpaq + daş → obsidian toxumu
	}
}

func defaultStarterKit() map[uint16]uint16 {
	return map[uint16]uint16{
		1: 20, 3: 10, 5: 2, 7: 10, // bloklar
		101: 5, 107: 5, // toxumlar — calaq demo dərhal işləsin
	}
}

// DefaultItemDB — kod daxilindəki standart baza (JSON olmadan da server işləyir).
func DefaultItemDB() *ItemDB {
	db, err := NewItemDB(defaultItems(), defaultSplices(), defaultStarterKit(), DefaultMaxSlots)
	if err != nil {
		panic("game: default item db invalid: " + err.Error())
	}
	return db
}

// ---------------------------------------------------------------------------
// Qurulma
// ---------------------------------------------------------------------------

// NewItemDB validasiya edir və RAM strukturlarını qurur.
func NewItemDB(items []ItemDef, splices []SpliceRecipe, starter map[uint16]uint16, maxSlots int) (*ItemDB, error) {
	if maxSlots <= 0 {
		maxSlots = DefaultMaxSlots
	}
	if maxSlots > 36 {
		maxSlots = 36 // TDD: 16 standart, təkmilləşdirmə ilə maksimum 36
	}
	db := &ItemDB{
		items:      make(map[uint16]*ItemDef, len(items)),
		splices:    make(map[spliceKey]uint16, len(splices)),
		byName:     make(map[string]uint16, len(items)),
		maxSlots:   maxSlots,
		starterKit: make(map[uint16]uint16),
	}
	for i := range items {
		def := items[i]
		if def.ID == 0 {
			return nil, fmt.Errorf("game: item id 0 rezervdir (hava)")
		}
		switch def.Type {
		case TypeBlock, TypeSeed, TypeCurrency, TypeWorldObject, TypeClothing, TypeTool, TypeLock, TypeConsumable:
		default:
			return nil, fmt.Errorf("game: item %d üçün naməlum type %q", def.ID, def.Type)
		}
		if _, dup := db.items[def.ID]; dup {
			return nil, fmt.Errorf("game: təkrar item id %d", def.ID)
		}
		if def.Name == "" {
			def.Name = fmt.Sprintf("Item %d", def.ID)
		}
		if def.MaxStack <= 0 {
			def.MaxStack = 200 // standart
		}
		if def.Rarity < 1 {
			def.Rarity = 1
		}
		if def.Rarity > 99 {
			def.Rarity = 99
		}
		if def.Type == TypeSeed {
			if def.GrowTime <= 0 {
				return nil, fmt.Errorf("game: toxum %d üçün grow_time > 0 lazımdır", def.ID)
			}
			if g, ok := db.items[def.GrowsItem]; ok {
				_ = g
			}
		}
		cp := def
		db.items[def.ID] = &cp
		db.byName[def.Name] = def.ID
		// byte-id cədvəlləri (yalnız ≤255 id-lər dünya tile-ı ola bilər)
		if def.ID < 256 {
			db.tileKnown[def.ID] = true
			db.tileSolid[def.ID] = def.Solid
			db.tileHits[def.ID] = def.Hits
			db.tileHazard[def.ID] = def.Hazard
			db.tileDrop[def.ID] = def.DropSelf
		}
	}
	// toxumların grows_item referansları artıq hamısı yüklənib — yoxla
	for _, def := range db.items {
		if def.Type == TypeSeed {
			if _, ok := db.items[def.GrowsItem]; !ok {
				return nil, fmt.Errorf("game: toxum %d naməlum grows_item %d", def.ID, def.GrowsItem)
			}
		}
	}
	for _, r := range splices {
		if _, ok := db.items[r.A]; !ok {
			return nil, fmt.Errorf("game: calaq resepti naməlum toxum %d", r.A)
		}
		if _, ok := db.items[r.B]; !ok {
			return nil, fmt.Errorf("game: calaq resepti naməlum toxum %d", r.B)
		}
		if _, ok := db.items[r.Target]; !ok {
			return nil, fmt.Errorf("game: calaq resepti naməlum hədəf %d", r.Target)
		}
		if db.items[r.A].Type != TypeSeed || db.items[r.B].Type != TypeSeed || db.items[r.Target].Type != TypeSeed {
			return nil, fmt.Errorf("game: calaq resepti yalnız toxumlar arası ola bilər (%d,%d→%d)", r.A, r.B, r.Target)
		}
		if r.A == r.B {
			return nil, fmt.Errorf("game: calaq eyni toxumla mümkün deyil (%d)", r.A)
		}
		db.splices[newSpliceKey(r.A, r.B)] = r.Target
	}
	for id, count := range starter {
		if _, ok := db.items[id]; !ok {
			return nil, fmt.Errorf("game: starter kit-də naməlum item %d", id)
		}
		if count > 0 {
			db.starterKit[id] = count
		}
	}
	return db, nil
}

// LoadItemDBFile JSON konfiqurasiya faylından bazanı yükləyir.
func LoadItemDBFile(path string) (*ItemDB, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("game: items faylı oxuna bilmədi: %w", err)
	}
	var f itemFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("game: items JSON xətası: %w", err)
	}
	starter := make(map[uint16]uint16, len(f.StarterKit))
	for k, v := range f.StarterKit {
		var id uint16
		if _, err := fmt.Sscanf(k, "%d", &id); err != nil {
			return nil, fmt.Errorf("game: starter kit item id %q xətalı", k)
		}
		starter[id] = v
	}
	return NewItemDB(f.Items, f.Splices, starter, f.MaxSlots)
}

// ---------------------------------------------------------------------------
// Sorğular (hamısı RWMutex altında, O(1))
// ---------------------------------------------------------------------------

// Get bir item tərifini qaytarır (yoxdursa nil).
func (db *ItemDB) Get(id uint16) *ItemDef {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.items[id]
}

// Known item bazada mövcuddurmu?
func (db *ItemDB) Known(id uint16) bool {
	db.mu.RLock()
	defer db.mu.RUnlock()
	_, ok := db.items[id]
	return ok
}

// MaxSlots inventar tutumunu qaytarır.
func (db *ItemDB) MaxSlots() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.maxSlots
}

// StarterKit yeni hesablar üçün başlanğıc dəsti (kopya).
func (db *ItemDB) StarterKit() map[uint16]uint16 {
	db.mu.RLock()
	defer db.mu.RUnlock()
	out := make(map[uint16]uint16, len(db.starterKit))
	for k, v := range db.starterKit {
		out[k] = v
	}
	return out
}

// SpliceTarget — iki toxum birləşə bilirsə hədəf toxum id-si (yoxsa 0).
// Hash map axtarışı: O(1), simmetrik (A+B == B+A).
func (db *ItemDB) SpliceTarget(a, b uint16) uint16 {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.splices[newSpliceKey(a, b)]
}

// IsSeed — item toxumdurmu?
func (db *ItemDB) IsSeed(id uint16) bool {
	d := db.Get(id)
	return d != nil && d.Type == TypeSeed
}

// IsPlaceable — item göstərilən layer-a qoyula bilərmi? (yalnız bloklar)
func (db *ItemDB) IsPlaceable(id uint16, layer byte) bool {
	d := db.Get(id)
	return d != nil && d.Type == TypeBlock && d.Layer == layer
}

// GrowSeconds — toxumun böyümə müddəti (saniyə).
func (db *ItemDB) GrowSeconds(id uint16) int {
	d := db.Get(id)
	if d == nil || d.Type != TypeSeed {
		return 0
	}
	return d.GrowTime
}

// JSON — bazanın kanonik JSON təmsili (/items.json üçün).
func (db *ItemDB) JSON() []byte {
	db.mu.RLock()
	defer db.mu.RUnlock()
	f := itemFile{
		Version:    1,
		MaxSlots:   db.maxSlots,
		Items:      make([]ItemDef, 0, len(db.items)),
		Splices:    make([]SpliceRecipe, 0, len(db.splices)),
		StarterKit: make(map[string]uint16, len(db.starterKit)),
	}
	for _, def := range db.items {
		f.Items = append(f.Items, *def)
	}
	// deterministik sıra (id artan) — klient üçün stabil
	for i := 0; i < len(f.Items); i++ {
		for j := i + 1; j < len(f.Items); j++ {
			if f.Items[j].ID < f.Items[i].ID {
				f.Items[i], f.Items[j] = f.Items[j], f.Items[i]
			}
		}
	}
	for k, t := range db.splices {
		f.Splices = append(f.Splices, SpliceRecipe{A: k.a, B: k.b, Target: t})
	}
	for i := 0; i < len(f.Splices); i++ {
		for j := i + 1; j < len(f.Splices); j++ {
			if f.Splices[j].A < f.Splices[i].A || (f.Splices[j].A == f.Splices[i].A && f.Splices[j].B < f.Splices[i].B) {
				f.Splices[i], f.Splices[j] = f.Splices[j], f.Splices[i]
			}
		}
	}
	for id, c := range db.starterKit {
		f.StarterKit[fmt.Sprintf("%d", id)] = c
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	return b
}

// ---------------------------------------------------------------------------
// Tile (bayt id) sürətli cədvəllər — dünya grid-i 1 bayt tile saxladığı üçün
// ---------------------------------------------------------------------------

// TileSolid — tile id solid blokdurmu? (naməlum id = solid deyil)
func (db *ItemDB) TileSolid(id byte) bool { return db.tileSolid[id] }

// TileHits — tile qırılana qədər vuruş sayı (0 = qırılmaz).
func (db *ItemDB) TileHits(id byte) int { return db.tileHits[id] }

// TileHazard — tile zərər verir (lava)?
func (db *ItemDB) TileHazard(id byte) bool { return db.tileHazard[id] }

// TileDropSelf — qırılınca item kimi düşür?
func (db *ItemDB) TileDropSelf(id byte) bool { return db.tileDrop[id] }

// TileKnown — tile id bazada var?
func (db *ItemDB) TileKnown(id byte) bool { return db.tileKnown[id] }

// TileName — tile adı (render/log üçün).
func (db *ItemDB) TileName(id byte) string {
	if d := db.Get(uint16(id)); d != nil {
		return d.Name
	}
	return "?"
}

// ItemName — item adı.
func (db *ItemDB) ItemName(id uint16) string {
	if d := db.Get(id); d != nil {
		return d.Name
	}
	return "?"
}
