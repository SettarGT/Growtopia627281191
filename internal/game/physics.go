package game

import "github.com/settargt/gtcore/internal/protocol"

// Input intent bits (aliases of the protocol constants).
const (
	InputLeft  = protocol.InputLeft
	InputRight = protocol.InputRight
	InputJump  = protocol.InputJump
	InputDown  = protocol.InputDown
)

// Physics is simulated ONLY on the server (server-authoritative rule).
// The client runs the exact same deterministic step function locally for
// prediction purposes, but its result is always overwritten by the server
// snapshot — the client can never claim a position, only an input intent.
//
// The step function is intentionally written with plain float64 arithmetic
// in a fixed order so that Go and the JavaScript test client produce
// bit-compatible results.

const (
	TileSize = 32.0

	PlayerW = 20.0
	PlayerH = 28.0

	// WalkSpeed is 3 tiles/second — the TDD's hard limit: even if a hacker
	// accelerates their client to 10 blocks/s, the server simulation simply
	// never moves a player faster than this.
	WalkSpeed = 3.0 * TileSize

	Accel        = 640.0  // px/s^2 toward the walk target
	Friction     = 720.0  // px/s^2 toward zero when no direction is held
	Gravity      = 1800.0 // px/s^2
	JumpVelocity = -540.0 // px/s  (~2.6 tiles high)
	MaxFallSpeed = 900.0  // px/s
)

// CollisionWorld is the tile-grid view physics needs.
type CollisionWorld interface {
	SolidAt(tx, ty int) bool
	WidthTiles() int
	HeightTiles() int
}

// PlayerState is the full authoritative state of one player body.
type PlayerState struct {
	X, Y        float64 // center of the AABB
	VX, VY      float64
	OnGround    bool
	FacingRight bool
}

// Step advances the body by dt using only the input *intent* mask.
// dt must be fixed (1/SimRate) for determinism.
func (p *PlayerState) Step(mask byte, w CollisionWorld, dt float64) {
	const halfW = PlayerW / 2
	const halfH = PlayerH / 2

	// --- horizontal intent -> velocity ---
	dir := 0
	if mask&InputLeft != 0 {
		dir -= 1
	}
	if mask&InputRight != 0 {
		dir += 1
	}
	if dir > 0 {
		p.FacingRight = true
	} else if dir < 0 {
		p.FacingRight = false
	}

	if dir != 0 {
		target := float64(dir) * WalkSpeed
		if p.VX < target {
			p.VX = p.VX + Accel*dt
			if p.VX > target {
				p.VX = target
			}
		} else if p.VX > target {
			p.VX = p.VX - Accel*dt
			if p.VX < target {
				p.VX = target
			}
		}
	} else {
		if p.VX > 0 {
			p.VX = p.VX - Friction*dt
			if p.VX < 0 {
				p.VX = 0
			}
		} else if p.VX < 0 {
			p.VX = p.VX + Friction*dt
			if p.VX > 0 {
				p.VX = 0
			}
		}
	}

	// --- jump ---
	if mask&InputJump != 0 && p.OnGround {
		p.VY = JumpVelocity
		p.OnGround = false
	}

	// --- gravity ---
	p.VY = p.VY + Gravity*dt
	if p.VY > MaxFallSpeed {
		p.VY = MaxFallSpeed
	}

	// --- move X, then resolve ---
	dx := p.VX * dt
	p.X = p.X + dx
	if rectSolid(w, p.X, p.Y, halfW, halfH) {
		if dx > 0 {
			p.X = floorDiv(p.X+halfW, TileSize)*TileSize - halfW - 0.01
		} else if dx < 0 {
			p.X = (floorDiv(p.X-halfW, TileSize)+1)*TileSize + halfW + 0.01
		}
		// if still stuck (spawned inside a wall), revert
		if rectSolid(w, p.X, p.Y, halfW, halfH) {
			p.X = p.X - dx
		}
		p.VX = 0
	}

	// world horizontal bounds
	maxX := float64(w.WidthTiles())*TileSize - halfW - 0.01
	minX := halfW + 0.01
	if p.X < minX {
		p.X = minX
		p.VX = 0
	}
	if p.X > maxX {
		p.X = maxX
		p.VX = 0
	}

	// --- move Y, then resolve ---
	dy := p.VY * dt
	p.Y = p.Y + dy
	p.OnGround = false
	if rectSolid(w, p.X, p.Y, halfW, halfH) {
		if dy > 0 {
			p.Y = floorDiv(p.Y+halfH, TileSize)*TileSize - halfH - 0.01
			p.OnGround = true
		} else if dy < 0 {
			p.Y = (floorDiv(p.Y-halfH, TileSize)+1)*TileSize + halfH + 0.01
		}
		if rectSolid(w, p.X, p.Y, halfW, halfH) {
			p.Y = p.Y - dy
		}
		p.VY = 0
	}

	// vertical world bounds (the map is closed with bedrock, this is a guard)
	minY := halfH + 0.01
	if p.Y < minY {
		p.Y = minY
		p.VY = 0
	}
}

// Moving reports whether the body is horizontally moving (for anim state).
func (p *PlayerState) Moving() bool { return p.VX > 1 || p.VX < -1 }

// rectSolid reports whether the AABB centered at (x,y) overlaps any solid tile.
func rectSolid(w CollisionWorld, x, y, halfW, halfH float64) bool {
	tx0 := int((x - halfW) / TileSize)
	tx1 := int((x + halfW) / TileSize)
	ty0 := int((y - halfH) / TileSize)
	ty1 := int((y + halfH) / TileSize)
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			if w.SolidAt(tx, ty) {
				return true
			}
		}
	}
	return false
}

// floorDiv is math.Floor which both Go and JS agree on for positive/negative
// coordinates (JS Math.floor behaves the same for finite values).
func floorDiv(v, tile float64) float64 {
	f := v / tile
	i := float64(int64(f))
	if f < 0 && f != i {
		i--
	}
	return i
}
