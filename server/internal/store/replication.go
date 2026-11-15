// 全网复制的「缺口查询」（v0.34.0 / P5-4）。
//
// 这里只有两个 SELECT，但它们决定了「一台机器挂掉会不会丢资料」：
//
//   - 账号媒体（头像 / 封面）：目录同步只同步了**对象键**，字节还在归属节点。
//     「本机有没有这份字节」的判据是**文件在不在**，不是库里有没有行 ——
//     因为头像的文件名就是键，行与文件是同一件事的两种写法，
//     而真正会坏掉的是文件（磁盘满、被误删、快照没带全）。
//     故意不加 limit：一个社区只有几十到几百个账号，一轮全扫一遍比
//     「按 id 分页」更简单，也不会出现「前 50 个永远修不好，后面的永远轮不到」。
//
//   - 图片字节：`storage_path = ''` 就是「只有元数据、没有字节」。
//     v0.27.0 起这类行只在有人点开时懒拉，源节点挂了就永久 404。
//     v0.34.0 改成后台主动补齐，懒拉保留成最后一道兜底。
package store

import (
	"context"
	"fmt"
)

// RemoteAccountMedia 是一个「归属在别的节点、且设置了媒体」的账号。
//
// 它不承诺本机缺不缺字节 —— 判断那件事要用文件系统，见调用方。
// 把两件事塞进一条 SQL 会让查询变成「NOT EXISTS (子查询 filesystem)」，
// 那是不可能写出来的东西。
type RemoteAccountMedia struct {
	AccountID   int64
	HomeNode    int16
	AvatarKey   string
	CoverKey    string
}

// ListRemoteAccountMedia 列出 home_node != self、未注销、且设过头像或封面的账号。
//
// 不按 id 分页：调用方要把每一条都对着磁盘核一遍，分页只会让「第一页修好、
// 后面的永远轮不到」。数量级是账号数（本项目两位数），一轮全量完全够。
func (s *Store) ListRemoteAccountMedia(ctx context.Context, self int16) ([]RemoteAccountMedia, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, home_node,
		       COALESCE(avatar_object, ''), COALESCE(cover_object, '')
		  FROM accounts
		 WHERE home_node IS NOT NULL
		   AND home_node <> $1
		   AND deleted_at IS NULL
		   AND (avatar_object IS NOT NULL OR cover_object IS NOT NULL)
		 ORDER BY id`, self)
	if err != nil {
		return nil, fmt.Errorf("list remote account media: %w", err)
	}
	defer rows.Close()
	out := make([]RemoteAccountMedia, 0, 16)
	for rows.Next() {
		var m RemoteAccountMedia
		if err := rows.Scan(&m.AccountID, &m.HomeNode, &m.AvatarKey, &m.CoverKey); err != nil {
			return nil, fmt.Errorf("scan remote account media: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListBlobsMissingBytes 列出「只有元数据、没有字节」的图片（按新旧排序）。
//
// 排序按 created_at 升序：先把最老的补齐。老的图片被引用得更多，
// 也更容易因为源节点的 30 天 TTL 先过期 —— 先救快过期的。
//
// 🔴 `fetch_gave_up_at IS NULL` 是 v0.57.0 加的，它不是一个可选的条件：
// 本查询按 created_at 取最老的 N 条（N = replBlobBatch），所以任何一条
// **永远失败**的行都会一直占着队头的一个位置。生产上这件事的形状是：
// 同一批回源失败从 2026-11-11 起每 5 分钟一条、累计 1307 条，没有一条消失过，
// 而排在它们后面的图**一次都没被轮到**。放弃状态就是「让位」。
func (s *Store) ListBlobsMissingBytes(ctx context.Context, self int16, limit int) ([]ImageBlobRow, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT blob_id, owner_id, conversation_key, storage_path, byte_size,
		       width, height, mime, sha256, key_version, expires_at, created_at,
		       purged_at, origin_node, fetched_at, stored_sha256,
		       fetch_attempts, fetch_first_failed_at, fetch_gave_up_at,
		       COALESCE(fetch_last_error, '')
		  FROM image_blobs
		 WHERE storage_path = ''
		   AND origin_node IS NOT NULL
		   AND origin_node <> $1
		   AND purged_at IS NULL
		   AND expires_at > now()
		   AND fetch_gave_up_at IS NULL
		 ORDER BY created_at
		 LIMIT $2`, self, limit)
	if err != nil {
		return nil, fmt.Errorf("list blobs missing bytes: %w", err)
	}
	defer rows.Close()
	out := make([]ImageBlobRow, 0, limit)
	for rows.Next() {
		var b ImageBlobRow
		if err := rows.Scan(&b.BlobID, &b.OwnerID, &b.ConversationKey, &b.StoragePath,
			&b.ByteSize, &b.Width, &b.Height, &b.Mime, &b.SHA256, &b.KeyVersion,
			&b.ExpiresAt, &b.CreatedAt, &b.PurgedAt, &b.OriginNode, &b.FetchedAt,
			&b.StoredSHA256,
			&b.FetchAttempts, &b.FetchFirstFailedAt, &b.FetchGaveUpAt, &b.FetchLastError); err != nil {
			return nil, fmt.Errorf("scan blob missing bytes: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
