package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
)

// DamageReset is how long block damage persists without new punches before
// the server restores the tile to full health (TDD Part 2: 5 saniyə).
const DamageReset = 5 * 1e9 // ns

// PunchCooldownNs limits punch frequency server-side.
const PunchCooldownNs = 200 * 1e6 // 200ms

// DefaultWorldW/H: TDD Part 2 — 100 sütun × 60 sətir = 6000 xana.
const (
	DefaultWorldW = 100
	DefaultWorldH = 60
)

// Plant — bir xanada böyüyən toxum/ağac (TDD Part 3 §3).
// Şərhlər: serverdə TAYMER YOXDUR — yalnız iki timestamp saxlanılır:
// Plant_Timestamp (əkilmə) və Harvest_Timestamp (hazır olacaq vaxt).
// Taymer əvəzinə klient (Current_Time - Plant_Timestamp) fərqinə baxaraq
// böyümə mərhələsini ÖZÜ hesablayıb göstərir.
type Plant struct {
	Item       uint16    // toxum item id
	PlantedAt  time.Time // əkilmə anı
	HarvestAt  time.Time // hazır olacaq an = əkilmə + Grow_Time
}

// Grown — ağac tam böyüyübmü?
func (p *Plant) Grown(now time.Time) bool { return !now.Before(p.HarvestAt) }

// Progress — 0..1 böyümə faizi (render mərhələləri üçün).
func (p *Plant) Progress(now time.Time) float64 {
	if p.HarvestAt.Equal(p.PlantedAt) {
		return 1
	}
	d := p.HarvestAt.Sub(p.PlantedAt).Seconds()
	if d <= 0 {
		return 1
	}
	e := now.Sub(p.PlantedAt).Seconds()
	if e < 0 {
		return 0
	}
	if e > d {
		return 1
	}
	return e / d
}

// World is the layered tile grid of one world, held fully in RAM while the
// world is loaded (TDD §4 Part 1: no database query happens on block edits).
//
// Layers:
//   0 = foreground (qatı bloklar — collision)
//   1 = background (divarlar — collision-a təsir etmir)
//   2 = overlay/objects (əsas qapı kimi xüsusi obyektlər)
type World struct {
	Name     string
	W, H     int
	Layers   [][]byte // [LayerCount][W*H]
	Revision int64
	Plants   map[int]*Plant // tileIndex -> plant (actor-owned)
	db       *ItemDB
}

// NewDefaultWorld generates the Part 2 test world: 100x60 tiles with a
// bedrock frame (bottom row + side columns), a dirt/rock ground, floating
// platforms, lava pools and the main door.
func NewDefaultWorld(name string, db *ItemDB) *World {
	if db == nil {
		db = DefaultItemDB()
	}
	w, h := DefaultWorldW, DefaultWorldH
	world := &World{Name: name, W: w, H: h, Revision: 1, db: db,
		Plants: map[int]*Plant{}}
	world.Layers = make([][]byte, LayerCount)
	for i := range world.Layers {
		world.Layers[i] = make([]byte, w*h)
	}

	set := func(layer, x, y int, id byte) {
		if x >= 0 && y >= 0 && x < w && y < h {
			world.Layers[layer][y*w+x] = id
		}
	}

	// --- bedrock frame: bottom row (Y:59) + side columns ---
	for x := 0; x < w; x++ {
		set(LayerFG, x, h-1, BlockBedrock)
	}
	for y := 0; y < h; y++ {
		set(LayerFG, 0, y, BlockBedrock)
		set(LayerFG, w-1, y, BlockBedrock)
	}

	// --- ground: dirt with rock base (rows 55..58), bedrock at 59 ---
	for x := 1; x < w-1; x++ {
		set(LayerFG, x, 55, BlockDirt)
		set(LayerFG, x, 56, BlockDirt)
		set(LayerFG, x, 57, BlockRock)
		set(LayerFG, x, 58, BlockRock)
		// background wall behind the ground for visual depth
		for y := 54; y <= 58; y++ {
			set(LayerBG, x, y, BlockBgDirt)
		}
	}

	// --- lava pools carved into the surface (hazard demo) ---
	for _, pool := range [][2]int{{20, 4}, {72, 5}} {
		for dx := 0; dx < pool[1]; dx++ {
			set(LayerFG, pool[0]+dx, 55, BlockLava)
		}
	}

	// --- floating platforms ---
	platforms := [][4]int{
		{14, 46, 8, 1}, {30, 40, 6, 1}, {44, 46, 10, 1},
		{62, 39, 6, 1}, {76, 46, 8, 1}, {25, 30, 5, 1}, {60, 28, 6, 1},
		{10, 36, 5, 1}, {85, 34, 6, 1},
	}
	for _, pl := range platforms {
		for x := pl[0]; x < pl[0]+pl[2]; x++ {
			for y := pl[1]; y < pl[1]+pl[3]; y++ {
				set(LayerFG, x, y, BlockRock)
			}
		}
	}

	// --- obsidian pillar (10-hit block demo) ---
	for y := 52; y <= 54; y++ {
		set(LayerFG, 55, y, BlockObsidian)
	}

	// --- main door on the surface ---
	world.EnsureDoor()
	return world
}

