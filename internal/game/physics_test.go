package game

import (
	"testing"
)

// flatWorld: floor at ty>=50 is solid.
type flatWorld struct{}

func (flatWorld) SolidAt(tx, ty int) bool { return ty >= 50 }
func (flatWorld) WidthTiles() int         { return 100 }
func (flatWorld) HeightTiles() int        { return 54 }

// TDD §1: server riyazi olaraq yalnız 3 blok/san hərəkət icazə verməlidir.
func TestSpeedLimitIsEnforced(t *testing.T) {
	w := flatWorld{}
	p := &PlayerState{X: 16 * TileSize, Y: 49 * TileSize - PlayerH}
	dt := 1.0 / 30
	for i := 0; i < 300; i++ { // 10 seconds of held input
		p.Step(InputRight, w, dt)
	}
	moved := p.X - 16*TileSize
	// 10 s * 3 tiles/s = 30 tiles; allow a small epsilon for the ramp-up
	if moved > 31*TileSize {
		t.Fatalf("speedhack mümkün oldu: %.1f px (limit %.0f px)", moved, 30*TileSize)
	}
	if moved < 25*TileSize {
		t.Fatalf("hərəkət çox yavaşdır: %.1f px", moved)
	}
}

func TestGravityAndGround(t *testing.T) {
	w := flatWorld{}
	p := &PlayerState{X: 5 * TileSize, Y: 20 * TileSize}
	for i := 0; i < 300; i++ {
		p.Step(0, w, 1.0/30)
	}
	if !p.OnGround {
		t.Fatal("yerdə dayanmalıdır")
	}
	// bərabərliyi yoxla: ayaq AABB-nin altı tile sərhədindədir
	foot := p.Y + PlayerH/2
	if foot > 50*TileSize || foot < 50*TileSize-1 {
		t.Fatalf("yanlış yerləşmə: foot=%f sərhəd=%f", foot, 50*TileSize)
	}
}

func TestJumpHeight(t *testing.T) {
	w := flatWorld{}
	p := &PlayerState{X: 5 * TileSize, Y: 40 * TileSize}
	// yerə düşsün
	for i := 0; i < 60; i++ {
		p.Step(0, w, 1.0/30)
	}
	if !p.OnGround {
		t.Fatal("yerə düşdükdən sonra OnGround=true olmalıdır")
	}
	base := p.Y
	// tullan və qövsü izlə
	minY := p.Y
	for i := 0; i < 200; i++ {
		mask := byte(0)
		if i == 0 {
			mask = InputJump
		}
		p.Step(mask, w, 1.0/30)
		if p.Y < minY {
			minY = p.Y
		}
	}
	height := base - minY
	if height < 60 || height > 100 { // ~2-3 blok
		t.Fatalf("tullanma hündürlüyü yanlışdır: %.1f px (gözlənilən ~87)", height)
	}
	// qövs sonunda yenə yerdə olmalıdır
	if !p.OnGround || p.Y != base {
		t.Fatalf("yerə qayıtmalıdır: base=%f son=%f onGround=%v", base, p.Y, p.OnGround)
	}
}

func TestWallCollision(t *testing.T) {
	// sağda divar: tx>=60 solid
	w := wallWorld{}
	p := &PlayerState{X: 50 * TileSize, Y: 40 * TileSize}
	for i := 0; i < 300; i++ {
		p.Step(InputRight, w, 1.0/30)
	}
	if p.X+PlayerW/2 > 60*TileSize {
		t.Fatalf("divardan keçdi: %f > %f", p.X+PlayerW/2, 60*TileSize)
	}
}

type wallWorld struct{}

func (wallWorld) SolidAt(tx, ty int) bool { return tx >= 60 || ty >= 50 }
func (wallWorld) WidthTiles() int         { return 100 }
func (wallWorld) HeightTiles() int        { return 54 }

func TestWorldBoundsClamp(t *testing.T) {
	w := flatWorld{}
	p := &PlayerState{X: 2, Y: 20 * TileSize}
	for i := 0; i < 300; i++ {
		p.Step(InputLeft, w, 1.0/30)
	}
	if p.X < PlayerW/2 {
		t.Fatalf("dünya kənarından çıxdı: %f", p.X)
	}
}
