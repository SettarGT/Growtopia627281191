package game

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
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
	Locks    []*Lock        // Part 4 §1: qoyulmuş kilidlər (actor-owned)
	Doors    map[int]*DoorAttr // Part 4 §6: qapı atributları (tileIndex -> attr)
	db       *ItemDB

	// lockGrid — tileIndex → Locks index+1 (0 = kilid yoxdur). Rebuild yalnız
	// kilid qoyulub/silinəndə baş verir → punch/place yolu O(1) qalır (TDD §1).
	lockGrid []int32
}

// Lock — bir kilid blokunun qeydi (TDD Part 4 §1).
// OwnerName yeganə avtoritetdir (adlar unikaldır); Access adları lowercase.
type Lock struct {
	Item      uint16 // kilid item id (20 WL, 23 Small, 24 Big, 25 Huge)
	OwnerID   int64  // istifadəçi id (audit/log üçün)
	OwnerName string
	TileX     int
	TileY     int
	Access    map[string]struct{} // lowercase istifadəçi adları
}

// HasAccess — ad (case-insensitive) access list-dədirmi?
func (l *Lock) HasAccess(name string) bool {
	_, ok := l.Access[strings.ToLower(name)]
	return ok
}

// IsOwner — istifadəçi bu kilidin sahibidirmi?
func (l *Lock) IsOwner(name string, userID int64) bool {
	return userID == l.OwnerID || strings.EqualFold(name, l.OwnerName)
}

// DoorAttr — qoyulmuş qapının atributları (TDD Part 4 §6).
type DoorAttr struct {
	TargetWorld string // boşdursa → hədəf təyin edilməyib
	DoorID      string // hədəf dünyada konkret qapı yanına spawn (boş = spawn)
	Password    string // boşdursa → şifrəsiz
	OwnerID     int64  // qapını qoyan
	OwnerName   string
}

// IsDoorOwner — qapını qoyan oyunçudurmu?
func (d *DoorAttr) IsDoorOwner(name string, userID int64) bool {
	if d == nil {
		return false
	}
	return userID == d.OwnerID || strings.EqualFold(name, d.OwnerName)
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
		Plants: map[int]*Plant{}, Doors: map[int]*DoorAttr{}}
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

// ---------------------------------------------------------------------------
// Kilidlər (TDD Part 4 §1) — bütün metodlar room actor threadində çağrılır.
// ---------------------------------------------------------------------------

// RebuildLockGrid — kilid sahələrini O(1) sorğu gridinə çevirir.
// Yalnız kilid qoyulub/silinəndə çağrılır (амortizasiya olunmuş O(kilid sayı)).
func (w *World) RebuildLockGrid() {
	w.lockGrid = make([]int32, w.W*w.H)
	for i, l := range w.Locks {
		r := w.lockRadius(l.Item)
		if r < 0 {
			continue
		}
		if r == 0 { // World Lock — bütün dünya
			for j := range w.lockGrid {
				w.lockGrid[j] = int32(i + 1)
			}
			continue
		}
		for dy := -r; dy <= r; dy++ {
			for dx := -r; dx <= r; dx++ {
				x, y := l.TileX+dx, l.TileY+dy
				if x < 0 || y < 0 || x >= w.W || y >= w.H {
					continue
				}
				w.lockGrid[y*w.W+x] = int32(i + 1)
			}
		}
	}
}

// lockRadius — kilid iteminin radiusunu ItemDB-dən alır.
func (w *World) lockRadius(item uint16) int {
	if w.db == nil {
		return -1
	}
	return w.db.LockRadiusOf(item)
}

// WorldLock — dünyadaki World Lock (yoxdursa nil).
func (w *World) WorldLock() *Lock {
	for _, l := range w.Locks {
		if l.Item == ItemWorldLock {
			return l
		}
	}
	return nil
}

