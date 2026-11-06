package config

import (
	"log/slog"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"DANGEROUS_ADDR", "DANGEROUS_VERSION", "DANGEROUS_LOG_LEVEL",
		"DANGEROUS_DB_DSN", "DANGEROUS_DB_MAX_CONNS", "DANGEROUS_DB_MIN_CONNS",
		"DANGEROUS_DB_TIMEOUT_MS",
	} {
		t.Setenv(k, "")
	}
}

func TestDefaults(t *testing.T) {
	clearEnv(t)
	c := Load()
	if c.Addr != "127.0.0.1:8081" || c.Version != "dev" || c.LogLevel != slog.LevelInfo {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.DatabaseEnabled() {
		t.Fatal("database should be disabled by default")
	}
	if c.DBMaxConns != 4 || c.DBMinConns != 0 || c.DBTimeout != 1500*time.Millisecond {
		t.Fatalf("unexpected db defaults: %+v", c)
	}
}

func TestInvalidNumbersFallBackAndClamp(t *testing.T) {
	clearEnv(t)
	t.Setenv("DANGEROUS_DB_MAX_CONNS", "999")
	t.Setenv("DANGEROUS_DB_MIN_CONNS", "40")
	t.Setenv("DANGEROUS_DB_TIMEOUT_MS", "not-a-number")
	c := Load()
	if c.DBMaxConns != 4 {
		t.Fatalf("out-of-range max conns should fall back, got %d", c.DBMaxConns)
	}
	if c.DBMinConns != 4 {
		t.Fatalf("min conns should clamp to max, got %d", c.DBMinConns)
	}
	if c.DBTimeout != 1500*time.Millisecond {
		t.Fatalf("invalid timeout should fall back, got %v", c.DBTimeout)
	}
}

func TestDatabaseEnabledAndLevels(t *testing.T) {
	clearEnv(t)
	t.Setenv("DANGEROUS_DB_DSN", "postgres://u:p@127.0.0.1:5432/dangerous?sslmode=disable")
	t.Setenv("DANGEROUS_LOG_LEVEL", "warn")
	t.Setenv("DANGEROUS_DB_MAX_CONNS", "8")
	t.Setenv("DANGEROUS_DB_MIN_CONNS", "2")
	c := Load()
	if !c.DatabaseEnabled() || c.LogLevel != slog.LevelWarn {
		t.Fatalf("unexpected config: %+v", c)
	}
	if c.DBMaxConns != 8 || c.DBMinConns != 2 {
		t.Fatalf("unexpected pool sizes: %+v", c)
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"DEBUG": slog.LevelDebug, "warn": slog.LevelWarn,
		"WARNING": slog.LevelWarn, "ERROR": slog.LevelError, "anything": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := parseLevel(in); got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}
