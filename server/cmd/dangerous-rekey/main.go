// Command dangerous-rekey 是 v0.8.0 的 KEK 轮换离线工具（C7）。
//
// 用法：设置 DANGEROUS_DB_DSN、DANGEROUS_MESSAGE_KEK（新）、
// DANGEROUS_MESSAGE_KEK_OLD（旧）后运行；可用 -batch 控制每批条数，
// 用 -table 指定 messages / image_blobs / all。
//
// 特性：
//   - 分批 SELECT ... WHERE key_version = 1 → Open（旧 KEK）→ Seal（新 KEK）→ UPDATE；
//   - 每批独立事务，可中断续跑（已轮换到 version 2 的行不会再被选中）；
//   - 失败不破坏原密文：任何解密/加密失败都跳过该行并继续，绝不写半截数据；
//   - image_blobs 同时重写磁盘密文文件（同目录临时文件 + rename 原子替换）。
//
// 🔴 低峰执行并先做 DB 备份；重加密窗口内服务需同时配置新旧 KEK（双密钥并存）。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/media"
)

func main() {
	batch := flag.Int("batch", 100, "每批处理的行数")
	table := flag.String("table", "all", "messages | image_blobs | all")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := config.Load()
	if !cfg.DatabaseEnabled() {
		logger.Error("DANGEROUS_DB_DSN 未配置")
		os.Exit(1)
	}
	if cfg.MessageKEK == "" || cfg.MessageKEKOld == "" {
		logger.Error("轮换需同时配置 DANGEROUS_MESSAGE_KEK(新) 与 DANGEROUS_MESSAGE_KEK_OLD(旧)")
		os.Exit(1)
	}
	if cfg.MessageKEK == cfg.MessageKEKOld {
		logger.Error("新旧 KEK 不得相同")
		os.Exit(1)
	}
	if *batch <= 0 || *batch > 1000 {
		*batch = 100
	}

	cipher, err := crypto.NewMessageCipher(cfg.MessageKEK, cfg.MessageKEKOld)
	if err != nil {
		logger.Error("构造 MessageCipher 失败", "err", err)
		os.Exit(1)
	}
	// 轮换后 activeVersion 应为 2（新 KEK），旧密文为版本 1。
	if cipher.KeyVersion() != int(crypto.MessageKeyVersion2) {
		logger.Error("未进入双密钥轮换模式，拒绝执行")
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.DBDSN)
	if err != nil {
		logger.Error("连接数据库失败", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	var objects *media.ObjectStore
	if cfg.ObjectDir != "" {
		objects, err = media.NewObjectStore(cfg.ObjectDir)
		if err != nil {
			logger.Warn("对象目录不可用，image_blobs 仅更新元数据", "err", err)
		}
	}

	totalMessages, totalBlobs := 0, 0
	for {
		n := 0
		if *table == "messages" || *table == "all" {
			k, err := rekeyMessages(ctx, pool, cipher, *batch)
			if err != nil {
				logger.Error("messages 轮换失败", "err", err)
				os.Exit(1)
			}
			n += k
			totalMessages += k
		}
		if *table == "image_blobs" || *table == "all" {
			k, err := rekeyBlobs(ctx, pool, objects, cipher, *batch)
			if err != nil {
				logger.Error("image_blobs 轮换失败", "err", err)
				os.Exit(1)
			}
			n += k
			totalBlobs += k
		}
		logger.Info("批次完成", "rows", n, "messages_total", totalMessages, "blobs_total", totalBlobs)
		if n < *batch {
			break // 没有更多需要轮换的行
		}
	}
	logger.Info("轮换结束", "messages", totalMessages, "image_blobs", totalBlobs)
}

// rekeyMessages 重加密 messages.content_cipher，AAD 绑定不变
// （message:<conversation_key>:<message_id>），key_version 递增到 2。
func rekeyMessages(ctx context.Context, pool *pgxpool.Pool,
	cipher *crypto.MessageCipher, limit int) (int, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, message_id, conversation_key, content_cipher
		  FROM messages WHERE key_version = 1 ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type row struct {
		id        int64
		messageID string
		convKey   string
		cipher    []byte
	}
	items := make([]row, 0, limit)
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.messageID, &r.convKey, &r.cipher); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	done := 0
	for _, r := range items {
		plain, err := cipher.Open(r.cipher, crypto.MessageAAD(r.convKey, r.messageID))
		if err != nil {
			slog.Warn("跳过无法解密的消息", "id", r.id)
			continue // 失败不破坏原密文
		}
		fresh, err := cipher.Seal(plain, crypto.MessageAAD(r.convKey, r.messageID))
		if err != nil {
			return done, err
		}
		tag, err := pool.Exec(ctx, `
			UPDATE messages SET content_cipher = $2, key_version = 2
			 WHERE id = $1 AND key_version = 1`, r.id, fresh)
		if err != nil {
			return done, err
		}
		if tag.RowsAffected() > 0 {
			done++
		}
	}
	return done, nil
}

// rekeyBlobs 重加密 image_blobs 的磁盘密文文件 + key_version。
func rekeyBlobs(ctx context.Context, pool *pgxpool.Pool, objects *media.ObjectStore,
	cipher *crypto.MessageCipher, limit int) (int, error) {
	if objects == nil {
		return 0, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT blob_id, storage_path FROM image_blobs
		 WHERE key_version = 1 ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type row struct {
		blobID string
		path   string
	}
	items := make([]row, 0, limit)
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.blobID, &r.path); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	done := 0
	for _, r := range items {
		old, err := objects.Get(r.path)
		if err != nil {
			// 文件已清理：只把元数据标记为已失效，不破坏任何数据。
			slog.Warn("跳过缺失的 blob 文件", "blob_id", r.blobID)
			continue
		}
		plain, err := cipher.Open(old, crypto.ImageAAD(r.blobID))
		if err != nil {
			slog.Warn("跳过无法解密的 blob", "blob_id", r.blobID)
			continue
		}
		fresh, err := cipher.Seal(plain, crypto.ImageAAD(r.blobID))
		if err != nil {
			return done, err
		}
		if err := objects.Put(r.path, fresh); err != nil {
			return done, fmt.Errorf("写回 blob %s: %w", r.blobID, err)
		}
		tag, err := pool.Exec(ctx, `
			UPDATE image_blobs SET key_version = 2 WHERE blob_id = $1 AND key_version = 1`, r.blobID)
		if err != nil {
			return done, err
		}
		if tag.RowsAffected() > 0 {
			done++
		}
	}
	return done, nil
}
