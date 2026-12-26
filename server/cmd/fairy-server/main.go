package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/migrations"
)

func main() {
	modeFlag := flag.String("mode", "", "run mode: all, api, or worker (overrides FAIRY_MODE)")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.LoadFromEnv(*modeFlag)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Storage initialization: PostgreSQL when FAIRY_DATABASE_URL is configured, otherwise in-memory fallback for quick local smoke runs.
	var (
		st     store.Store
		pgPool *pgxpool.Pool
	)
	if cfg.DatabaseURL != "" {
		pgPool, err = pgxpool.New(ctx, cfg.DatabaseURL)
		if err != nil {
			slog.Error("failed to create postgres pool", "error", err)
			os.Exit(1)
		}
		defer pgPool.Close()

		if err := pgPool.Ping(ctx); err != nil {
			slog.Error("failed to connect to postgres", "error", err)
			os.Exit(1)
		}
		if cfg.AutoMigrate {
			slog.Info("running embedded SQL migrations")
			if err := migrations.Run(ctx, pgPool); err != nil {
				slog.Error("database migration failed", "error", err)
				os.Exit(1)
			}
		}
		st = store.NewPostgresStore(pgPool)
	} else {
		slog.Warn("FAIRY_DATABASE_URL is empty; starting with ephemeral in-memory store")
		st = store.NewMemoryStore()
	}

	// RealtimeBus & StateCache: Redis when FAIRY_REDIS_URL is configured, otherwise zero-dependency in-memory fallback.
	var (
		bus         realtime.RealtimeBus
		cache       realtime.StateCache
		redisClient *redis.Client
	)
	if cfg.RedisURL != "" {
		redisClient, err = realtime.NewRedisClient(cfg.RedisURL)
		if err != nil {
			slog.Error("invalid FAIRY_REDIS_URL", "error", err)
			os.Exit(1)
		}
		defer redisClient.Close()

		if err := redisClient.Ping(ctx).Err(); err != nil {
			slog.Error("failed to connect to redis", "error", err)
			os.Exit(1)
		}
		bus = realtime.NewRedisBus(redisClient)
		cache = realtime.NewRedisStateCache(redisClient)
		slog.Info("realtime bus & state cache initialized with Redis")
	} else {
		bus = realtime.NewMemoryBus()
		cache = realtime.NewMemoryStateCache()
		slog.Info("realtime bus & state cache initialized with in-memory fallback")
	}
	defer bus.Close()
	defer cache.Close()

	application, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{Logger: logger, ShutdownCtx: ctx})
	if err != nil {
		slog.Error("failed to initialize application", "error", err)
		os.Exit(1)
	}
	if err := application.Bootstrap(ctx); err != nil {
		slog.Error("bootstrap initial owner failed", "error", err)
		os.Exit(1)
	}
	if cfg.Mode == config.ModeAll || cfg.Mode == config.ModeWorker {
		if _, err := application.RunStartupRecovery(ctx); err != nil {
			slog.Warn("startup recovery completed with error", "error", err)
		}
	}

	if cfg.Mode == config.ModeWorker {
		slog.Info("fairy-server started in worker mode")
		application.Worker.Run(ctx)
		slog.Info("fairy-server worker shutting down")
		return
	}

	var workerDone chan struct{}
	workerCtx, cancelWorker := context.WithCancel(ctx)
	defer cancelWorker()
	if cfg.Mode == config.ModeAll {
		workerDone = make(chan struct{})
		go func() {
			defer close(workerDone)
			slog.Info("fairy-server background worker started")
			application.Worker.Run(workerCtx)
		}()
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           application.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("fairy-server listening", "addr", cfg.Addr, "mode", cfg.Mode)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutting down fairy-server")
		cancelWorker()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown failed", "error", err)
		}
		if workerDone != nil {
			<-workerDone
		}
	case err := <-errCh:
		cancelWorker()
		if err != nil {
			slog.Error("server exited with error", "error", err)
			os.Exit(1)
		}
	}
}
