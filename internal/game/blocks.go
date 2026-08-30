package game

// Block registry (TDD Part 3 §1): blok tərifləri artıq XARİCİ JSON
// konfiqurasiyadan (config/items.json) ItemDB-yə yüklənir — yeni əşya
// əlavə etmək üçün yenidən derləmək lazım deyil. Bu fayl yalnız dünya
// gridində istifadə olunan SABİT blok id-lərini və layer indekslərini
// saxlayır (dünya generasiyası və blob formatı bunlara istinad edir).

// Layer indexes inside the World tile grid.
const (
	LayerFG       = 0 // foreground: solid blocks the player collides with
	LayerBG       = 1 // background: walls, never collide
	LayerOverlay  = 2 // overlay/object: doors, signs, special objects
	LayerCount    = 3
)

// Block ids (tile ids). Ids double as item ids (see items.go).
const (
	BlockAir      byte = 0
	BlockDirt     byte = 1 // torpaq: 1 vuruş
	BlockBedrock  byte = 2 // qırılmaz
	BlockRock     byte = 3 // daş: 3 vuruş
	BlockObsidian byte = 4 // obsidian: 10 vuruş
	BlockLava     byte = 5 // hazard: zərər + itələmə
	BlockDoor     byte = 6 // ƏSAS qapı (overlay, world object, qırılmaz)
	BlockBgDirt   byte = 7 // mağara divarı (background)
	BlockDoorPlc  byte = 8 // qoyula bilən qapı bloku (fg, non-solid)
)

// Toxum id düsturu: 100 + blok id (məs. torpaq toxumu = 101).
func SeedID(blockID byte) uint16 { return uint16(100 + blockID) }
