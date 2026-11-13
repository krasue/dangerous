package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// 发版播报的留痕（v0.44.0，迁移 0038）。
//
// 只有两个操作：抢占（claim）与回填条数。刻意不提供「查有没有播过」的读接口 ——
// 那会让调用方写出「先查再插」的判重逻辑，而那种判据在并发下必然漏。
// 判重的唯一正确入口是 ClaimVersionAnnouncement 的返回值。

// ClaimVersionAnnouncement 尝试抢占「这个版本由我播报」的权利。
//
// 返回 true  = 本进程抢到了（表里原本没有这一版），应当立刻去播报；
// 返回 false = 这一版已经播报过（可能由另一个进程 / 上一次启动），**静默跳过**。
//
// 🔴 判重与抢占必须在同一条语句里，且必须是 INSERT ... ON CONFLICT DO NOTHING：
//   - 先 SELECT 再 INSERT：两个进程并发时都读到「没有」，于是两边各播一次，
//     用户锁屏上出现两条一模一样的通知；
//   - ON CONFLICT DO UPDATE + RETURNING：两个进程都会拿到返回行，
//     语义变成「谁都以为自己抢到了」，同样重复播报。
//
// 只有 DO NOTHING 会让冲突那一侧**返回零行**，从而把「谁抢到」变成一个
// 单点原子的事实。真实 PG 上的回归用例见 version_announcement_test.go。
func (s *Store) ClaimVersionAnnouncement(ctx context.Context, version string) (bool, error) {
	if s == nil || s.pool == nil {
		return false, fmt.Errorf("database not configured")
	}
	var got string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO version_announcements (version)
		VALUES ($1)
		ON CONFLICT (version) DO NOTHING
		RETURNING version`, version).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		// 零行 = 冲突了，别人已经占位。这不是错误。
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim version announcement: %w", err)
	}
	return true, nil
}

// RecordAnnouncementRecipients 回填这一次播报实际发出去的条数。
//
// 只在抢到播报权之后调用（手动重推也会覆盖成那次的值）。
// 失败只影响事后核对，不影响播报本身，因此调用方记日志即可、不该上抛成业务错误。
func (s *Store) RecordAnnouncementRecipients(ctx context.Context, version string, recipients int) error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("database not configured")
	}
	if recipients < 0 {
		recipients = 0
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE version_announcements SET recipients = $2 WHERE version = $1`,
		version, recipients)
	if err != nil {
		return fmt.Errorf("record version announcement recipients: %w", err)
	}
	return nil
}
