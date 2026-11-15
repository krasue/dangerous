package store

// 0047 四列回源记账的**真库**用例。
//
// 🔴 本机默认没有 PostgreSQL，未设 DSN 时整组 SKIP —— `go test ./...` 全绿
//    不代表它跑过。绿 ≠ 验证过（stored_sha256_pg_test.go 的文件头也写着这句，
//    两处都不许删）。
//
// 跑法（任意已迁移到 0047 的库，建议一次性容器，别用 n0 / n1 的库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pw@127.0.0.1:55440/dtest?sslmode=disable' \
//	  go test ./internal/store/ -run TestBlobFetchAccountingAgainstPostgres -v
//
// ── 为什么这四条必须真库 ──
// 纯 Go 用例只能证明「decision 两条阈值算得对」。证明不了：
//   · 四列真的存在（0047 有没有跑）、类型对不对；
//   · `fetch_attempts = fetch_attempts + 1` 在 NULL 上会不会整条 UPDATE 变 NULL；
//   · `left($2, 300)` 是按**字符**还是按字节截（按字节会把中文截成半个字符）；
//   · 候选谓词真的排除了 gave-up 的行（**这一条是整件事的意义所在**：
//     排除不掉，队头就继续被坏消息堵死，而日志里看不出任何异常）。
//
// 不做任何范围删除：只按 blob_id / 测试账号 id 精确删（t.Cleanup）。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// accountingTestOwner 是夹具账号的 id。用一个远离真实数据的小号：
// 这条外键失败只会说 23503，不会告诉你在哪儿写错了。
const accountingTestOwner int64 = 90001

// requireBlobFetchColumns 断言 0047 跑过了。
//
// 单独查一次而不是等 UPDATE 报 42703：那条错是英文的
// `column "fetch_attempts" … does not exist`，排错的人第一反应会是
// 「代码写错列名」，而真因是「这个库停在 0046」。
func requireBlobFetchColumns(t *testing.T, s *Store) {
	t.Helper()
	for _, col := range []string{"fetch_attempts", "fetch_first_failed_at",
		"fetch_gave_up_at", "fetch_last_error"} {
		var exists bool
		err := s.pool.QueryRow(context.Background(), `
			SELECT EXISTS (
				SELECT 1 FROM pg_attribute
				 WHERE attrelid = 'image_blobs'::regclass
				   AND attname = $1 AND NOT attisdropped
			)`, col).Scan(&exists)
		if err != nil {
			t.Fatalf("查 image_blobs 列失败：%v", err)
		}
		if !exists {
			t.Fatalf("🔴 库里没有 image_blobs.%s —— 0047 没跑（这个库停在 0046？）", col)
		}
	}
}

