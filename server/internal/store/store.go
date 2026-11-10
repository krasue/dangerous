// Package store 封装 PostgreSQL 连接池、健康探测与版本化迁移。
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qclaw/dangerous/internal/config"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// bootstrapSQL 单独在代码里建版本表，迁移文件只关心业务 DDL。
const bootstrapSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);`

// ErrDisabled 表示未配置数据库（合法的无 DB 运行模式）。
var ErrDisabled = errors.New("database disabled")

// Store 持有连接池。nil *Store 的方法均安全，表示无 DB 模式。
type Store struct {
	pool    *pgxpool.Pool
	timeout time.Duration
	// nodeID 是本机节点号。写入「归属节点」这类联邦字段时要用它 ——
	// 在 n1 上新建的动态必须声称自己归属 n1，否则对端会按越权拒收，
	// 而本机自己又会把它当成「n0 的东西」不去声明，两边都静默。
	nodeID int16
	// onOutboxEnqueue 是「有东西进了出站队列」的回调（v0.36.0）。
	//
	// 存在的理由只有一个：**别让消息等下一个 2 秒 tick**。派发器本身是轮询的，
	// 而入队发生在请求线程里 —— 入队完顺手敲一下派发器，延迟就从「最多 2s」
	// 掉到一个网络往返。
	//
	// 放在 store 而不是让每个调用点自己敲：入队点有六处（消息、撤回、好友事件、
	// 群邀请、动态…），漏一处就是「那个人发消息特别慢」，而且谁也查不出来。
	//
	// 约定：必须是非阻塞的（目前实现是一次 buffered channel 的 select/default）。
	// 这里跑在请求线程上，任何阻塞都会被用户感知成「发送变慢」。
	onOutboxEnqueue func()
}

// SetOutboxHook 注册「出站队列有新任务」的唤醒回调。只应在装配阶段调用一次。
func (s *Store) SetOutboxHook(fn func()) {
	if s == nil {
		return
	}
	s.onOutboxEnqueue = fn
}

// Open 在未配置 DSN 时返回 (nil, nil)，让服务以无数据库模式启动。
func Open(ctx context.Context, cfg config.Config) (*Store, error) {
	if !cfg.DatabaseEnabled() {
		return nil, nil
	}
	poolCfg, err := pgxpool.ParseConfig(cfg.DBDSN)
	if err != nil {
		return nil, fmt.Errorf("parse database DSN: %w", err)
	}
	poolCfg.MaxConns = cfg.DBMaxConns
	poolCfg.MinConns = cfg.DBMinConns
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}
	return &Store{pool: pool, timeout: cfg.DBTimeout, nodeID: cfg.NodeID}, nil
}

// Ping 用独立超时探测，避免健康检查被慢查询拖死。
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	c, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.pool.Ping(c)
}

// StateFunc 返回注入 HTTP 层的状态函数；nil 表示未配置数据库。
func (s *Store) StateFunc() func(context.Context) string {
	if s == nil || s.pool == nil {
		return nil
	}
	return func(ctx context.Context) string {
		if err := s.Ping(ctx); err != nil {
			return "down"
		}
		return "up"
	}
}

func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// Migrate 按文件名顺序执行未应用的迁移；DDL 与版本记录在同一事务内提交。
// 只新增向后兼容的迁移，禁止改写已发布版本（见 ROLLBACK.md 数据层约束）。
func (s *Store) Migrate(ctx context.Context) ([]string, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	if _, err := s.pool.Exec(ctx, bootstrapSQL); err != nil {
		return nil, fmt.Errorf("bootstrap schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	applied := make([]string, 0, len(names))
	for _, name := range names {
		var exists bool
		err := s.pool.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)", name,
		).Scan(&exists)
		if err != nil {
			return nil, fmt.Errorf("check migration %s: %w", name, err)
		}
		if exists {
			continue
		}
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		if err := applyOne(ctx, s.pool, name, string(body)); err != nil {
			return nil, err
		}
		applied = append(applied, name)
		slog.Info("migration applied", "version", name)
	}
	return applied, nil
}

func applyOne(ctx context.Context, pool *pgxpool.Pool, name, ddl string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, ddl); err != nil {
		return fmt.Errorf("apply migration %s: %w", name, err)
	}
	// 参数绑定，版本号不拼接进 SQL。
	if _, err := tx.Exec(ctx,
		"INSERT INTO schema_migrations (version) VALUES ($1)", name,
	); err != nil {
		return fmt.Errorf("record migration %s: %w", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %s: %w", name, err)
	}
	return nil
}