// SmallLockAt — bu xananı əhatə edən qeyri-WL kilid (yoxdursa nil).
func (w *World) SmallLockAt(x, y int) *Lock {
	if w.lockGrid == nil || !w.InBounds(x, y) {
		return nil
	}
	idx := w.lockGrid[y*w.W+x]
	if idx <= 0 {
		return nil
	}
	l := w.Locks[idx-1]
	if l == nil || l.Item == ItemWorldLock {
		return nil
	}
	return l
}

// EffectiveLockAt — TDD §1 icazə zənciri üçün effektiv kilid:
// WL varsa → kiçik kilidlər PASİVDİR, hər yerdə WL qaytarılır;
// yoxsa xananı əhatə edən kiçik kilid.
func (w *World) EffectiveLockAt(x, y int) *Lock {
	if wl := w.WorldLock(); wl != nil {
		return wl
	}
	return w.SmallLockAt(x, y)
}

// PlaceLock — kilid blokunu qoyur: FG tile + Lock qeydi + grid rebuild.
// WL artıq varsa və ya yeni WL qoyulursa xüsusi qaydalar room-da yoxlanılır.
func (w *World) PlaceLock(x, y int, item uint16, ownerID int64, ownerName string) *Lock {
	if !w.InBounds(x, y) {
		return nil
	}
	l := &Lock{
		Item:      item,
		OwnerID:   ownerID,
		OwnerName: ownerName,
		TileX:     x,
		TileY:     y,
		Access:    map[string]struct{}{},
	}
	w.Locks = append(w.Locks, l)
	w.SetLayerTile(LayerFG, x, y, byte(item))
	w.RebuildLockGrid()
	return l
}

// LockAtTile — öz TILE-ı bu koordinatda olan kilid (bloku qıranda).
func (w *World) LockAtTile(x, y int) *Lock {
	for _, l := range w.Locks {
		if l.TileX == x && l.TileY == y {
			return l
		}
	}
	return nil
}