// DoorCol is the tile column of the main door.
const DoorCol = 50

// EnsureDoor places the main door on the surface if it is missing.
func (w *World) EnsureDoor() {
	// find the surface row at DoorCol (first solid fg tile)
	surface := w.H - 1
	for y := 0; y < w.H; y++ {
		if w.db.TileSolid(w.LayerTile(LayerFG, DoorCol, y)) {
			surface = y
			break
		}
	}
	doorY := surface - 1
	if doorY < 1 {
		doorY = 1
	}
	// clear any fg block at the door tile so the door stays visible/reachable
	w.SetLayerTile(LayerFG, DoorCol, doorY, BlockAir)
	w.SetLayerTile(LayerOverlay, DoorCol, doorY, BlockDoor)
}

// DoorSpawn returns the spawn pixel position at the main door.
func (w *World) DoorSpawn() (float64, float64) {
	return float64(DoorCol)*TileSize + TileSize/2, w.SurfaceY(DoorCol)
}

// InBounds reports whether the tile coordinate is inside the grid.
func (w *World) InBounds(x, y int) bool { return x >= 0 && y >= 0 && x < w.W && y < w.H }

// Tile returns the foreground block id at a coordinate (air when OOB).
func (w *World) Tile(x, y int) byte { return w.LayerTile(LayerFG, x, y) }

// LayerTile returns the block id on a layer at a coordinate.
func (w *World) LayerTile(layer byte, x, y int) byte {
	if layer >= LayerCount || !w.InBounds(x, y) {
		return BlockAir
	}
	return w.Layers[layer][y*w.W+x]
}

// SetTile writes a foreground block id if in bounds.
func (w *World) SetTile(x, y int, id byte) { w.SetLayerTile(LayerFG, x, y, id) }

// SetLayerTile writes a block id on a layer if in bounds.
func (w *World) SetLayerTile(layer byte, x, y int, id byte) {
	if layer < LayerCount && w.InBounds(x, y) {
		w.Layers[layer][y*w.W+x] = id
	}
}

// SolidAt implements CollisionWorld. The world is closed at the sides and
// bottom (virtual bedrock), the sky is open. Only the FOREGROUND layer
// participates in collision — background walls never block movement.
func (w *World) SolidAt(tx, ty int) bool {
	if tx < 0 || tx >= w.W {
		return true // side walls
	}
	if ty >= w.H {
		return true // floor below the map
	}
	if ty < 0 {
		return false // open sky
	}
	return w.db.TileSolid(w.Layers[LayerFG][ty*w.W+tx])
}

// WidthTiles implements CollisionWorld.
func (w *World) WidthTiles() int { return w.W }

// HeightTiles implements CollisionWorld.
func (w *World) HeightTiles() int { return w.H }

// SurfaceY returns the pixel Y where a player should stand at tile column x.
func (w *World) SurfaceY(tileX int) float64 {
	const halfH = PlayerH / 2
	for y := 0; y < w.H; y++ {
		if w.SolidAt(tileX, y) {
			if y == 0 {
				return halfH + 0.01
			}
			return float64(y)*TileSize - halfH - 0.01
		}
	}
	return float64(w.H-1)*TileSize - halfH - 0.01
}

// PlantAt — xanadakı bitki (yoxdursa nil).
func (w *World) PlantAt(x, y int) *Plant {
	if w.Plants == nil || !w.InBounds(x, y) {
		return nil
	}
	return w.Plants[y*w.W+x]
}

// SetPlant — xanaya bitki qoyur / silir (id=nil).
func (w *World) SetPlant(x, y int, p *Plant) {
	if w.Plants == nil {
		w.Plants = map[int]*Plant{}
	}
	if !w.InBounds(x, y) {
		return
	}
	key := y*w.W + x
	if p == nil {
		delete(w.Plants, key)
		return
	}
	w.Plants[key] = p
}

// EncodeBlob serializes the layered grid + plants and compresses it with zlib.
//
// Layout (v3): [u16 width][u16 height][u8 layerCount=3]
//              [layer0 (fg) w*h][layer1 (bg) w*h][layer2 (overlay) w*h]
//              [u16 plantCount] x {[u16 tx][u16 ty][u16 item]
//                                  [u32 plantedAtSec][u32 harvestAtSec]}
// v2 = layers-only (uzunluq dəqiq 5+3wh), v1 = tək layer (4+wh) — hər ikisi
// DecodeBlob tərəfindən avtomatik miqrasiya olunur.
// Bu, həm S2CWorldData paketi, həm bazadakı worlds.data hüceyrəsidir.
func (w *World) EncodeBlob() ([]byte, error) {
	var raw bytes.Buffer
	raw.Grow(5 + LayerCount*len(w.Layers[LayerFG]) + 2 + 15*len(w.Plants))
	var hdr [5]byte
	binary.LittleEndian.PutUint16(hdr[0:2], uint16(w.W))
	binary.LittleEndian.PutUint16(hdr[2:4], uint16(w.H))
	hdr[4] = LayerCount
	raw.Write(hdr[:])
	for l := 0; l < LayerCount; l++ {
		raw.Write(w.Layers[l])
	}

	// --- plants (v3 bölməsi) ---
	var pl bytes.Buffer
	cnt := uint16(0)
	for key, p := range w.Plants {
		x, y := key%w.W, key/w.W
		var rec [14]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(x))
		binary.LittleEndian.PutUint16(rec[2:4], uint16(y))
		binary.LittleEndian.PutUint16(rec[4:6], p.Item)
		binary.LittleEndian.PutUint32(rec[6:10], uint32(p.PlantedAt.Unix()))
		binary.LittleEndian.PutUint32(rec[10:14], uint32(p.HarvestAt.Unix()))
		pl.Write(rec[:])
		cnt++
	}
	var cntBuf [2]byte
	binary.LittleEndian.PutUint16(cntBuf[:], cnt)
	raw.Write(cntBuf[:])
	raw.Write(pl.Bytes())

	var out bytes.Buffer
	zw := zlib.NewWriter(&out)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// EncodeBlobTiles — yalnız tile bölməsini yazır (plant-larsız, köhnə v2).
