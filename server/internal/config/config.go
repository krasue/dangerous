// Package config 集中读取进程配置。
//
// 🔴 生产凭据（数据库 DSN、对象存储密钥、管理员初始口令等）一律由环境变量
// 或外部密钥管理注入，绝不写入本仓库、快照或日志。
package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是后端进程当前所需的全部配置。
type Config struct {
	Addr       string
	Version    string
	LogLevel   slog.Level
	DBDSN      string
	DBMaxConns int32
	DBMinConns int32
	DBTimeout  time.Duration

	// 手机号加密 master KEK（32 字节 hex）。未配置时注册/审批的手机号功能不可用。
	PhoneKEK string
	// 初始管理员账号（D21：部署时注入，首登强制改密）。仅在 DB 无管理员时 seed 一次。
	AdminUsername string
	AdminPassword string
	// 会话有效期。
	SessionTTL time.Duration
}

// Load 从环境变量读取配置，缺省值适用于本机开发。
func Load() Config {
	maxConns := int32(envInt("DANGEROUS_DB_MAX_CONNS", 4, 1, 40))
	minConns := int32(envInt("DANGEROUS_DB_MIN_CONNS", 0, 0, 40))
	if minConns > maxConns {
		minConns = maxConns
	}
	return Config{
		Addr:       env("DANGEROUS_ADDR", "127.0.0.1:8081"),
		Version:    env("DANGEROUS_VERSION", "dev"),
		LogLevel:   parseLevel(env("DANGEROUS_LOG_LEVEL", "INFO")),
		DBDSN:      env("DANGEROUS_DB_DSN", ""),
		DBMaxConns: maxConns,
		DBMinConns: minConns,
		DBTimeout:  time.Duration(envInt("DANGEROUS_DB_TIMEOUT_MS", 1500, 100, 30000)) * time.Millisecond,

		PhoneKEK:      env("DANGEROUS_PHONE_KEK", ""),
		AdminUsername: env("DANGEROUS_ADMIN_USERNAME", ""),
		AdminPassword: env("DANGEROUS_ADMIN_PASSWORD", ""),
		SessionTTL:    time.Duration(envInt("DANGEROUS_SESSION_TTL_HOURS", 8760, 1, 8760)) * time.Hour,
	}
}

// DatabaseEnabled 区分「未配置数据库」与「配置了但连不上」。
func (c Config) DatabaseEnabled() bool { return c.DBDSN != "" }

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// envInt 越界或非法一律回退，避免无效配置把进程带进不可预期状态。
func envInt(key string, fallback, min, max int) int {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return fallback
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return fallback
	}
	return n
}

func parseLevel(s string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
