package game

// Block registry: every tile id maps to a definition describing which layer
// it lives on, whether it blocks movement, how many punches it survives and
// whether it hurts players. The server is the only authority on these
// values — the client uses them purely for rendering.

// Layer indexes inside the World tile grid.
const (
	LayerFG       = 0 // foreground: solid blocks the player collides with
	LayerBG       = 1 // background: walls, never collide
	LayerOverlay  = 2 // overlay/object: doors, signs, special objects
	LayerCount    = 3
)

// BlockDef describes one block type.
type BlockDef struct {
	Name     string
	Layer    byte
	Solid    bool // participates in AABB collision (fg layer only)
	Hits     int  // punches to break; 0 = unbreakable
	DropSelf bool // spawns a floating item of the same id when broken
	Hazard   bool // hurts/knocks back players that overlap it (lava)
}

// Block ids (Part 2 set). Ids double as item ids for the inventory.
const (
	BlockAir      byte = 0
	BlockDirt     byte = 1 // torpaq: 1 vuruş
	BlockBedrock  byte = 2 // qırılmaz
	BlockRock     byte = 3 // daş: 3 vuruş
	BlockObsidian byte = 4 // obsidian: 10 vuruş
	BlockLava     byte = 5 // hazard: zərər + itələmə
	BlockDoor     byte = 6 // əsas qapı (overlay)
	BlockBgDirt   byte = 7 // torpaq divar (background)
)

// Blocks is the authoritative block registry.
var Blocks = map[byte]BlockDef{
	BlockAir:      {Name: "hava", Layer: LayerFG},
	BlockDirt:     {Name: "torpaq", Layer: LayerFG, Solid: true, Hits: 1, DropSelf: true},
	BlockBedrock:  {Name: "bedrock", Layer: LayerFG, Solid: true, Hits: 0},
	BlockRock:     {Name: "daş", Layer: LayerFG, Solid: true, Hits: 3, DropSelf: true},
	BlockObsidian: {Name: "obsidian", Layer: LayerFG, Solid: true, Hits: 10, DropSelf: true},
	BlockLava:     {Name: "lava", Layer: LayerFG, Solid: false, Hits: 1, DropSelf: true, Hazard: true},
	BlockDoor:     {Name: "əsas qapı", Layer: LayerOverlay, Hits: 0},
	BlockBgDirt:   {Name: "torpaq divar", Layer: LayerBG, Hits: 1, DropSelf: true},
}

// Breakable reports whether a block id on its layer can be punched away.
func Breakable(id byte) bool {
	def, ok := Blocks[id]
	return ok && def.Hits > 0
}

// SolidBlock reports whether the block is a collision-solid body.
func SolidBlock(id byte) bool {
	def, ok := Blocks[id]
	return ok && def.Solid
}

// PlaceableOn reports whether an item id may be placed on the given layer.
func PlaceableOn(itemID byte, layer byte) bool {
	def, ok := Blocks[itemID]
	if !ok || itemID == BlockAir || itemID == BlockDoor {
		return false // doors are world objects, not inventory items
	}
	return def.Layer == layer
}

// BlockName returns the display name of a block id.
func BlockName(id byte) string {
	if def, ok := Blocks[id]; ok {
		return def.Name
	}
	return "?"
}

// StarterKit is granted to brand new accounts so the placement/pickup demo
// works immediately (documented in docs/MILESTONE-PART2.md).
func StarterKit() map[byte]uint16 {
	return map[byte]uint16{
		BlockDirt:   20,
		BlockRock:   10,
		BlockLava:   2,
		BlockBgDirt: 10,
	}
}