func (w *World) EncodeBlobTiles() ([]byte, error) {
	saved := w.Plants
	w.Plants = nil
	defer func() { w.Plants = saved }()
	return w.EncodeBlob()
}

// DecodeBlob inflates and parses a world blob (v3 plants, v2 layered,
// v1 Part 1 single-layer — transparent migration).
func DecodeBlob(name string, blob []byte, db *ItemDB) (*World, error) {
	if db == nil {
		db = DefaultItemDB()
	}
	zr, err := zlib.NewReader(bytes.NewReader(blob))
	if err != nil {
		return nil, fmt.Errorf("world: zlib: %w", err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, 1<<22))
	if err != nil {
		return nil, fmt.Errorf("world: inflate: %w", err)
	}
	if len(raw) < 4 {
		return nil, fmt.Errorf("world: blob too short")
	}
	w := int(binary.LittleEndian.Uint16(raw[0:2]))
	h := int(binary.LittleEndian.Uint16(raw[2:4]))
	if w < 1 || h < 1 || w > 512 || h > 512 {
		return nil, fmt.Errorf("world: bad dimensions %dx%d", w, h)
	}
	area := w * h

	world := &World{Name: name, W: w, H: h, db: db, Plants: map[int]*Plant{}}

	// v2/v3: [5-byte header][3 layers]...
	if raw[4] == LayerCount && len(raw) >= 5+LayerCount*area {
		world.Layers = make([][]byte, LayerCount)
		for l := 0; l < LayerCount; l++ {
			world.Layers[l] = make([]byte, area)
			copy(world.Layers[l], raw[5+l*area:5+(l+1)*area])
		}
		// v3: qalan baytlar plant bölməsidir
		rest := raw[5+LayerCount*area:]
		if len(rest) >= 2 {
			n := int(binary.LittleEndian.Uint16(rest[0:2]))
			if len(rest) == 2+14*n {
				for i := 0; i < n; i++ {
					rec := rest[2+14*i : 2+14*(i+1)]
					x := int(binary.LittleEndian.Uint16(rec[0:2]))
					y := int(binary.LittleEndian.Uint16(rec[2:4]))
					item := binary.LittleEndian.Uint16(rec[4:6])
					planted := int64(binary.LittleEndian.Uint32(rec[6:10]))
					harvest := int64(binary.LittleEndian.Uint32(rec[10:14]))
					if world.InBounds(x, y) && db.IsSeed(item) {
						world.Plants[y*w+x] = &Plant{
							Item:       item,
							PlantedAt:  time.Unix(planted, 0),
							HarvestAt:  time.Unix(harvest, 0),
						}
					}
				}
			} else if len(rest) != 0 {
				return nil, fmt.Errorf("world: plant bölməsi xətalı (%d bayt)", len(rest))
			}
		}
		return world, nil
	}

	// v1 (Part 1): [4-byte header][single fg layer]
	if len(raw) == 4+area {
		world.Layers = make([][]byte, LayerCount)
		for l := 0; l < LayerCount; l++ {
			world.Layers[l] = make([]byte, area)
		}
		copy(world.Layers[LayerFG], raw[4:4+area])
		// enforce the bedrock frame
		for x := 0; x < w; x++ {
			world.SetLayerTile(LayerFG, x, h-1, BlockBedrock)
		}
		for y := 0; y < h; y++ {
			world.SetLayerTile(LayerFG, 0, y, BlockBedrock)
			world.SetLayerTile(LayerFG, w-1, y, BlockBedrock)
		}
		world.EnsureDoor()
		return world, nil
	}
	return nil, fmt.Errorf("world: unexpected blob size %d for %dx%d", len(raw), w, h)
}

// WorldDataPacket builds the join packet for this world.
func (w *World) WorldDataPacket() (protocol.WorldData, error) {
	blob, err := w.EncodeBlob()
	if err != nil {
		return protocol.WorldData{}, err
	}
	return protocol.WorldData{
		Name: w.Name,
		W:    uint16(w.W),
		H:    uint16(w.H),
		Zlib: blob,
	}, nil
}
