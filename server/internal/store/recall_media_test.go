package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
)

// 本文件里的用例都**需要真库**（它们验证的是迁移 0037 的 CHECK 行为，
// 而不是 Go 代码的分支），因此统一走 DANGEROUS_TEST_DATABASE_URL：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/dbname' go test ./internal/store/ -run TestRecall
//
// 没有设置时跳过 —— 让 `go test ./...` 在无 DB 环境（CI、同事的笔记本）里
// 依然全绿，同时又不让这两条最重要的用例消失。
//
// 🔴 为什么必须有库级用例：「撤回图片/语音」这条路径只有在**真的 UPDATE 一次**
// 时才会撞上 messages_blob_kind_check。QA 用假数据跑接口会全绿，
// 单测也全绿 —— 需要一条真的 UPDATE。

// openRecallTestStore 打开测试库并跑完迁移。
func openRecallTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("DANGEROUS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 DANGEROUS_TEST_DATABASE_URL，跳过真库用例")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	st, err := Open(ctx, config.Config{
		DBDSN:      dsn,
		DBMaxConns: 4,
		DBMinConns: 1,
		DBTimeout:  10 * time.Second,
	})
	if err != nil {
		t.Fatalf("连接测试库: %v", err)
	}
	if st == nil {
		t.Fatal("DSN 已设置但 Store 为 nil")
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("执行迁移: %v", err)
	}
	return st
}

