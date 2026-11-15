package store

// `stored_sha256` 的**真库**用例（迁移 0046）。
//
// 🔴 本机（开发机）没有 PostgreSQL，这个文件里的断言**从未被执行过**
//    （未设 DSN 时整组 SKIP）。`go test ./...` 全绿不代表它跑过 ——
//    绿 ≠ 验证过，这句话在 friend_bot_autoaccept_pg_test.go 与
//    fedfriend_pending_pg_test.go 的文件头也写着，三处都不许删。
//
// 跑法（在任意已迁移到 0046 的库上，建议用测试库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestStoredSHA256AgainstPostgres -v
//
// ── 为什么这几条必须真库 ──
// 源码级用例只能证明「INSERT 的列清单里写了 stored_sha256」。证明不了：
//   · 列真的存在（0046 有没有跑）；
//   · 参数占位符 $1..$12 与列顺序真的对得上（多一列少一值是**运行时**报错，
//     不是编译报错 —— 这一类在本仓出过事）；
//   · NULL 真的能写进去（列上若有人补了 NOT NULL，只有真库会红）。
// 而这三件事恰好都是「线上第一张跨节点图片才会发现」的形态。
//
// ── 🔴 不许碰 n0 / n1 的库 ──
// 本文件只在自己的库里造指定 blob_id 的行、跑完按 blob_id 精确删（t.Cleanup）。
// 不做任何 `DELETE FROM image_blobs` 之类的范围删除。

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// openStoreForStoredSHA 打开 DSN 指向的库；未设环境变量时 Skip（不算失败）。
func openStoreForStoredSHA(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("DANGEROUS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 DANGEROUS_TEST_DATABASE_URL（需要已迁移到 0046 的 PostgreSQL），跳 stored_sha256 集成用例")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("连不上真库：%v", err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool, timeout: 5 * time.Second}
}

// cleanBlob 按 blob_id 精确删一行（不做范围删除：别人的数据不是测试数据）。
func cleanBlob(t *testing.T, s *Store, blobID string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(),
			`DELETE FROM image_blobs WHERE blob_id = $1`, blobID)
	})
}

// seqDigest 造一个「可区分」的 32 字节摘要。
func seqDigest(seed byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = seed + byte(i)
	}
	return out
}

