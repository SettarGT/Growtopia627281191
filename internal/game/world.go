package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/settargt/gtcore/internal/protocol"
)

// PunchesToBreak is now per-block-type (see Blocks registry).

// DamageReset is how long block damage persists without new punches before
// the server restores the tile to full health (TDD: 5 saniyə).
const DamageReset = 5 * 1e9 // ns

// PunchCooldownNs limits punch frequency server-side.
const PunchCooldownNs = 200 * 1e6 // 200ms

// DefaultWorldW/H: TDD Part 2 — 100 sütun × 60 sətir = 6000 xana.
const (
	DefaultWorldW = 100
	DefaultWorldH = 60
)

// World is the layered tile grid of one world, held fully in RAM while the
// world is loaded (TDD §4 Part 1: no database query happens on block edits).
//
// Layers:
//   0 = foreground (qatı bloklar — collision)
//   1 = background (divarlar — collision-a təsir etmir)
//   2 = overlay/objects (qapılar və xüsusi obyektlər)
type World struct {
	Name   string
	W, H   int
	Layers [][]byte // [LayerCount][W*H]
	Revision int64
}

// NewDefaultWorld generates the Part 2 test world: 100x60 tiles with a
// bedrock frame (bottom row + side columns), a dirt/rock ground, floating
// platforms, lava pools and the main door.
func NewDefaultWorld(name string) *World {
	w, h := DefaultWorldW, DefaultWorldH
	world := &World{Name: name, W: w, H: h, Revision: 1}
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
		if SolidBlock(w.LayerTile(LayerFG, DoorCol, y)) {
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
	return SolidBlock(w.Layers[LayerFG][ty*w.W+tx])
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

// EncodeBlob serializes the layered grid and compresses it with zlib.
//
// Layout (v2): [u16 width][u16 height][u8 layerCount=3]
//              [layer0 (fg) w*h][layer1 (bg) w*h][layer2 (overlay) w*h]
// This is the *single* binary blob that is both broadcast to clients
// (S2CWorldData) and persisted to the database (worlds.data BYTEA) —
// one world == one row == one cell, never one row per block.
func (w *World) EncodeBlob() ([]byte, error) {
	var raw bytes.Buffer
	raw.Grow(5 + LayerCount*len(w.Layers[LayerFG]))
	var hdr [5]byte
	binary.LittleEndian.PutUint16(hdr[0:2], uint16(w.W))
	binary.LittleEndian.PutUint16(hdr[2:4], uint16(w.H))
	hdr[4] = LayerCount
	raw.Write(hdr[:])
	for l := 0; l < LayerCount; l++ {
		raw.Write(w.Layers[l])
	}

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

// DecodeBlob inflates and parses a world blob (v2 layered, or v1 Part 1
// single-layer which is transparently migrated).
func DecodeBlob(name string, blob []byte) (*World, error) {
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

	// v2: [5-byte header][3 layers]
	if len(raw) == 5+LayerCount*w*h && raw[4] == LayerCount {
		world := &World{Name: name, W: w, H: h}
		world.Layers = make([][]byte, LayerCount)
		for l := 0; l < LayerCount; l++ {
			world.Layers[l] = make([]byte, w*h)
			copy(world.Layers[l], raw[5+l*w*h:5+(l+1)*w*h])
		}
		return world, nil
	}

	// v1 (Part 1): [4-byte header][single fg layer]
	if len(raw) == 4+w*h {
		return migrateV1(name, w, h, raw[4:]), nil
	}
	return nil, fmt.Errorf("world: unexpected blob size %d for %dx%d", len(raw), w, h)
}

// migrateV1 upgrades a Part 1 world to the layered v2 grid: old tiles become
// the foreground layer, a bedrock frame is enforced and the main door is
// added.
func migrateV1(name string, w, h int, oldTiles []byte) *World {
	world := &World{Name: name, W: w, H: h}
	world.Layers = make([][]byte, LayerCount)
	for l := 0; l < LayerCount; l++ {
		world.Layers[l] = make([]byte, w*h)
	}
	copy(world.Layers[LayerFG], oldTiles)
	// enforce the bedrock frame
	for x := 0; x < w; x++ {
		world.SetLayerTile(LayerFG, x, h-1, BlockBedrock)
	}
	for y := 0; y < h; y++ {
		world.SetLayerTile(LayerFG, 0, y, BlockBedrock)
		world.SetLayerTile(LayerFG, w-1, y, BlockBedrock)
	}
	// old dirt ids (1) keep their meaning; old bedrock (2) too.
	world.EnsureDoor()
	return world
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
