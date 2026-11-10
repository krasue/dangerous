package store

import (
	"context"
	"fmt"
	"time"

	"github.com/qclaw/dangerous/internal/media"
)

// 本文件只提供清理任务所需的表访问（file_delete_queue / image_blobs 基础设施）。
// T02/T03 会在此文件追加 avatars / image_blobs 的业务 CRUD，接口与表名保持不变。
// 时间比较一律用参数化的 now()，不依赖数据库时钟，便于测试与多时区部署。

// ExpiredBlobs 返回 expires_at < now 且 purged_at IS NULL 的图片 blob，最多 limit 条。
//
// v0.27.0：多了一条「storage_path 非空」的条件。跨节点图片在**没被查看过之前**
// 只有元数据、没有本地文件（见 0029_blob_origin.sql），此时 storage_path 是空串。
// 把它们放进删除队列的后果是拿空路径去删文件 —— 轻则报错刷日志，
// 重则删到对象根目录。这些行过期后没有东西可清理（本来就没下过），
// 由后续的批量 GC 直接标 purged 即可。
func (s *Store) ExpiredBlobs(ctx context.Context, now time.Time, limit int) ([]media.ExpiredBlob, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1
	}
	rows, err := s.pool.Query(ctx, `
		SELECT blob_id, storage_path
		  FROM image_blobs
		 WHERE purged_at IS NULL AND expires_at < $1
		   AND storage_path <> ''
		 ORDER BY expires_at ASC
		 LIMIT $2`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("query expired image blobs: %w", err)
	}
	defer rows.Close()

	out := make([]media.ExpiredBlob, 0)
	for rows.Next() {
		var b media.ExpiredBlob
		if err := rows.Scan(&b.BlobID, &b.Path); err != nil {
			return nil, fmt.Errorf("scan expired blob: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// MarkPurged 标记 blob 文件已物理清理。
func (s *Store) MarkPurged(ctx context.Context, blobID string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE image_blobs SET purged_at = now() WHERE blob_id = $1 AND purged_at IS NULL`, blobID)
	if err != nil {
		return fmt.Errorf("mark blob purged: %w", err)
	}
	return nil
}

// EnqueueFailure 幂等登记删除失败：按 path 主键 upsert，累加 attempts 并刷新 last_error。
func (s *Store) EnqueueFailure(ctx context.Context, path, lastError string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO file_delete_queue (path, attempts, last_error)
		VALUES ($1, 1, $2)
		ON CONFLICT (path) DO UPDATE
		   SET attempts = LEAST(file_delete_queue.attempts + 1, 32767),
		       last_error = EXCLUDED.last_error`, path, lastError)
	if err != nil {
		return fmt.Errorf("enqueue delete failure: %w", err)
	}
	return nil
}

// PendingFailures 返回待重试任务，最多 limit 条。
func (s *Store) PendingFailures(ctx context.Context, limit int) ([]media.DeleteTask, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1
	}
	rows, err := s.pool.Query(ctx, `
		SELECT path, attempts FROM file_delete_queue
		 ORDER BY created_at ASC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("query delete queue: %w", err)
	}
	defer rows.Close()

	out := make([]media.DeleteTask, 0)
	for rows.Next() {
		var t media.DeleteTask
		if err := rows.Scan(&t.Path, &t.Attempts); err != nil {
			return nil, fmt.Errorf("scan delete task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CompleteFailure 删除成功后从重试队列出队。
func (s *Store) CompleteFailure(ctx context.Context, path string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM file_delete_queue WHERE path = $1`, path)
	if err != nil {
		return fmt.Errorf("complete delete failure: %w", err)
	}
	return nil
}

// 编译期断言：*Store 必须满足 media.CleanerStore，防止 T02 改签名后静默失配。
var _ media.CleanerStore = (*Store)(nil)
