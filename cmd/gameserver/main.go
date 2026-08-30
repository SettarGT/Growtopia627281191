// Command gameserver is the Part 1 MMO backbone: server-authoritative
// simulation, UDP + WebSocket binary protocol, PostgreSQL/Redis persistence
// and an embedded web test client.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/settargt/gtcore/internal/config"
	"github.com/settargt/gtcore/internal/server"
	"github.com/settargt/gtcore/internal/store"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		os.Exit(1)
	}

	// logging: JSON to stdout + ring buffer for the /status dashboard
	base := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: levelFromEnv(),
	})
	ring := server.NewLogRing(base, 300)
	log := slog.New(ring)

	// ---- persistence: PostgreSQL when configured, dev file store otherwise
	var (
		users    store.Users
		bans     store.HWIDBans
		worlds   store.Worlds
		presence store.Presence
		invs     store.Inventory
		pgCloser func()
	)
	if cfg.DatabaseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		pg, err := store.NewPGStore(ctx, cfg.DatabaseURL)
		cancel()
		if err != nil {
			log.Error("postgres init failed, falling back to dev file store", "err", err)
		} else {
			users, bans, worlds, invs = pg, pg, pg, pg
			pgCloser = pg.Close
			log.Info("postgres connected", "schema", "auto-migrated (incl. inventory)")
		}
	}
	if users == nil {
		fs, err := store.NewFileStore(cfg.DataDir)
		if err != nil {
			log.Error("dev file store init failed", "err", err)
			os.Exit(1)
		}
		users, bans, worlds, invs = fs, fs, fs, fs
		log.Warn("dev mode: using file-backed store (no DATABASE_URL set)",
			"dir", cfg.DataDir)
	}

	// ---- presence: Redis when configured, in-memory otherwise
	if cfg.RedisAddr != "" {
		mr := store.NewMiniRedis(cfg.RedisAddr)
		if _, err := mr.Do(context.Background(), "PING"); err != nil {
			log.Error("redis unreachable, falling back to in-memory presence", "err", err, "addr", cfg.RedisAddr)
			presence = store.NewMemPresence()
		} else {
			presence = store.NewRedisPresence(mr)
			log.Info("redis connected", "addr", cfg.RedisAddr)
		}
	} else {
		presence = store.NewMemPresence()
		log.Warn("dev mode: in-memory presence (no REDIS_ADDR set)")
	}

	srv := server.New(cfg, log, ring, users, bans, worlds, presence, invs)
	if err := srv.Start(); err != nil {
		log.Error("server start failed", "err", err)
		os.Exit(1)
	}

	fmt.Println("================================================================")
	fmt.Println("  PART 1 TEST MUHITI - Server-Authoritative MMO Backbone")
	fmt.Println("----------------------------------------------------------------")
	fmt.Printf("  Web klient (browser):   http://<host>:%d/\n", cfg.Port)
	fmt.Printf("  Status panel:           http://<host>:%d/status\n", cfg.Port)
	fmt.Printf("  UDP oyun protokolu:     udp://<host>:%d\n", cfg.Port)
	fmt.Printf("  Storage:                %s\n", srv.StorageMode())
	fmt.Printf("  Admin token:            %s\n", cfg.AdminToken)
	if cfg.JWTSecret != "" {
		fmt.Println("  JWT:                    HS256, " + cfg.JWTTTL.String() + " TTL")
	}
	fmt.Println("  Sifreler:               Argon2id (salted, PHC format)")
	fmt.Println("================================================================")

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Info("shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	if pgCloser != nil {
		pgCloser()
	}
}

func levelFromEnv() slog.Level {
	switch os.Getenv("LOG_LEVEL") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
