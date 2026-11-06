// Command dangerous-server 是「危险」项目的后端进程入口。
//
// v0.2.0：接入 PostgreSQL（pgxpool）、启动时执行版本化迁移、提供存活/就绪双探针。
// 未配置 DANGEROUS_DB_DSN 时以无数据库模式启动，便于在没有 PG 的机器上先跑通链路。
// 所有配置通过环境变量注入，仓库内不保存任何凭据。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/httpapi"
	"github.com/qclaw/dangerous/internal/store"
)

func main() {
	cfg := config.Load()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	openCtx, cancelOpen := context.WithTimeout(ctx, 10*time.Second)
	db, err := store.Open(openCtx, cfg)
	cancelOpen()
	if err != nil {
		slog.Error("database setup failed", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	if db != nil {
		migrateCtx, cancelMigrate := context.WithTimeout(ctx, 30*time.Second)
		applied, err := db.Migrate(migrateCtx)
		cancelMigrate()
		if err != nil {
			slog.Error("migration failed", "err", err)
			os.Exit(1)
		}
		slog.Info("database ready", "migrations_applied", len(applied))
	} else {
		slog.Warn("DANGEROUS_DB_DSN not set, running without database")
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           httpapi.NewRouter(cfg.Version, db.StateFunc()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("dangerous-server listening",
			"addr", cfg.Addr,
			"version", cfg.Version,
			"database", cfg.DatabaseEnabled(),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	case err := <-errCh:
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "err", err)
		os.Exit(1)
	}
	slog.Info("stopped")
}
