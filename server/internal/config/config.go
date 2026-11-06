// Package config 集中读取进程配置。
//
// 🔴 生产凭据（数据库 DSN、对象存储密钥、管理员初始口令等）一律由环境变量
// 或外部密钥管理注入，绝不写入本仓库、快照或日志。
package config

import (
	"log/slog"
	"os"
	"strings"
)

// Config 是 v0.1.0 骨架所需的全部配置。
type Config struct {
	Addr     string
	Version  string
	LogLevel slog.Level
}

// Load 从环境变量读取配置，缺省值适用于本机开发。
func Load() Config {
	return Config{
		Addr:     env("DANGEROUS_ADDR", "127.0.0.1:8081"),
		Version:  env("DANGEROUS_VERSION", "dev"),
		LogLevel: parseLevel(env("DANGEROUS_LOG_LEVEL", "INFO")),
	}
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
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
