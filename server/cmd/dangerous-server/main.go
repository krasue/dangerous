// Command dangerous-server 是「危险」项目的后端进程入口。
//
// v0.3.0：在探针之上接入认证与审批闭环 —— 注册（Argon2id + 手机号 AES-GCM +
// 用户名归一化/敏感词 reject）、登录（会话 token）、管理员审批（admin_audit 留痕）。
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
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/httpapi"
	"github.com/qclaw/dangerous/internal/normalize"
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

	// 手机号 KEK（可选）。未配置时注册/审批中的手机号功能返回 503。
	var phone *crypto.PhoneCipher
	if cfg.PhoneKEK != "" {
		phone, err = crypto.NewPhoneCipher(cfg.PhoneKEK)
		if err != nil {
			slog.Error("invalid DANGEROUS_PHONE_KEK", "err", err)
			os.Exit(1)
		}
	}

	// 初始管理员 seed（D21：环境变量注入，首登强制改密）。
	if db != nil && cfg.AdminUsername != "" && cfg.AdminPassword != "" {
		if err := seedAdmin(ctx, db, phone, cfg.AdminUsername, cfg.AdminPassword); err != nil {
			slog.Error("seed admin failed", "err", err)
			os.Exit(1)
		}
	}

	app := &httpapi.App{
		Version:    cfg.Version,
		Store:      db,
		Phone:      phone,
		SessionTTL: cfg.SessionTTL,
		DBState:    db.StateFunc(),
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           httpapi.NewRouter(app),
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

// seedAdmin 在尚无管理员时创建一个 active + is_admin + 首登改密 的账号。
// 管理员 seed 不经过注册校验，手机号用占位值加密（正式账号可后续补录）。
func seedAdmin(ctx context.Context, db *store.Store, phone *crypto.PhoneCipher, username, password string) error {
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return err
	}
	var phoneCipher, phoneHash []byte
	if phone != nil {
		const placeholderPhone = "00000000000"
		phoneCipher, err = phone.Encrypt(placeholderPhone)
		if err != nil {
			return err
		}
		phoneHash = phone.LookupHash(placeholderPhone)
	}

	created, err := db.SeedAdmin(ctx, store.CreateAccountParams{
		Username:           username,
		UsernameNorm:       normalize.Username(username),
		PasswordHash:       hash,
		PhoneCipher:        phoneCipher,
		PhoneHash:          phoneHash,
		Status:             "active",
		Role:               "admin",
		MustChangePassword: true,
	})
	if err != nil {
		return err
	}
	if created {
		slog.Info("seeded initial admin", "username", username)
	}
	return nil
}