// ensureBlobTestAccount 造一个夹具账号（image_blobs.owner_id 有外键）。
//
// 为什么需要它：`image_blobs.owner_id REFERENCES accounts(id)`，而一个
// **刚跑完迁移的空库**里一个账号都没有。e2e 夹具踩过同一个坑（23503），
// 那时它也没想过「库是空的」这件事。凡是要往 image_blobs 插真行的用例，
// 都得先有这一行。
func ensureBlobTestAccount(t *testing.T, s *Store, id int64, username string) {
	t.Helper()
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO accounts (id, username, username_norm, password_hash,
		                      phone_cipher, nickname, account_status)
		VALUES ($1, $2, $2, 'pg-test-not-a-real-hash', '\x00'::bytea, '', 'active')
		ON CONFLICT (id) DO NOTHING`,
		id, username)
	if err != nil {
		t.Fatalf("造夹具账号 %d 失败：%v", id, err)
	}
	// LIFO：先注册账号清理，后面注册的 blob 清理会先跑，外键才不会拦。
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
}

// TestBlobFetchAccountingAgainstPostgres 走完一条真实的失败 → 判死 → 复活曲线。
func TestBlobFetchAccountingAgainstPostgres(t *testing.T) {
	s := openStoreForStoredSHA(t) // 同一个 DSN 开关；Skip 文案沿用
	requireBlobFetchColumns(t, s)
	ensureBlobTestAccount(t, s, accountingTestOwner, "blob-accounting-test")
	ctx := context.Background()

	blobID := "blob_pgacc_remote"
	cleanBlob(t, s, blobID)
	origin := int16(0) // 0 是合法节点号
	owner := accountingTestOwner
	if err := s.InsertRemoteImageBlob(ctx, ImageBlobRow{
		BlobID: blobID, OwnerID: &owner, ConversationKey: "d:1:2",
		Width: 10, Height: 20, Mime: "image/jpeg", ByteSize: 123,
		SHA256: seqDigest(7), KeyVersion: 1,
		ExpiresAt: time.Now().UTC().Add(time.Hour), OriginNode: &origin,
	}); err != nil {
		t.Fatalf("InsertRemoteImageBlob 失败：%v", err)
	}

	// ── 0. 起点：它在候选里，且没有任何失败记账 ──
	if !listingContains(t, s, blobID) {
		t.Fatalf("🔴 新登记的远端行不在候选列表里 —— 后面所有断言都会失去意义")
	}

	// ── 1. 记一次失败；错误串按**字符**截到 300 ──
	// 用 400 个汉字：按字节截会把第 300 个位置劈成半个 UTF-8 序列，
	// 日志与库里都会出现乱码，而「300」这个数字看起来还是对的。
	longErr := "回源失败：" + strings.Repeat("错", 400)
	f1, err := s.NoteBlobFetchFailure(ctx, blobID, longErr)
	if err != nil {
		t.Fatalf("NoteBlobFetchFailure 失败：%v", err)
	}
	if f1.Attempts != 1 {
		t.Fatalf("attempts = %d，期望 1", f1.Attempts)
	}
	if f1.FirstFailedAt.IsZero() {
		t.Fatalf("🔴 fetch_first_failed_at 没写进去 —— 时间兜底从此永远不会触发")
	}
	if f1.GaveUpAt != nil {
		t.Fatalf("🔴 第一次失败就判死了")
	}
	row, err := s.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("GetImageBlob 失败：%v", err)
	}
	if n := utf8.RuneCountInString(row.FetchLastError); n != 300 {
		t.Fatalf("fetch_last_error 长度 = %d 字符，期望 300（写进 400 个汉字）。"+
			"按字节截会得到 300 字节 = 100 个汉字，且末尾可能是半个字符", n)
	}
	if !utf8.ValidString(row.FetchLastError) {
		t.Fatalf("🔴 fetch_last_error 不是合法 UTF-8 —— 截断按字节做了，中文被劈开了")
	}

	// ── 2. 首次失败时刻**不随重试刷新** ──
	// 手工把它推到 2 小时前，再记一次失败：如果被刷新，时间兜底就永远不到 7 天。
	if _, err := s.pool.Exec(ctx,
		`UPDATE image_blobs SET fetch_first_failed_at = now() - interval '2 hours'
		  WHERE blob_id = $1`, blobID); err != nil {
		t.Fatalf("把 first_failed_at 推到 2 小时前失败：%v", err)
	}
	f2, err := s.NoteBlobFetchFailure(ctx, blobID, "第二次失败")
	if err != nil {
		t.Fatalf("第二次 NoteBlobFetchFailure 失败：%v", err)
	}
	if f2.Attempts != 2 {
		t.Fatalf("attempts = %d，期望 2", f2.Attempts)
	}
	if age := time.Since(f2.FirstFailedAt); age < 90*time.Minute {
		t.Fatalf("🔴 fetch_first_failed_at 被刷新成了 %s 前（原本设成 2 小时前）。"+
			"刷新一次就等于「永远不到 7 天」，时间兜底永不触发 —— 0043 的 first_seen_at 记过同一个坑",
			age.Round(time.Minute))
	}

	// ── 3. 判死；候选列表必须立刻不含它（**这件事的唯一意义**）──
	if err := s.MarkBlobFetchGaveUp(ctx, blobID, "源节点回 404，属终态"); err != nil {
		t.Fatalf("MarkBlobFetchGaveUp 失败：%v", err)
	}
	row, err = s.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("GetImageBlob 失败：%v", err)
	}
	if row.FetchGaveUpAt == nil {
		t.Fatalf("🔴 fetch_gave_up_at 还是 NULL —— 下一轮还会捞它")
	}
	if row.Remote(1) {
		t.Fatalf("🔴 已放弃的行 Remote() 仍返回 true —— 用户每点开一次就单独打一次源节点，" +
			"「已放弃」变成「后台不试、前台还试」")
	}
	if row.OriginNode == nil || *row.OriginNode != origin {
		t.Fatalf("🔴 origin_node 被改了 —— 放弃**不许**借用 origin_node = NULL 表达，"+
			"那是「字节真的在本机」的唯一可信信号")
	}
	if listingContains(t, s, blobID) {
		t.Fatalf("🔴 已放弃的行仍在 ListBlobsMissingBytes 的候选里 —— 队头继续被它占着，" +
			"排在后面的图永远轮不到（这正是 v0.55 那 1307 条的成因）")
	}

	// ── 4. 判死是幂等的，且**不推进时间** ──
	// 时间被推进 = 运维算错「离 30 天 TTL 还有多久」，而那是决定要不要复活的唯一依据。
	gaveUpAt := *row.FetchGaveUpAt
	time.Sleep(10 * time.Millisecond)
	if err := s.MarkBlobFetchGaveUp(ctx, blobID, "重复判死"); err != nil {
		t.Fatalf("重复 MarkBlobFetchGaveUp 失败：%v", err)
	}
	row, err = s.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("GetImageBlob 失败：%v", err)
	}
	if row.FetchGaveUpAt == nil || !row.FetchGaveUpAt.Equal(gaveUpAt) {
		t.Fatalf("🔴 重复判死把 fetch_gave_up_at 往后推了（%v → %v）",
			gaveUpAt, row.FetchGaveUpAt)
	}

	// ── 5. 复活：四个字段一起清 ──
	// 只清 gave_up 会造出「半活」：下一次失败立刻看到首次失败在 2 小时前
	// （如果阈值是分钟级就会当场再判死），运维以为复活没生效。
	n, err := s.ReviveBlobFetches(ctx, []string{blobID})
	if err != nil {
		t.Fatalf("ReviveBlobFetches 失败：%v", err)
	}
	if n != 1 {
		t.Fatalf("复活影响行数 = %d，期望 1", n)
	}
	row, err = s.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("GetImageBlob 失败：%v", err)
	}
	if row.FetchGaveUpAt != nil {
		t.Fatalf("🔴 复活后 fetch_gave_up_at 还在")
	}
	if row.FetchAttempts != 0 {
		t.Fatalf("🔴 复活后 fetch_attempts = %d，期望 0", row.FetchAttempts)
	}
	if row.FetchFirstFailedAt != nil {
		t.Fatalf("🔴 复活后 fetch_first_failed_at 还在（%v）—— 这叫半活状态："+
			"下一次失败会立刻看到「首次失败在很久以前」而当场再次判死", row.FetchFirstFailedAt)
	}
	if row.FetchLastError != "" {
		t.Fatalf("🔴 复活后 fetch_last_error 还在（%q）", row.FetchLastError)
	}
	if !listingContains(t, s, blobID) {
		t.Fatalf("🔴 复活后它没有重新进入候选 —— 复活只是把库里的列清了，队列没恢复")
	}

	// ── 6. 空列表是个 no-op，不是错误 ──
	if n, err := s.ReviveBlobFetches(ctx, nil); err != nil || n != 0 {
		t.Fatalf("空列表复活返回 (%d, %v)，期望 (0, nil)", n, err)
	}

	// ── 7. 行不在了（TTL 清理）时记账返回 ErrNotFound，不是 500 ──
	// 这条区分很重要：返回一个普通错误会让 replicator 每轮打一条「记账写入失败」，
	// 而真因只是那张图已经被清掉了 —— 一条永远不会自愈的假告警。
	if _, err := s.NoteBlobFetchFailure(ctx, "blob_pgacc_missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("对不存在的行记账返回 %v，期望 ErrNotFound", err)
	}
}

// listingContains 判断候选列表里有没有这个 blob。
//
// 直接查 ListBlobsMissingBytes 而不是手写 SQL：要验的正是「谓词排除了它」，
// 手写一份等价 SQL 就等于自己验自己（谓词改了这两处也不会同时改）。
func listingContains(t *testing.T, s *Store, blobID string) bool {
	t.Helper()
	rows, err := s.ListBlobsMissingBytes(context.Background(), 1, 200)
	if err != nil {
		t.Fatalf("ListBlobsMissingBytes 失败：%v", err)
	}
	for _, b := range rows {
		if b.BlobID == blobID {
			return true
		}
	}
	return false
}
