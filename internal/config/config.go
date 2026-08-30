// Package config loads server configuration from environment variables
// with safe defaults, so a bare `gameserver` binary boots in dev mode.
package config

import (
	"crypto/rand"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration of the gameserver node.
type Config struct {
	Host string // HTTP + WS bind host
	Port int    // HTTP + WS TCP port; UDP game listener uses the same number

	// Persistence. Empty values select the built-in dev fallbacks
	// (file-backed JSON store + in-memory presence), which makes local
	// testing possible without any external service.
	DatabaseURL string // postgres://...  (PostgreSQL, production)
	RedisAddr   string // host:port      (Redis, presence/cache layer)
	RedisDB     int
	DataDir     string // dev-fallback storage directory

	ItemsFile string // item DB JSON (TDD Part 3 §1); boş = standart baza

	WorldName string // the single world used during Part 1

	// Simulation
	SimRate       int           // world simulation Hz (server authoritative)
	SnapshotEvery int           // send snapshot every N sim ticks
	SaveInterval  time.Duration // async world save interval
	UnloadAfter   time.Duration // unload empty world after

	// Security
	JWTSecret       string        // HS256 signing key; generated when empty
	JWTTTL          time.Duration // token lifetime
	AdminToken      string        // X-Admin-Token for /admin/*; generated when empty
	Argon2Time      uint32
	Argon2MemoryMB  uint32
	Argon2Threads   uint8
	MaxSessions     int
	RateLimitRate   float64 // packets/sec sustained per session
	RateLimitBurst  float64 // bucket capacity per session
	LoginRate       float64 // login attempts/sec sustained per username
	LoginBurst      float64
	UDPAllowLogin   bool // allow password logins over plain UDP (demo)
	MaxLoginWorkers int

	// --- Part 5 (TDD §1, §2, §5) ---
	ClientHash    string        // gözlənilən klient SHA-256; "auto" = client.js hash-i; boş = deaktiv
	IPMaxSessions int           // eyni IP-dən maksimum paralel hesab (multi-boxing limiti)
	IPActionPPS   float64       // ACTION paket/ saniyə limiti (INPUT/PING istisna)
	IPBanDuration time.Duration // limiti pozan IP-nin blok müddəti

	// Observability
	LogPackets bool
}

// FromEnv builds the configuration from the process environment.
func FromEnv() (*Config, error) {
	c := &Config{
		Host:            env("HOST", "0.0.0.0"),
		Port:            envInt("PORT", 8080),
		DatabaseURL:     env("DATABASE_URL", ""),
		RedisAddr:       env("REDIS_ADDR", ""),
		RedisDB:         envInt("REDIS_DB", 0),
		DataDir:         env("DATA_DIR", "./data"),
		ItemsFile:       env("ITEMS_FILE", "config/items.json"),
		ClientHash:      env("CLIENT_HASH", ""),
		IPMaxSessions:   envInt("IP_MAX_SESSIONS", 3),
		IPActionPPS:     envFloat("IP_ACTION_PPS", 30),
		IPBanDuration:   envDur("IP_BAN_DURATION", time.Hour),
		WorldName:       env("WORLD_NAME", "start"),
		SimRate:         envInt("SIM_RATE", 30),
		SnapshotEvery:   envInt("SNAPSHOT_EVERY", 1),
		SaveInterval:    envDur("SAVE_INTERVAL", 10*time.Minute),
		UnloadAfter:     envDur("UNLOAD_AFTER", 90*time.Second),
		JWTSecret:       env("JWT_SECRET", ""),
		JWTTTL:          envDur("JWT_TTL", 12*time.Hour),
		AdminToken:      env("ADMIN_TOKEN", ""),
		Argon2Time:      uint32(envInt("ARGON2_TIME", 2)),
		Argon2MemoryMB:  uint32(envInt("ARGON2_MEMORY_MB", 64)),
		Argon2Threads:   uint8(envInt("ARGON2_THREADS", 2)),
		MaxSessions:     envInt("MAX_SESSIONS", 1000),
		RateLimitRate:   envFloat("RATE_LIMIT_RATE", 90),
		RateLimitBurst:  envFloat("RATE_LIMIT_BURST", 180),
		LoginRate:       envFloat("LOGIN_RATE", 0.03),
		LoginBurst:      envFloat("LOGIN_BURST", 5),
		UDPAllowLogin:   envBool("UDP_ALLOW_LOGIN", true),
		MaxLoginWorkers: envInt("MAX_LOGIN_WORKERS", 4),
		LogPackets:      envBool("LOG_PACKETS", false),
	}
	if c.SimRate < 10 || c.SimRate > 120 {
		return nil, fmt.Errorf("SIM_RATE must be between 10 and 120, got %d", c.SimRate)
	}
	if c.SnapshotEvery < 1 || c.SnapshotEvery > c.SimRate {
		return nil, fmt.Errorf("SNAPSHOT_EVERY must be between 1 and SIM_RATE")
	}
	if c.JWTSecret == "" {
		c.JWTSecret = randomHex(32)
	}
	if c.AdminToken == "" {
		c.AdminToken = randomHex(16)
	}
	return c, nil
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envFloat(k string, def float64) float64 {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return def
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// extremely unlikely; fall back to time-based
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	const hexdigits = "0123456789abcdef"
	out := make([]byte, 0, n*2)
	for _, c := range b {
		out = append(out, hexdigits[c>>4], hexdigits[c&0xf])
	}
	return string(out)
}