// RemoveLock — kilidi (öz tile-ından) silir, tile-ı təmizləyir, grid-i rebuild.
func (w *World) RemoveLock(x, y int) *Lock {
	for i, l := range w.Locks {
		if l.TileX == x && l.TileY == y {
			w.Locks = append(w.Locks[:i], w.Locks[i+1:]...)
			if w.InBounds(x, y) && int(w.LayerTile(LayerFG, x, y)) == int(l.Item) {
				w.SetLayerTile(LayerFG, x, y, BlockAir)
			}
			w.RebuildLockGrid()
			return l
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Qapılar (TDD Part 4 §6)
// ---------------------------------------------------------------------------

// DoorAt — bu xanadakı qapı atributları (yoxdursa nil).
func (w *World) DoorAt(x, y int) *DoorAttr {
	if w.Doors == nil || !w.InBounds(x, y) {
		return nil
	}
	return w.Doors[y*w.W+x]
}

// SetDoorAttr — qapı atributlarını yazır (attr==nil → sil).
func (w *World) SetDoorAttr(x, y int, attr *DoorAttr) {
	if w.Doors == nil {
		w.Doors = map[int]*DoorAttr{}
	}
	if !w.InBounds(x, y) {
		return
	}
	key := y*w.W + x
	if attr == nil {
		delete(w.Doors, key)
		return
	}
	w.Doors[key] = attr
}

// ---------------------------------------------------------------------------
// Blob v4 (TDD Part 4) — kilidlər və qapılar blob-a yazılır/oxunur.
// ---------------------------------------------------------------------------

// writeBlobStr — blob-a [u8 len][bytes] yazır (klient protokolundan asılı deyil).
func writeBlobStr(buf *bytes.Buffer, s string) {
	if len(s) > 255 {
		s = s[:255]
	}
	buf.WriteByte(byte(len(s)))
	buf.WriteString(s)
}

func readBlobStr(b []byte, off int) (string, int, error) {
	if off >= len(b) {
		return "", off, fmt.Errorf("world: blob string kəsilib")
	}
	n := int(b[off])
	off++
	if off+n > len(b) {
		return "", off, fmt.Errorf("world: blob string kəsilib")
	}
	return string(b[off : off+n]), off + n, nil
}

// EncodeBlob serializes the layered grid + plants + locks + doors and
// compresses it with zlib.
//
// Layout (v4): [u16 width][u16 height][u8 layerCount=3]
//              [layer0 (fg) w*h][layer1 (bg) w*h][layer2 (overlay) w*h]
//              [u16 plantCount] x {[u16 tx][u16 ty][u16 item]
//                                  [u32 plantedAtSec][u32 harvestAtSec]}
//              [u16 lockCount] x {[u16 tx][u16 ty][u16 item][i64 ownerID]
//                                 [str ownerName][u8 n][n × str access]}
//              [u16 doorCount] x {[u16 tx][u16 ty][str target][str id][str pass]}
// v3 = plants-only, v2 = layers-only, v1 = tək layer — hamısı DecodeBlob
// tərəfindən avtomatik miqrasiya olunur.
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

	// --- locks (v4 bölməsi) ---
	var lk bytes.Buffer
	for _, l := range w.Locks {
		var rec [14]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(l.TileX))
		binary.LittleEndian.PutUint16(rec[2:4], uint16(l.TileY))
		binary.LittleEndian.PutUint16(rec[4:6], l.Item)
		binary.LittleEndian.PutUint64(rec[6:14], uint64(l.OwnerID))
		lk.Write(rec[:])
		writeBlobStr(&lk, l.OwnerName)
		n := len(l.Access)
		if n > 255 {
			n = 255
		}
		lk.WriteByte(byte(n))
		i := 0
		for name := range l.Access {
			if i >= n {
				break
			}
			writeBlobStr(&lk, name)
			i++
		}
	}
	var lkCnt [2]byte
	binary.LittleEndian.PutUint16(lkCnt[:], uint16(len(w.Locks)))
	raw.Write(lkCnt[:])
	raw.Write(lk.Bytes())

	// --- doors (v4 bölməsi) ---
	var dr bytes.Buffer
	for key, d := range w.Doors {
		var rec [4]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(key%w.W))
		binary.LittleEndian.PutUint16(rec[2:4], uint16(key/w.W))
		dr.Write(rec[:])
		writeBlobStr(&dr, d.TargetWorld)
		writeBlobStr(&dr, d.DoorID)
		writeBlobStr(&dr, d.Password)
		var own [8]byte
		binary.LittleEndian.PutUint64(own[:], uint64(d.OwnerID))
		dr.Write(own[:])
		writeBlobStr(&dr, d.OwnerName)
	}
	var drCnt [2]byte
	binary.LittleEndian.PutUint16(drCnt[:], uint16(len(w.Doors)))
	raw.Write(drCnt[:])
	raw.Write(dr.Bytes())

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

// DecodeBlob inflates and parses a world blob (v4 locks+doors, v3 plants,
// v2 layered, v1 Part 1 single-layer — transparent migration).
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

	world := &World{Name: name, W: w, H: h, db: db, Plants: map[int]*Plant{},
		Doors: map[int]*DoorAttr{}}

	// v2/v3/v4: [5-byte header][3 layers]...
	if raw[4] == LayerCount && len(raw) >= 5+LayerCount*area {
		world.Layers = make([][]byte, LayerCount)
		for l := 0; l < LayerCount; l++ {
			world.Layers[l] = make([]byte, area)
			copy(world.Layers[l], raw[5+l*area:5+(l+1)*area])
		}
		// v3: plant sayı + qeydlər; ondan sonrakı baytlar v4 bölmələridir
		rest := raw[5+LayerCount*area:]
		if len(rest) >= 2 {
			n := int(binary.LittleEndian.Uint16(rest[0:2]))
			if len(rest) >= 2+14*n {
				off := 2
				for i := 0; i < n; i++ {
					rec := rest[off : off+14]
					off += 14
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
				rest = rest[off:]
				// --- v4: kilidlər ---
				if len(rest) >= 2 {
					lkN := int(binary.LittleEndian.Uint16(rest[0:2]))
					off = 2
					for i := 0; i < lkN; i++ {
						if off+14 > len(rest) {
							return nil, fmt.Errorf("world: kilid qeydi kəsılıb")
						}
						rec := rest[off : off+14]
						off += 14
						tx := int(binary.LittleEndian.Uint16(rec[0:2]))
						ty := int(binary.LittleEndian.Uint16(rec[2:4]))
						item := binary.LittleEndian.Uint16(rec[4:6])
						ownerID := int64(binary.LittleEndian.Uint64(rec[6:14]))
						ownerName, o2, err := readBlobStr(rest, off)
						if err != nil {
							return nil, err
						}
						off = o2
						if off >= len(rest) {
							return nil, fmt.Errorf("world: kilid access bölməsi kəsılıb")
						}
						aN := int(rest[off])
						off++
						access := make(map[string]struct{}, aN)
						for j := 0; j < aN; j++ {
							an, o3, err := readBlobStr(rest, off)
							if err != nil {
								return nil, err
							}
							off = o3
							access[strings.ToLower(an)] = struct{}{}
						}
						if world.InBounds(tx, ty) && db.IsLock(item) {
							world.Locks = append(world.Locks, &Lock{
								Item: item, OwnerID: ownerID, OwnerName: ownerName,
								TileX: tx, TileY: ty, Access: access,
							})
						}
					}
					rest = rest[off:]
					// --- v4: qapılar ---
					if len(rest) >= 2 {
						drN := int(binary.LittleEndian.Uint16(rest[0:2]))
						off = 2
						for i := 0; i < drN; i++ {
							if off+4 > len(rest) {
								return nil, fmt.Errorf("world: qapı qeydi kəsılıb")
							}
							rec := rest[off : off+4]
							off += 4
							tx := int(binary.LittleEndian.Uint16(rec[0:2]))
							ty := int(binary.LittleEndian.Uint16(rec[2:4]))
							target, o2, err := readBlobStr(rest, off)
							if err != nil {
								return nil, err
							}
							off = o2
							doorID, o3, err := readBlobStr(rest, off)
							if err != nil {
								return nil, err
							}
							off = o3
							pass, o4, err := readBlobStr(rest, off)
							if err != nil {
								return nil, err
							}
							off = o4
							if off+8 > len(rest) {
								return nil, fmt.Errorf("world: qapı sahibi kəsılıb")
							}
							ownerID := int64(binary.LittleEndian.Uint64(rest[off : off+8]))
							off += 8
							ownerName, o5, err := readBlobStr(rest, off)
							if err != nil {
								return nil, err
							}
							off = o5
							if world.InBounds(tx, ty) {
								world.Doors[ty*w+tx] = &DoorAttr{
									TargetWorld: target, DoorID: doorID, Password: pass,
									OwnerID: ownerID, OwnerName: ownerName,
								}
							}
						}
						rest = rest[off:]
						if len(rest) != 0 {
							return nil, fmt.Errorf("world: blob-da artıq bayt (%d)", len(rest))
						}
					} else if len(rest) != 0 {
						return nil, fmt.Errorf("world: qapı bölməsi xətalı (%d bayt)", len(rest))
					}
				} else if len(rest) != 0 {
					return nil, fmt.Errorf("world: kilid bölməsi xətalı (%d bayt)", len(rest))
				}
			} else if len(rest) != 0 {
				return nil, fmt.Errorf("world: plant bölməsi xətalı (%d bayt)", len(rest))
			}
		}
		world.RebuildLockGrid()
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
