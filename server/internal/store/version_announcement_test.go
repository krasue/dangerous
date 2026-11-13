package store

import (
	"context"
	"strconv"
	"sync"
	"testing"
)

// 发版播报留痕的真库用例（迁移 0038）。
//
// 🔴 为什么这几条**必须**有真库版本：判据不是 Go 代码的分支，而是 PostgreSQL
// 对 `INSERT ... ON CONFLICT DO NOTHING RETURNING version` 的并发语义 ——
// 单测里的假存储复刻得再像，也只是复刻了我以为的语义。真跑一次才知道
// 「冲突侧返回零行」这件事是不是真的成立（它是整条多节点去重的地基）。
//
// 没有 DANGEROUS_TEST_DATABASE_URL 时整组 SKIP，不影响 `go test ./...` 全绿。
// 复用 openRecallTestStore（同一个真库打开辅助函数，见 recall_media_test.go）。
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/dbname' go test ./internal/store/ -run TestVersionAnnouncement

// TestVersionAnnouncementClaimIsAtomic 并发抢占：N 个 goroutine 同一版本，只有一个拿到。
func TestVersionAnnouncementClaimIsAtomic(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	const version = "v0.44.0-claim-test"
	_, _ = st.pool.Exec(ctx, `DELETE FROM version_announcements WHERE version = $1`, version)
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM version_announcements WHERE version = $1`, version)
	})

	const goroutines = 8
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		wins  int
		errCh = make(chan error, goroutines)
	)
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := st.ClaimVersionAnnouncement(ctx, version)
			if err != nil {
				errCh <- err
				return
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("抢占出错：%v", err) // 唯一索引没建对 / 语法错都会在这里暴露
	}
	if wins != 1 {
		t.Fatalf("%d 路并发抢占，应当恰好 1 方成功，实际 %d 方（多节点会重复播报）", goroutines, wins)
	}
}

// TestVersionAnnouncementRecordsRecipients 回填条数落在同一行上。
func TestVersionAnnouncementRecordsRecipients(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	const version = "v0.44.0-record-test"
	_, _ = st.pool.Exec(ctx, `DELETE FROM version_announcements WHERE version = $1`, version)
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM version_announcements WHERE version = $1`, version)
	})

	ok, err := st.ClaimVersionAnnouncement(ctx, version)
	if err != nil || !ok {
		t.Fatalf("首次抢占应成功，实际 ok=%v err=%v", ok, err)
	}
	if err := st.RecordAnnouncementRecipients(ctx, version, 42); err != nil {
		t.Fatalf("回填条数失败：%v", err)
	}
	var got int
	if err := st.pool.QueryRow(ctx,
		`SELECT recipients FROM version_announcements WHERE version = $1`, version).Scan(&got); err != nil {
		t.Fatalf("读取 recipients 失败：%v", err)
	}
	if got != 42 {
		t.Fatalf("recipients = %d，期望 42", got)
	}

	// 第二次抢占必须失败（这是「重启不再播报」的判据）。
	ok, err = st.ClaimVersionAnnouncement(ctx, version)
	if err != nil {
		t.Fatalf("第二次抢占出错：%v", err)
	}
	if ok {
		t.Fatal("同一版本第二次抢占必须返回 false，否则每次重启都会重播一遍")
	}
}

// TestListPushSubscriptionPageIsKeysetPaged 游标分页：不重不漏、按 id 升序。
//
// 这条也必须有真库版本：`WHERE id > $1 ORDER BY id LIMIT $2` 走的是索引，
// 而「边发边删」正是游标相对 OFFSET 的唯一优势 —— 用假存储测不出这一点。
func TestListPushSubscriptionPageIsKeysetPaged(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	accountID := insertRecallTestAccount(t, st, "announce-page-test")

	// 造 5 条订阅，2 条一批。
	ids := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		var id int64
		err := st.pool.QueryRow(ctx, `
			INSERT INTO push_subscriptions (account_id, endpoint, p256dh, auth)
			VALUES ($1, $2, $3, $4) RETURNING id`,
			accountID,
			// endpoint 只需满足 12..2048 长度约束且全局唯一。
			"https://push.example/announce-page-"+t.Name()+"-"+strconv.Itoa(i),
			"BPAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
			"AAAAAAAAAAAAAAAAAAAAAA", // 22 字符，满足 8..100
		).Scan(&id)
		if err != nil {
			t.Fatalf("插入订阅：%v", err)
		}
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM push_subscriptions WHERE account_id = $1`, accountID)
	})

	var afterID int64
	collected := make([]int64, 0, 5)
	pages := 0
	for {
		page, err := st.ListPushSubscriptionPage(ctx, afterID, 2)
		if err != nil {
			t.Fatalf("分页读取失败：%v", err)
		}
		if len(page) == 0 {
			break
		}
		pages++
		for _, p := range page {
			collected = append(collected, p.ID)
		}
		afterID = page[len(page)-1].ID
		// 边发边删：把这一页整页删掉，验证游标不会因此跳过后面的行。
		for _, p := range page {
			if err := st.DeletePushSubscriptionsByID(ctx, p.ID); err != nil {
				t.Fatalf("删除订阅：%v", err)
			}
		}
		if pages > 10 {
			t.Fatal("分页未收敛")
		}
	}
	if pages != 3 {
		t.Fatalf("5 条订阅按每批 2 条应分 3 页，实际 %d 页", pages)
	}
	if len(collected) != len(ids) {
		t.Fatalf("收到 %d 条，期望 %d 条（游标分页不该漏行）", len(collected), len(ids))
	}
	for i := range ids {
		if collected[i] != ids[i] {
			t.Fatalf("第 %d 条 = %d，期望 %d（必须严格升序）", i, collected[i], ids[i])
		}
	}
}