// TestStoredSHA256AgainstPostgres 验四件事：
//  1. InsertImageBlob 能把 stored_sha256 写进去并被 GetImageBlob 读出来，
//     且**不会**动到 sha256 列（那一列的语义一个字都不许变）；
//  2. InsertRemoteImageBlob 同理（远端行，storage_path 为空）；
//  3. stored_sha256 传 nil 时写入成功且读回空 —— 等价于「0046 没把这一列
//     写成 NOT NULL」，也等价于「v0.55 之前的存量行形态」；
//  4. MarkBlobFetched 把落盘摘要写回库（老行回源一次就自愈）。
func TestStoredSHA256AgainstPostgres(t *testing.T) {
	s := openStoreForStoredSHA(t)
	ctx := context.Background()

	stored := seqDigest(1)
	original := seqDigest(200)
	owner := int64(1)
	expires := time.Now().UTC().Add(time.Hour)

	// v0.57.0：这个库可能是一个**刚跑完迁移的空库**（`image_blobs.owner_id`
	// 有 `REFERENCES accounts(id)`）。本用例原来直接拿 owner=1 插行，在空库上报
	// 23503 外键失败，而失败信息长得像「代码写错列名」。
	// 这条用例此前从未被执行过（文件头自己写着），所以这个坑一直没露出来。
	ensureBlobTestAccount(t, s, owner, "blob-stored-sha-test")

	// ── 1. 本机行，带 stored_sha256 ──
	localID := "blob_pgtest_local"
	cleanBlob(t, s, localID)
	if err := s.InsertImageBlob(ctx, ImageBlobRow{
		BlobID: localID, OwnerID: &owner, ConversationKey: "d:1:2",
		StoragePath: "images/2026/11/" + localID + ".bin", ByteSize: 123,
		Width: 10, Height: 20, Mime: "image/jpeg",
		SHA256: original, StoredSHA256: stored,
		KeyVersion: 1, ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("InsertImageBlob 失败（0046 跑了吗？）：%v", err)
	}
	got, err := s.GetImageBlob(ctx, localID)
	if err != nil {
		t.Fatalf("GetImageBlob 失败：%v", err)
	}
	if string(got.StoredSHA256) != string(stored) {
		t.Fatalf("stored_sha256 读回来不一致：期望 %x，实际 %x", stored, got.StoredSHA256)
	}
	if string(got.SHA256) != string(original) {
		t.Fatalf("sha256 列被写坏了（它必须保持「原图摘要」的语义）：期望 %x，实际 %x",
			original, got.SHA256)
	}

	// ── 2. 远端行，带 stored_sha256 ──
	remoteID := "blob_pgtest_remote"
	cleanBlob(t, s, remoteID)
	origin := int16(0) // 0 是合法节点号，不是「没有源节点」
	if err := s.InsertRemoteImageBlob(ctx, ImageBlobRow{
		BlobID: remoteID, OwnerID: &owner, ConversationKey: "d:1:2",
		Width: 10, Height: 20, Mime: "image/jpeg", ByteSize: 123,
		SHA256: original, StoredSHA256: stored,
		KeyVersion: 1, ExpiresAt: expires, OriginNode: &origin,
	}); err != nil {
		t.Fatalf("InsertRemoteImageBlob 失败：%v", err)
	}
	got, err = s.GetImageBlob(ctx, remoteID)
	if err != nil {
		t.Fatalf("GetImageBlob（远端行）失败：%v", err)
	}
	if string(got.StoredSHA256) != string(stored) {
		t.Fatalf("远端行的 stored_sha256 读回来不一致：期望 %x，实际 %x", stored, got.StoredSHA256)
	}
	if got.StoragePath != "" {
		t.Fatalf("远端行的 storage_path 必须是空串，实际 %q", got.StoragePath)
	}
	if got.OriginNode == nil || *got.OriginNode != origin {
		t.Fatalf("远端行的 origin_node 应为 %d，实际 %v", origin, got.OriginNode)
	}

	// ── 3. 老行的形态：stored_sha256 = nil ──
	oldID := "blob_pgtest_old"
	cleanBlob(t, s, oldID)
	if err := s.InsertImageBlob(ctx, ImageBlobRow{
		BlobID: oldID, OwnerID: &owner, ConversationKey: "d:1:2",
		StoragePath: "images/2026/11/" + oldID + ".bin", ByteSize: 123,
		Width: 10, Height: 20, Mime: "image/jpeg",
		SHA256: original, StoredSHA256: nil,
		KeyVersion: 1, ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("stored_sha256 传 nil 时写入失败（0046 是不是加了 NOT NULL？）：%v", err)
	}
	got, err = s.GetImageBlob(ctx, oldID)
	if err != nil {
		t.Fatalf("GetImageBlob（老行）失败：%v", err)
	}
	if len(got.StoredSHA256) != 0 {
		t.Fatalf("老行的 stored_sha256 应为 NULL/空，实际 %x", got.StoredSHA256)
	}

	// ── 4. MarkBlobFetched 必须把落盘摘要写回去（老行自愈） ──
	// 用远端行做：它现在 storage_path='' 且 origin_node 非空，正是回源前的形态。
	fetched := seqDigest(77)
	if err := s.MarkBlobFetched(ctx, remoteID, "images/2026/11/"+remoteID+".bin", 456, fetched); err != nil {
		t.Fatalf("MarkBlobFetched 失败：%v", err)
	}
	got, err = s.GetImageBlob(ctx, remoteID)
	if err != nil {
		t.Fatalf("GetImageBlob（回源后）失败：%v", err)
	}
	if string(got.StoredSHA256) != string(fetched) {
		t.Fatalf("MarkBlobFetched 没把落盘摘要写回库：期望 %x，实际 %x", fetched, got.StoredSHA256)
	}
	if got.OriginNode != nil {
		t.Fatalf("回源成功后 origin_node 必须置 NULL，实际 %v", *got.OriginNode)
	}
	if got.StoragePath == "" {
		t.Fatalf("回源成功后 storage_path 必须写上")
	}
	if got.FetchedAt == nil {
		t.Fatalf("回源成功后 fetched_at 必须有值")
	}
}

// TestListBlobsMissingBytesCarriesStoredSHA 复制循环（replicateBlobBytes）
// 用的是 ListBlobsMissingBytes，它的 SELECT 也必须带上 stored_sha256 ——
// 漏了的话这一列永远是 nil，回源永远走退化路径，看起来「修了但没生效」。
func TestListBlobsMissingBytesCarriesStoredSHA(t *testing.T) {
	s := openStoreForStoredSHA(t)
	ctx := context.Background()

	blobID := "blob_pgtest_missing"
	cleanBlob(t, s, blobID)
	owner := int64(1)
	origin := int16(0)
	stored := seqDigest(9)
	// 同 TestStoredSHA256AgainstPostgres：空库上 owner=1 会撞外键（v0.57.0）。
	ensureBlobTestAccount(t, s, owner, "blob-stored-sha-test")
	if err := s.InsertRemoteImageBlob(ctx, ImageBlobRow{
		BlobID: blobID, OwnerID: &owner, ConversationKey: "d:1:2",
		Width: 10, Height: 20, Mime: "image/jpeg", ByteSize: 123,
		SHA256: seqDigest(200), StoredSHA256: stored,
		KeyVersion: 1, ExpiresAt: time.Now().UTC().Add(time.Hour), OriginNode: &origin,
	}); err != nil {
		t.Fatalf("InsertRemoteImageBlob 失败：%v", err)
	}

	// self=1：远端行的 origin_node=0 ≠ 1，所以它应当出现在「待补字节」列表里。
	list, err := s.ListBlobsMissingBytes(ctx, 1, 200)
	if err != nil {
		t.Fatalf("ListBlobsMissingBytes 失败：%v", err)
	}
	var found *ImageBlobRow
	for i := range list {
		if list[i].BlobID == blobID {
			found = &list[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("待补字节列表里找不到刚插入的 %s（limit=200 应当覆盖它）", blobID)
	}
	if string(found.StoredSHA256) != string(stored) {
		t.Fatalf("ListBlobsMissingBytes 没把 stored_sha256 带出来：期望 %x，实际 %x ——"+
			"漏了它复制循环会永远走退化路径", stored, found.StoredSHA256)
	}
}