// insertRecallTestAccount 造一个 active 账号（messages.sender_id 有外键）。
func insertRecallTestAccount(t *testing.T, st *Store, username string) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	err := st.pool.QueryRow(ctx, `
		INSERT INTO accounts (username, username_norm, password_hash, account_status)
		VALUES ($1, $1, 'x', 'active')
		RETURNING id`, username).Scan(&id)
	if err != nil {
		t.Fatalf("插入测试账号 %s: %v", username, err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// createRecallTestMessage 造一条消息，并登记**消息级**清理。
//
// 🔴 只删账号是不够的：messages.sender_id 是 `ON DELETE SET NULL`（硬删账号后
// 消息留作墓碑展示，见 0004），所以删账号**不会**带走消息。
// 这一条是真实踩到的：清理只删账号，结果库里留下两条已撤回的孤儿消息，
// 下一个人在同一套库上做「把约束改回旧形态」的验证时被它们挡下
// （ADD CONSTRAINT 报 violated by some row）。测试自己造的垃圾必须自己收。
func createRecallTestMessage(t *testing.T, st *Store, p CreateMessageParams) MessageRow {
	t.Helper()
	ctx := context.Background()
	res, err := st.CreateMessage(ctx, p)
	if err != nil {
		t.Fatalf("造消息 %s 失败: %v", p.MessageID, err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM messages WHERE id = $1`, res.Message.ID)
	})
	return res.Message
}

// TestRecallMediaMessageSucceeds 是 P1 缺陷的回归用例：
//
//	**图片消息的撤回从 0013（撤回上线）起一直是 500，从来没有成功过一次。**
//
// 根因链：0004 的匿名 CHECK 要求 kind='image' ⇒ blob_id IS NOT NULL；
// 0013 加 recalled_at 时没动它；而撤回实现必然 `SET blob_id = NULL`。
// 0037 修它（放行「已撤回」这一态），本用例钉住修复。
//
// 🔴 image 那条是**防回退的关键**：它是老 bug，没人会主动去测它。
// voice 那条是新功能（上线即不可用），会被人测到 —— 但两条必须都在。
func TestRecallMediaMessageSucceeds(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	sender := insertRecallTestAccount(t, st, "recall_sender")
	peer := insertRecallTestAccount(t, st, "recall_peer")
	blob := "blob_media_1"
	duration := 12000

	cases := []struct {
		name string
		kind string
		p    CreateMessageParams
	}{
		{
			name: "图片消息撤回",
			kind: "image",
			p: CreateMessageParams{
				Kind: "image", BlobID: &blob,
			},
		},
		{
			name: "语音消息撤回",
			kind: "voice",
			p: CreateMessageParams{
				Kind: "voice", BlobID: &blob, DurationMS: &duration,
			},
		},
	}

	for _, c := range cases {
		p := c.p
		p.MessageID = "msg_recall_" + c.kind
		p.ConversationType = "direct"
		p.ConversationKey = "direct:" + itoa64Test(sender) + ":" + itoa64Test(peer)
		p.SenderID = sender
		p.PeerID = &peer
		p.ContentCipher = []byte("cipher-before-recall")
		p.KeyVersion = 1

		row := createRecallTestMessage(t, st, p)
		if row.BlobID == nil {
			t.Fatalf("%s：落库后 blob_id 为空，前置不成立", c.name)
		}

		// 这一步在修复前必然 500（23514 violations of messages_blob_kind_check）。
		if err := st.RecallMessage(ctx, row.ID, sender, []byte("cipher-after-recall")); err != nil {
			t.Fatalf("%s：撤回失败（这就是 P1 —— 撤回必然把 blob_id 置 NULL）: %v", c.name, err)
		}

		var (
			blobID     *string
			recalledAt *time.Time
			cipher     []byte
		)
		if err := st.pool.QueryRow(ctx,
			`SELECT blob_id, recalled_at, content_cipher FROM messages WHERE id = $1`,
			row.ID).Scan(&blobID, &recalledAt, &cipher); err != nil {
			t.Fatalf("%s：回查失败: %v", c.name, err)
		}
		if blobID != nil {
			t.Fatalf("%s：撤回后 blob_id 必须为 NULL，实际 %q", c.name, *blobID)
		}
		if recalledAt == nil {
			t.Fatalf("%s：撤回后 recalled_at 必须非空", c.name)
		}
		if string(cipher) != "cipher-after-recall" {
			t.Fatalf("%s：密文应被覆写，实际 %q", c.name, string(cipher))
		}
	}
}

// TestUnrecalledMediaStillNeedsBlob 守住「修复撤回时不要把不变量一起放掉」。
//
// 修 P1 最省事的写法是把 blob_id 的要求整个删掉 —— 那样「一条没有 blob 的
// 图片消息」就能安静地进入数据库，然后在对方界面上变成一个空框。
// 这条用例让那种写法立刻红。
func TestUnrecalledMediaStillNeedsBlob(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	sender := insertRecallTestAccount(t, st, "recall_sender2")
	peer := insertRecallTestAccount(t, st, "recall_peer2")
	duration := 12000

	bad := []struct {
		name string
		p    CreateMessageParams
	}{
		{"未撤回的图片缺 blob", CreateMessageParams{Kind: "image"}},
		{"未撤回的语音缺 blob", CreateMessageParams{Kind: "voice", DurationMS: &duration}},
	}
	for i, c := range bad {
		p := c.p
		p.MessageID = "msg_bad_blob_" + itoa64Test(int64(i))
		p.ConversationType = "direct"
		p.ConversationKey = "direct:" + itoa64Test(sender) + ":" + itoa64Test(peer)
		p.SenderID = sender
		p.PeerID = &peer
		p.ContentCipher = []byte("c")
		p.KeyVersion = 1
		if _, err := st.CreateMessage(ctx, p); err == nil {
			t.Fatalf("%s：竟然插进去了 —— 未撤回的媒体必须带 blob_id", c.name)
		}
	}
}

// itoa64Test 是测试里拼 conversation_key 用的小工具（生产代码的 itoa64 在
// avcall 包里，store 不引用它）。
func itoa64Test(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	buf := make([]byte, 0, 20)
	for n > 0 {
		buf = append(buf, byte('0'+n%10))
		n /= 10
	}
	if neg {
		buf = append(buf, '-')
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}
