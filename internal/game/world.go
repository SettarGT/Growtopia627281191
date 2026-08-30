package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/settargt/gtcore/internal/protocol"
)

// Block ids (Part 1 test set).
const (
	BlockAir     byte = 0
	BlockDirt    byte = 1 // breakable: 3 punches
	BlockBedrock byte = 2 // unbreakable world border/floor
)

// PunchesToBreak is how many punches a dirt block takes.
const PunchesToBreak = 3

// DamageDecay is how long block damage persists without new punches.
const DamageDecay = 4 * 1e9 // nanoseconds (4s)

// PunchCooldown limits punch frequency server-side.
const PunchCooldownNs = 150 * 1e6 // 150ms

// World is the tile grid of one world, held fully in RAM while the world
// is loaded (see TDD section 4: no database query happens on block edits).
type World struct {
	Name string
	W, H int
	Tiles []byte

	Revision int64
}

// NewDefaultWorld generates the Part 1 test world: 100x54 tiles with a
// bedrock floor and a dirt surface layer.
func NewDefaultWorld(name string) *World {
	w, h := 100, 54
	world := &World{Name: name, W: w, H: h, Tiles: make([]byte, w*h), Revision: 1}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case y >= h-3:
				world.Tiles[y*w+x] = BlockBedrock
			case y >= h-5:
				world.Tiles[y*w+x] = BlockDirt
			}
		}
	}
	// a few floating platforms to make the movement/punch demo interesting
	platforms := [][4]int{{14, 40, 8, 1}, {30, 34, 6, 1}, {44, 40, 10, 1}, {62, 33, 6, 1}, {76, 40, 8, 1}}
	for _, pl := range platforms {
		for x := pl[0]; x < pl[0]+pl[2]; x++ {
			for y := pl[1]; y < pl[1]+pl[3]; y++ {
				if world.InBounds(x, y) {
					world.Tiles[y*w+x] = BlockDirt
				}
			}
		}
	}
	return world
}

// InBounds reports whether the tile coordinate is inside the grid.
func (w *World) InBounds(x, y int) bool { return x >= 0 && y >= 0 && x < w.W && y < w.H }

// Tile returns the block id at a coordinate (air when out of bounds).
func (w *World) Tile(x, y int) byte {
	if !w.InBounds(x, y) {
		return BlockAir
	}
	return w.Tiles[y*w.W+x]
}

// SetTile writes a block id if in bounds.
func (w *World) SetTile(x, y int, id byte) {
	if w.InBounds(x, y) {
		w.Tiles[y*w.W+x] = id
	}
}

// SolidAt implements CollisionWorld. The world is closed at the sides and
// bottom so players can never walk out of it.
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
	return w.Tiles[ty*w.W+tx] != BlockAir
}

// WidthTiles implements CollisionWorld.
func (w *World) WidthTiles() int { return w.W }

// HeightTiles implements CollisionWorld.
func (w *World) HeightTiles() int { return w.H }

// Breakable reports whether a block id can be punched away.
func Breakable(id byte) bool { return id == BlockDirt }

// SurfaceY returns the pixel Y where a player should spawn at tile column x.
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

// EncodeBlob serializes the grid and compresses it with zlib.
//
// Raw layout: [u16 width][u16 height][width*height block ids]
// This is the *single* binary blob that is both broadcast to clients
// (S2CWorldData) and persisted to the database (worlds.data BYTEA) —
// one world == one row == one cell, never one row per block.
func (w *World) EncodeBlob() ([]byte, error) {
	var raw bytes.Buffer
	raw.Grow(4 + len(w.Tiles))
	var hdr [4]byte
	binary.LittleEndian.PutUint16(hdr[0:2], uint16(w.W))
	binary.LittleEndian.PutUint16(hdr[2:4], uint16(w.H))
	raw.Write(hdr[:])
	raw.Write(w.Tiles)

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

// DecodeBlob inflates and parses a world blob produced by EncodeBlob.
func DecodeBlob(name string, blob []byte) (*World, error) {
	zr, err := zlib.NewReader(bytes.NewReader(blob))
	if err != nil {
		return nil, fmt.Errorf("world: zlib: %w", err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, 1<<20))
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
	if len(raw) != 4+w*h {
		return nil, fmt.Errorf("world: expected %d tiles, got %d", w*h, len(raw)-4)
	}
	world := &World{Name: name, W: w, H: h, Tiles: make([]byte, w*h)}
	copy(world.Tiles, raw[4:])
	return world, nil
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
