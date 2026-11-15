package store

// 学习条目跨节点复制的**真库**用例（迁移 0044）。
//
// 🔴 本机没有 PostgreSQL，这个文件里的断言在未设 DANGEROUS_TEST_DATABASE_URL 时
// 全部 SKIP —— `go test ./...` 全绿**不代表**它们跑过。请在 n0 或任意已迁移到
// 0044 的测试库上跑一次（不要指向线上库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestLearningFedAgainstPostgres -v
//
// ── 为什么这几条必须真库 ──
// 无库用例（bot_learning_fed_test.go）只能证明「SQL 里有那段条件」。而复制能不能
// 真正工作，取决于四件只有跑起来才知道的事：
//  1. 23505（同内容不同 id）到底会不会发生、会不会被我们**正确跳过**；
//  2. 23503（父行缺失）会不会发生、会不会被挂起而不是中止整轮；
//  3. 归档（软删）到底有没有涨 fed_seq —— 不涨就永远不进增量流；
//  4. **密文搬过去还能不能用本机 KEK 解开**。这是复制的真正判据：
//     条数对、scope 对、state 对，但正文解不开，功能上等于没同步
//     （运行时 PickCandidates 会静默跳过解不开的条目）。
//
// 用例自己造账号、自己按 id 删（t.Cleanup，CASCADE 带走条目），不碰别处的数据。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// learningFedCipher 造一把固定的消息 KEK（与 learn 包真库用例同一个值）。
// 两端"共享同一把 KEK"这件事在这里用**同一把**来模拟：复制能解密的前提就是它。
func learningFedCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(fmt.Sprintf("%064x", 0x5a), "")
	if err != nil {
		t.Fatalf("NewMessageCipher：%v", err)
	}
	return c
}

// mustFedSeq 读一条条目的 fed_seq（断言"写路径真的赋了号"）。
func mustFedSeq(t *testing.T, st *Store, id int64) int64 {
	t.Helper()
	var seq int64
	if err := st.pool.QueryRow(context.Background(),
		`SELECT fed_seq FROM bot_learning_items WHERE id = $1`, id).Scan(&seq); err != nil {
		t.Fatalf("读 fed_seq（id=%d）失败：%v", id, err)
	}
	return seq
}

// insertFedBotAccount 造一台「归属 homeNode 的机器人」账号，**id 显式落在该节点
// 的全局号段内**（`id = homeNode<<43 | seq`）。
//
// 🔴 为什么不能直接用 insertPendingFriendTestAccount：它让 BIGSERIAL 自己发号，
// 而测试库是从空库迁到 0044 的，`accounts_id_seq` 还停在个位数 —— 于是
// 「归属 n1 的机器人」会拿到 id=3 这种**本机号段**的号码。线上不可能出现这种
// 行：启动流程 `store.EnsureGlobalIDBase` 会把 accounts_id_seq 抬到
// `node_id<<43`，而 main.go 要求它跑在**任何业务插入之前**（"否则新账号会拿到
// 本地段 id，与别的节点撞车"）；账号目录通道的 validateRemote 又把这条当落库
// 门槛。可在测试库里造出来的话，「bot_id 必须在对端号段内」这条闸会**假红**，
// 而假红会把人引向"删掉这条闸"——那才是真正的洞。
//
// seq 从 99 万起是为了远离序列水位：显式写 id 不推进 BIGSERIAL，取号太低会和
// 后续自动发号撞主键，而撞主键的现场是别的用例莫名失败。
func insertFedBotAccount(t *testing.T, st *Store, homeNode int16, seq int64) int64 {
	t.Helper()
	id := (int64(homeNode) << 43) | seq
	username := fmt.Sprintf("qa_fed_bot_%d_%d", homeNode, time.Now().UnixNano())
	if _, err := st.pool.Exec(context.Background(), `
		INSERT INTO accounts (id, username, username_norm, password_hash,
		                      account_status, account_kind, home_node)
		VALUES ($1, $2, $2, 'x', 'active', 'bot', $3)`,
		id, username, homeNode); err != nil {
		t.Fatalf("造归属节点 %d 的机器人账号（id=%d）失败：%v", homeNode, id, err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// insertFedBotAccountAt 是"人工改库"的模拟器：id 与 home_node 各给各的。
//
// 它唯一的用途是造出**正常写入不可能产生**的行 —— 「id 号段属于节点 1、归属却是
// 本机」。这正是号段闸抓不到、只有碰库前那道 `SELECT home_node, account_kind
// FROM accounts` 能抓到的形态；没有它，语义闸就是一段没有用例钉住的代码。
func insertFedBotAccountAt(t *testing.T, st *Store, id int64, homeNode int16) int64 {
	t.Helper()
	return insertFedAccountAt(t, st, id, homeNode, "bot")
}

// insertFedAccountAt 同上，但账号种类也由调用方指定 —— 用来造「bot_id 指向
// 对端的**普通用户**账号」这种形态（两道号/归属判据都会放行，只有 account_kind
// 能拦）。语义闸的第三种拦截理由，也需要自己的用例。
func insertFedAccountAt(t *testing.T, st *Store, id int64, homeNode int16, kind string) int64 {
	t.Helper()
	username := fmt.Sprintf("qa_fed_accat_%s_%d_%d", kind, homeNode, time.Now().UnixNano())
	if _, err := st.pool.Exec(context.Background(), `
		INSERT INTO accounts (id, username, username_norm, password_hash,
		                      account_status, account_kind, home_node)
		VALUES ($1, $2, $2, 'x', 'active', $4, $3)`,
		id, username, homeNode, kind); err != nil {
		t.Fatalf("造「id=%d、归属 %d、%s」的账号失败：%v", id, homeNode, kind, err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// TestLearningFedAgainstPostgres 走完「导出 → 接收端 upsert」一个来回，
// 并逐条验证密文能被本机 KEK 解开。
func TestLearningFedAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t) // 会先跑迁移（含 0044）
	ctx := context.Background()
	cipher := learningFedCipher(t)

	// 生产端 = 节点 1（id 落在 1<<43 号段，home_node = 1）。
	// 🔴 用 1 而不是 0：n0 的 `0<<43|seq == seq`，号段判断在 n0 上**恒真**，
	// 整个「id 必须在号段内」的闸门在本机永远看不出来（0041 文件头写过这件事）。
	producer := learn.NewStore(st.pool, cipher, 1)
	botID := insertFedBotAccount(t, st, 1, 990001)
	// 记忆的主人是**和机器人聊天的人**，他可以住在别的节点上 —— owner 不要求在
	// 对端号段内（他的账号行由目录通道复制过来，本地存在即可）。
	ownerID := insertPendingFriendTestAccount(t, st, 0, "human")

	bodyKnowledge := "退款政策：下单后七天内可申请退款，超过七天只能换货。"
	one := 1.0
	idKnowledge, _, err := producer.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Title: "退款政策", Body: bodyKnowledge, Source: learn.SourceAdmin, Confidence: one,
	})
	if err != nil {
		t.Fatalf("Create（知识）：%v", err)
	}
	bodyMemory := "他养了一只叫豆豆的猫，2024 年领养的。"
	idMemory, _, err := producer.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeUser, OwnerUserID: &ownerID,
		Kind: learn.KindFact, Body: bodyMemory, Source: learn.SourceChat, Confidence: 0.6,
	})
	if err != nil {
		t.Fatalf("Create（记忆）：%v", err)
	}
	bodyArchived := "这条是要被归档掉的片段。"
	idArchived, _, err := producer.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeBot, Kind: learn.KindEpisode,
		Body: bodyArchived, Source: learn.SourceCLI, Confidence: one,
	})
	if err != nil {
		t.Fatalf("Create（待归档）：%v", err)
	}

	// ① 写路径必须赋号：0 号行永远落在「游标 > 0」之后，一条都发不出去。
	if seq := mustFedSeq(t, st, idKnowledge); seq <= 0 {
		t.Fatalf("🔴 新建条目的 fed_seq = %d，期望 > 0（增量流里永远看不到它）", seq)
	}

	// ② 归档（软删）也必须涨号 —— 这是"这条被删了"的唯一信号。
	//    不涨号的话，对端会继续把这条当 active 召回，用户删掉的东西还被念出来。
	seqBefore, seqArchivedBefore := mustFedSeq(t, st, idKnowledge), mustFedSeq(t, st, idArchived)
	if ok, err := producer.Archive(ctx, botID, idArchived); err != nil || !ok {
		t.Fatalf("Archive：ok=%v err=%v", ok, err)
	}
	if seq := mustFedSeq(t, st, idArchived); seq <= seqArchivedBefore {
		t.Fatalf("🔴 归档没有涨 fed_seq（%d → %d）：软删永远传不到对端", seqArchivedBefore, seq)
	}
	if seq := mustFedSeq(t, st, idKnowledge); seq != seqBefore {
		t.Fatalf("归档别的条目时顺带改了这一条的 fed_seq（%d → %d）：会让对端无谓重发", seqBefore, seq)
	}

	// ③ 导出：三条都要在，包括**已归档**的那条。
	exported, cursor, more, err := st.ListLearningForNode(ctx, 1, 0, 50)
	if err != nil {
		t.Fatalf("ListLearningForNode：%v", err)
	}
	if more {
		t.Fatalf("三条数据不该报 more=true")
	}
	if len(exported) != 3 {
		t.Fatalf("导出条数 = %d，期望 3（含归档的那条）", len(exported))
	}
	if cursor <= 0 {
		t.Fatalf("游标 = %d，期望 > 0", cursor)
	}
	states := make(map[int64]string, len(exported))
	seqs := make(map[int64]int64, len(exported))
	for _, it := range exported {
		if it.HomeNode != 1 {
			t.Fatalf("条目 %d 的 home_node = %d，期望 1", it.ID, it.HomeNode)
		}
		if it.FedSeq <= 0 {
			t.Fatalf("条目 %d 的 fed_seq = %d，期望 > 0", it.ID, it.FedSeq)
		}
		if len(it.BodyCipher) == 0 {
			t.Fatalf("条目 %d 导出时没有正文密文", it.ID)
		}
		states[it.ID] = it.State
		seqs[it.ID] = it.FedSeq
	}
	if states[idArchived] != string(learn.StateArchived) {
		t.Fatalf("归档条目导出时的 state = %q，期望 archived（软删必须原样同步）",
			states[idArchived])
	}

	// ④ 增量语义：游标之后再取必须是空的（否则每轮都会重发整个知识库）。
	again, _, _, err := st.ListLearningForNode(ctx, 1, cursor, 50)
	if err != nil {
		t.Fatalf("ListLearningForNode（游标之后）：%v", err)
	}
	if len(again) != 0 {
		t.Fatalf("游标之后还取到 %d 条：增量失效（每轮重发全量）", len(again))
	}

	// ⑤ 把本地的行物理删掉，模拟「一台还没同步过的镜像节点」。
	//    然后再走接收端 upsert —— 这一步才是真正的"复制"。
	if _, err := st.pool.Exec(ctx,
		`DELETE FROM bot_learning_items WHERE bot_id = $1`, botID); err != nil {
		t.Fatalf("清空本节点副本失败：%v", err)
	}

	for _, it := range exported {
		res, err := st.UpsertRemoteLearningItem(ctx, 1, it)
		if err != nil {
			t.Fatalf("接收端写入条目 %d：%v", it.ID, err)
		}
		if res.Outcome != LearningApplied {
			t.Fatalf("接收端写入条目 %d 的结果 = %d，期望 LearningApplied", it.ID, res.Outcome)
		}
		// 成功写入时 reason 必须是零值（LearningSkipNone）：不是零值就说明
		// 有一条「写着写着被判成跳过」的路径 —— 那会让日志把成功条目报成拒绝。
		if res.Reason != LearningSkipNone {
			t.Fatalf("成功写入条目 %d 的 reason = %q，期望 LearningSkipNone（\"\"）",
				it.ID, res.Reason)
		}
	}

	// ⑥ 条数与逐列一致性。
	var n int
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE bot_id = $1`, botID).Scan(&n); err != nil {
		t.Fatalf("统计条目数失败：%v", err)
	}
	if n != 3 {
		t.Fatalf("接收后条数 = %d，期望 3", n)
	}

	// ⑦ 🔴 复制的**真正判据**：密文能被本机 KEK 解开，且解出来的正文逐字相同。
	//    条数对、state 对但正文解不开，功能上等于没同步 —— 运行时
	//    PickCandidates 对解不开的条目是静默跳过的，日志里什么都没有。
	want := map[int64]struct {
		body  string
		title string
	}{
		idKnowledge: {body: bodyKnowledge, title: "退款政策"},
		idMemory:    {body: bodyMemory, title: ""}, // 没有标题 → title_cipher 必须是 NULL
		idArchived:  {body: bodyArchived, title: ""},
	}
	for id, exp := range want {
		var (
			gotBody, gotTitle []byte
			scope, state      string
			owner             *int64
			sha               []byte
			homeNode          int16
			fedSeq            int64
			bodyChars         int
		)
		err := st.pool.QueryRow(ctx, `
			SELECT title_cipher, body_cipher, scope, owner_user_id, state,
			       body_sha256, home_node, fed_seq, body_chars
			  FROM bot_learning_items WHERE id = $1`, id,
		).Scan(&gotTitle, &gotBody, &scope, &owner, &state, &sha,
			&homeNode, &fedSeq, &bodyChars)
		if err != nil {
			t.Fatalf("读回条目 %d：%v", id, err)
		}

		plain, err := cipher.Open(gotBody, crypto.LearnAAD(botID, id, "body"))
		if err != nil {
			t.Fatalf("🔴 条目 %d 的正文密文解不开（KEK 或 AAD 不一致）：%v", id, err)
		}
		if string(plain) != exp.body {
			t.Fatalf("条目 %d 解密后的正文 = %q，期望 %q", id, plain, exp.body)
		}
		if bodyChars != len([]rune(exp.body)) {
			t.Fatalf("条目 %d 的 body_chars = %d，期望 %d", id, bodyChars, len([]rune(exp.body)))
		}
		if exp.title == "" {
			if gotTitle != nil {
				t.Fatalf("条目 %d 没有标题，title_cipher 应为 NULL（写一段空密文会让「有没有标题」再也分不清）", id)
			}
		} else {
			if gotTitle == nil {
				t.Fatalf("条目 %d 的标题丢了", id)
			}
			tp, terr := cipher.Open(gotTitle, crypto.LearnAAD(botID, id, "title"))
			if terr != nil {
				t.Fatalf("🔴 条目 %d 的标题密文解不开：%v", id, terr)
			}
			if string(tp) != exp.title {
				t.Fatalf("条目 %d 的标题 = %q，期望 %q", id, tp, exp.title)
			}
		}

		// 内容列逐一对上。
		if got, wantSHA := sha, learn.BodySHA256(exp.body); string(got) != string(wantSHA) {
			t.Fatalf("条目 %d 的 body_sha256 不一致（去重键错位会让同一份知识被反复喂进去）", id)
		}
		switch id {
		case idMemory:
			if scope != string(learn.ScopeUser) || owner == nil || *owner != ownerID {
				t.Fatalf("记忆条目的 scope/owner = (%q,%v)，期望 (user,%d)", scope, owner, ownerID)
			}
			if state != string(learn.StateActive) {
				t.Fatalf("记忆条目的 state = %q，期望 active", state)
			}
		case idArchived:
			// 软删原样写入：对端也是 archived，运行时召回取不到它 —— 这就够了，
			// 不需要（也不该）把物理删除同步过去。
			if state != string(learn.StateArchived) {
				t.Fatalf("🔴 归档条目的 state = %q，期望 archived（软删没传过来）", state)
			}
		default:
			if scope != string(learn.ScopeBot) || owner != nil {
				t.Fatalf("知识条目的 scope/owner = (%q,%v)，期望 (bot,nil)", scope, owner)
			}
		}
		// 归属与号段必须与导出时一致（复制不改归属）。
		if homeNode != 1 {
			t.Fatalf("条目 %d 接收后的 home_node = %d，期望 1", id, homeNode)
		}
		if fedSeq != seqs[id] {
			t.Fatalf("条目 %d 接收后的 fed_seq = %d，期望 %d（对端带来的号要尊重）",
				id, fedSeq, seqs[id])
		}
	}

	// ⑧ 幂等：同一批再来一遍，条数不变（重复投递不该新增行、也不该报错）。
	//
	// 这里也断言 reason：重复投递走的是 `ON CONFLICT (id) DO UPDATE`，1 行受影响
	// → Applied + none。若哪天它退化成 no_op_upsert（0 行受影响），outcome 会从
	// Applied 变成 Foreign，上面那条会红 —— 但**只断言 outcome 的话**，
	// 「Applied + 非零 reason」这种自相矛盾的组合是看不出来的。
	for _, it := range exported {
		res, err := st.UpsertRemoteLearningItem(ctx, 1, it)
		if err != nil || res.Outcome != LearningApplied {
			t.Fatalf("重复投递条目 %d：%+v err=%v", it.ID, res, err)
		}
		// 期望值是**一个常量**，比对与失败信息共用它 —— 否则把这里改成别的常量
		// 之后，失败信息仍然在说「期望 LearningSkipNone」，诊断信息就在撒谎
		// （QA 变异时亲眼看到过）。这是本版的主题：让诊断信息说真话。
		const wantReason = LearningSkipNone
		if res.Reason != wantReason {
			t.Fatalf("重复投递条目 %d 的 reason = %q，期望 %q —— 幂等重放是"+
				"「真的写进去了」，不是「跳过」", it.ID, res.Reason, wantReason)
		}
	}
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE bot_id = $1`, botID).Scan(&n); err != nil {
		t.Fatalf("重复投递后统计失败：%v", err)
	}
	if n != 3 {
		t.Fatalf("重复投递后条数 = %d，期望 3（upsert 必须幂等）", n)
	}

	// ⑨ 去重冲突：本地已有一条 A（内容 X），对端送来内容相同但 id 不同的 B。
	//    必须**跳过 B 且不报错**，本地仍是 A —— 而不是让整个同步轮次失败。
	local := learn.NewStore(st.pool, cipher, 0)
	bodyDup := "同一份 FAQ 被两边各自导入了一次。"
	idLocal, _, err := local.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Body: bodyDup, Source: learn.SourceAdmin, Confidence: one,
	})
	if err != nil {
		t.Fatalf("本地 Create（去重用例）：%v", err)
	}
	dupID := (int64(1) << 43) | 999001 // 对端号段里一个不存在、也不会被序列用掉的 id
	dup := RemoteLearningItem{
		ID: dupID, BotID: botID, Scope: string(learn.ScopeBot),
		Kind: string(learn.KindKnowledge), BodyCipher: []byte("irrelevant-cipher"),
		BodySHA256: learn.BodySHA256(bodyDup), BodyChars: len([]rune(bodyDup)),
		Source: string(learn.SourceAdmin), Confidence: 1,
		State: string(learn.StateActive), HomeNode: 1, FedSeq: 999001,
	}
	res, err := st.UpsertRemoteLearningItem(ctx, 1, dup)
	if err != nil {
		t.Fatalf("🔴 同内容不同 id 必须跳过而不是报错（否则整轮同步失败）：%v", err)
	}
	if res.Outcome != LearningSkippedDuplicate {
		t.Fatalf("同内容不同 id 的结果 = %d，期望 LearningSkippedDuplicate", res.Outcome)
	}
	// 归因：23505 必须是 duplicate，不能与 23503（parent_missing）混成一个 reason ——
	// 前者"下一轮也不会变"，后者"下一轮会好"，运维处置完全不同。
	if res.Reason != LearningSkipDuplicate {
		t.Fatalf("同内容不同 id 的 reason = %q，期望 LearningSkipDuplicate", res.Reason)
	}
	var shaCount int
	var keptID int64
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(min(id), 0) FROM bot_learning_items
		 WHERE bot_id = $1 AND body_sha256 = $2 AND state = 'active'`,
		botID, learn.BodySHA256(bodyDup)).Scan(&shaCount, &keptID); err != nil {
		t.Fatalf("查同内容行失败：%v", err)
	}
	if shaCount != 1 || keptID != idLocal {
		t.Fatalf("同内容行 = %d 条、id=%d，期望 1 条且 id=%d（本地那条必须原样保留）",
			shaCount, keptID, idLocal)
	}
	var dupExists bool
	if err := st.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM bot_learning_items WHERE id = $1)`, dupID).Scan(&dupExists); err != nil {
		t.Fatalf("查冲突条目是否落库失败：%v", err)
	}
	if dupExists {
		t.Fatal("被跳过的那条不该落库")
	}

	// ⑩ 父行缺失：机器人账号还没同步过来（23503）→ 挂起，不中止、不落库。
	//    那个 id 在 1 号号段里但账号不存在（序列不会涨到 999002，测试库更不会）。
	orphan := RemoteLearningItem{
		ID: (int64(1) << 43) | 999003, BotID: (int64(1) << 43) | 999002,
		Scope: string(learn.ScopeBot), Kind: string(learn.KindKnowledge),
		BodyCipher: []byte("irrelevant-cipher"),
		BodySHA256: learn.BodySHA256("孤儿条目"), BodyChars: 4,
		Source: string(learn.SourceAdmin), Confidence: 1,
		State: string(learn.StateActive), HomeNode: 1, FedSeq: 999003,
	}
	res, err = st.UpsertRemoteLearningItem(ctx, 1, orphan)
	if err != nil {
		t.Fatalf("🔴 父行缺失必须跳过而不是报错（v0.52.0 刚因为 23503 中止整轮修过一次）：%v", err)
	}
	if res.Outcome != LearningSkippedParentMissing {
		t.Fatalf("父行缺失的结果 = %d，期望 LearningSkippedParentMissing", res.Outcome)
	}
	// 这一条的 reason 必须是 parent_missing：父行缺失在 fedsync 那里是
	// **卡住游标重试**（holdback），如果日志里显示成别的 reason，排查者会去查
	// 归属/号段，而真因是"目录通道还没把账号送过来"。
	if res.Reason != LearningSkipParentMissing {
		t.Fatalf("父行缺失的 reason = %q，期望 LearningSkipParentMissing", res.Reason)
	}
}

// TestLearningFedApplyKeepsBotOwnershipAgainstPostgres 复制通道是跨 bot 的，
// 但**落库之后每一条仍必须只属于它原来的那台机器人**。
//
// 这是本条通道最危险的表面，而且没有任何 Go 层断言能覆盖它：
//   - 导出 SQL 天然没有 bot_id（节点间复制本就是跨 bot 的，见 listLearningForNodeSQL）；
//   - 隔离断言（learn 包的 TestEveryLearningQueryCarriesBotID）只盯 learn.Store
//     的出口，看不见本包的 Apply 路径。
//
// 所以这里用真库走一遍：A 的记忆经「导出 → Apply」之后，
//
//	① 那一行的 bot_id 仍是 A；
//	② B 的 Get / PickCandidates 取不到它。
//
// 少了任何一条，"机器人的知识不能相互通用"在复制之后就被打破了 —— 而症状是
// 「B 突然知道 A 的用户的住址」，管理端看不出异常（条目确实"同步成功"了）。
func TestLearningFedApplyKeepsBotOwnershipAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	cipher := learningFedCipher(t)

	producer := learn.NewStore(st.pool, cipher, 1) // 生产端 = 节点 1
	botA := insertFedBotAccount(t, st, 1, 990101)
	botB := insertFedBotAccount(t, st, 1, 990102)
	owner := insertPendingFriendTestAccount(t, st, 0, "human")

	body := "他住在杭州西湖区，每周三去医院复查。"
	id, _, err := producer.Create(ctx, learn.Item{
		BotID: botA, Scope: learn.ScopeUser, OwnerUserID: &owner,
		Kind: learn.KindFact, Body: body, Source: learn.SourceChat, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("Create（A 的记忆）：%v", err)
	}

	exported, _, _, err := st.ListLearningForNode(ctx, 1, 0, 50)
	if err != nil {
		t.Fatalf("ListLearningForNode：%v", err)
	}
	var found bool
	for _, it := range exported {
		if it.ID != id {
			continue
		}
		found = true
		if it.BotID != botA {
			t.Fatalf("导出时 bot_id = %d，期望 %d", it.BotID, botA)
		}
		if res, uerr := st.UpsertRemoteLearningItem(ctx, 1, it); uerr != nil ||
			res.Outcome != LearningApplied {
			t.Fatalf("Apply：%+v err=%v", res, uerr)
		} else if wantReason := LearningSkipNone; res.Reason != wantReason {
			// 这条用例的主体是"归属没被改"，但签名里多了一维就得两维都断：
			// 只断 outcome 的话，"Applied + 某个 reason"这种自相矛盾的返回值
			// 会原样通过 —— 而那正是「既说写成了、又解释为什么没写」的形态。
			//
			// 期望值走变量而不是写死在文案里：把它改成别的常量后，失败信息必须
			// 跟着变，否则文案在撒谎（QA 变异时遇到过）。
			t.Fatalf("Apply 的 reason = %q，期望 %q —— 能写进去就不该带跳过原因",
				res.Reason, wantReason)
		}
	}
	if !found {
		t.Fatalf("导出结果里没有刚写的那条（id=%d）", id)
	}

	// ① 落库后仍属于 A。
	var gotBot int64
	var gotOwner *int64
	if err := st.pool.QueryRow(ctx,
		`SELECT bot_id, owner_user_id FROM bot_learning_items WHERE id = $1`, id,
	).Scan(&gotBot, &gotOwner); err != nil {
		t.Fatalf("读回条目失败：%v", err)
	}
	if gotBot != botA {
		t.Fatalf("🔴 Apply 之后 bot_id = %d，期望 %d（复制把条目挪到别的机器人名下了）", gotBot, botA)
	}
	if gotOwner == nil || *gotOwner != owner {
		t.Fatalf("Apply 之后 owner_user_id = %v，期望 %d", gotOwner, owner)
	}

	// ② B 读不到它 —— 两道读路径都要挡（详情 + 召回）。
	reader := learn.NewStore(st.pool, cipher, 0)
	if _, gerr := reader.Get(ctx, botB, id); !errors.Is(gerr, learn.ErrNotFound) {
		t.Fatalf("🔴 B 的 Get 读到了 A 的记忆：err=%v（按 id 换 bot 必须 404）", gerr)
	}
	picked, perr := reader.PickCandidates(ctx, botB, learn.ScopeUser, &owner, learn.MaxCandidates)
	if perr != nil {
		t.Fatalf("PickCandidates(B)：%v", perr)
	}
	if len(picked) != 0 {
		t.Fatalf("🔴 B 的召回里出现了 A 的记忆（%d 条）：机器人之间的记忆不通用被打破",
			len(picked))
	}
	// 反向确认：A 自己必须读得到（否则上一条断言会因为"谁都没有"而假绿）。
	pickedA, perr := reader.PickCandidates(ctx, botA, learn.ScopeUser, &owner, learn.MaxCandidates)
	if perr != nil {
		t.Fatalf("PickCandidates(A)：%v", perr)
	}
	if len(pickedA) != 1 || pickedA[0].Body != body {
		t.Fatalf("A 的召回 = %+v，期望恰好那条记忆（且正文解密正确）", pickedA)
	}
}

// TestLearningFedUpsertSQLRefusesForeignHomeNodeAgainstPostgres 归属守卫必须在
// **SQL 里**成立，而不是只靠 Go 层。
//
// Go 层的两道检查（号段 / home_node）都在函数入口，任何一个将来被改宽，这条
// SQL 就是最后一道闸。这里故意**绕过 Go 层**直接打 SQL：一个自称归属节点 2 的
// 写入，想覆盖一条归属节点 1 的行 —— 必须 0 行受影响、内容一个字都没变。
func TestLearningFedUpsertSQLRefusesForeignHomeNodeAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	cipher := learningFedCipher(t)

	producer := learn.NewStore(st.pool, cipher, 1)
	botID := insertFedBotAccount(t, st, 1, 990201)
	body := "这条属于节点 1，别的节点不许改。"
	id, _, err := producer.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Body: body, Source: learn.SourceAdmin, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("Create：%v", err)
	}
	var seq int64
	if err := st.pool.QueryRow(ctx,
		`SELECT fed_seq FROM bot_learning_items WHERE id = $1`, id).Scan(&seq); err != nil {
		t.Fatalf("读 fed_seq：%v", err)
	}

	// 直接执行接收端 SQL：home_node 传 2（与行的归属 1 不符）。
	tag, err := st.pool.Exec(ctx, upsertRemoteLearningItemSQL,
		id, botID, "bot", nil, "knowledge", nil, []byte("attacker-cipher"),
		learn.BodySHA256("被篡改的正文"), len([]rune("被篡改的正文")),
		"admin", 1.0, "archived", int16(2), seq+1000, time.Now().UTC(), time.Now().UTC(), nil)
	if err != nil {
		t.Fatalf("执行 upsert SQL 本身不该报错（守卫的表现是静默让位）：%v", err)
	}
	if n := tag.RowsAffected(); n != 0 {
		t.Fatalf("🔴 归属 2 的写入改到了 %d 行，期望 0 行（`WHERE bot_learning_items.home_node = $13` 这道闸失效了）", n)
	}

	// 内容必须原样：状态仍是 active、密文仍能解出原文、归属仍是 1。
	var (
		state    string
		homeNode int16
		gotBody  []byte
	)
	if err := st.pool.QueryRow(ctx,
		`SELECT state, home_node, body_cipher FROM bot_learning_items WHERE id = $1`, id,
	).Scan(&state, &homeNode, &gotBody); err != nil {
		t.Fatalf("读回条目：%v", err)
	}
	if state != string(learn.StateActive) {
		t.Fatalf("状态被改成了 %q（归属守卫没挡住 SET 段）", state)
	}
	if homeNode != 1 {
		t.Fatalf("归属被改成了 %d", homeNode)
	}
	plain, derr := cipher.Open(gotBody, crypto.LearnAAD(botID, id, "body"))
	if derr != nil {
		t.Fatalf("🔴 正文密文被覆盖了（解不开）：%v", derr)
	}
	if string(plain) != body {
		t.Fatalf("正文被改成了 %q，期望 %q", plain, body)
	}
}

// TestLearningFedApplyRefusesForeignBotAccountAgainstPostgres 跨 bot 的三道闸：
// 对端不许把条目写进**本机机器人**名下，也不许写到一个不存在的"机器人"名下。
//
// 三道判据不同，所以必须各造一个形态，否则总有一道没人钉：
//
//	① 号段闸（零 RTT）：bot_id 不在对端号段 → 拒。形态是"bot_id 指向本机机器人"
//	   （本机机器人的 id 在本机号段）。它挡在最前面，一条 SQL 都不发。
//	② 语义闸 · 归属（碰库前 SELECT home_node）：id **在**对端号段、但那行账号的
//	   home_node 是本机 —— 号段闸看不出区别，只有查库才知道。这种行正常写入
//	   产生不了，只能来自人工改库。
//	③ 语义闸 · 种类（同一次 SELECT 里的 account_kind）：id 与归属都对，但那行是
//	   对端的**普通用户**账号，不是机器人 —— 条目落库后挂在一个永远不会被
//	   PickCandidates 召回的父行下，不报错、不卡通道、永久躺在库里。
//
// ⚠️ 这三道闸都不是"防御性冗余"：判据分别是「这个 id 是哪个节点发的」「这行账号
// 现在归谁」「这行是不是机器人」。判据不同，覆盖的形态就不同。
//
// 注意 bot_id 的号段语义与条目 id 是**同一条**规则（accounts.id 也走
// node_id<<43 那套，见 store.EnsureGlobalIDBase 的白名单与 main.go 的启动顺序），
// 所以造数必须用 insertFedBotAccount 显式给出号段内的 id —— 用 BIGSERIAL
// 自发的号码造「归属 n1 的机器人」会造出线上不可能存在的行，然后把人骗去删闸。
func TestLearningFedApplyRefusesForeignBotAccountAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	// peer = 1。localBot 是本机的机器人（home_node=0），peerBot 是对端的。
	//
	// 🔴 localBot 的 id 也**显式写死**（5），不用 BIGSERIAL 自发号：本机库若已被
	// `EnsureGlobalIDBase(1)` 抬过水位（QA 拿一台真节点的库来跑就是这种），自发
	// 号会得到 1 号段的 id，于是 ① 变成"落在对端号段"→ 号段闸放行 → 落到语义闸
	// 也仍然 Foreign 而照样绿 —— **用例不红，但它一道闸都没测**。这种"静默变成
	// 空测"比假红更难发现，所以这里不依赖序列水位。
	localBot := insertFedBotAccountAt(t, st, 5, 0)
	peerBot := insertFedBotAccount(t, st, 1, 990301)

	const id = (int64(1) << 43) | 998201
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM bot_learning_items WHERE id = $1`, id)
	})
	mk := func(botID int64) RemoteLearningItem {
		return RemoteLearningItem{
			ID: id, BotID: botID, Scope: "bot", Kind: "knowledge",
			BodyCipher: []byte("cipher-of-forged-item"),
			BodySHA256: learn.BodySHA256("伪造条目"), BodyChars: len([]rune("伪造条目")),
			Source: "admin", Confidence: 1, State: "active", HomeNode: 1, FedSeq: 1,
		}
	}

	// ① 号段闸：bot_id 是本机的机器人（id 落在本机号段）→ 拒绝，且一行都不写。
	res, err := st.UpsertRemoteLearningItem(ctx, 1, mk(localBot))
	if err != nil {
		t.Fatalf("越权条目应被静默拒绝（不是报错），得到 %v", err)
	}
	if res.Outcome != LearningSkippedForeign {
		t.Fatalf("🔴 对端把条目写进本机机器人（bot_id=%d）的结果 = %d，期望 LearningSkippedForeign"+
			"（放行就意味着 A 的知识能出现在 B 的 prompt 里）", localBot, res.Outcome)
	}
	// 🔴 三道闸的 outcome 全是同一个 LearningSkippedForeign —— 只有 reason 能区分。
	// 少了这条断言，"号段闸被删掉"会表现为"语义闸拦下了它"，测试照样绿。
	if res.Reason != LearningSkipBotSegment {
		t.Fatalf("bot_id=%d 的 reason = %q，期望 LearningSkipBotSegment", localBot, res.Reason)
	}
	var n int
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("统计越权条目失败：%v", err)
	}
	if n != 0 {
		t.Fatalf("🔴 越权条目被写进库了（%d 行）", n)
	}

	// ①b 语义闸：id 在**对端**号段里（号段闸会放行），但那行账号的 home_node 是
	//     本机 —— 只有查库才知道。少了这道，人工改过归属的账号就是"对端能把知识
	//     写进本机机器人"的入口。
	tamperedBot := insertFedBotAccountAt(t, st, (int64(1)<<43)|990302, 0)
	res, err = st.UpsertRemoteLearningItem(ctx, 1, mk(tamperedBot))
	if err != nil {
		t.Fatalf("归属被改过的机器人应被静默拒绝（不是报错），得到 %v", err)
	}
	if res.Outcome != LearningSkippedForeign {
		t.Fatalf("🔴 条目挂到「id 在对端号段、归属却是本机」的账号（bot_id=%d）结果 = %d，"+
			"期望 LearningSkippedForeign —— 号段闸放行了，语义闸没有生效", tamperedBot, res.Outcome)
	}
	if res.Reason != LearningSkipBotHome {
		t.Fatalf("bot_id=%d 的 reason = %q，期望 LearningSkipBotHome —— 号段闸那一档抓不到"+
			"这种形态（id 确实在对端号段），日志里必须能与 bot_segment 分开",
			tamperedBot, res.Reason)
	}
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("统计越权条目失败：%v", err)
	}
	if n != 0 {
		t.Fatalf("🔴 挂到归属被改过的账号上的条目被写进库了（%d 行）", n)
	}

	// ①c bot_id 指向对端**普通用户**账号：号段对、归属对，两道判据都放行 ——
	//     只有 account_kind 能拦。放行后的后果是"永久躺在库里而永不召回"：
	//     PickCandidates 的 WHERE 是 `bot_id = $1`，而这行账号永远不会被当成机器人
	//     调度，所以没有任何一条路径会读到它，也没有任何东西会报错。
	//     映射必须是 Foreign（终态、推进游标），不能是 ParentMissing（holdback 重试）。
	peerHuman := insertFedAccountAt(t, st, (int64(1)<<43)|990303, 1, "human")
	res, err = st.UpsertRemoteLearningItem(ctx, 1, mk(peerHuman))
	if err != nil {
		t.Fatalf("bot_id 指向普通用户账号时应被静默拒绝（不是报错），得到 %v", err)
	}
	if res.Outcome != LearningSkippedForeign {
		t.Fatalf("🔴 条目挂到对端的普通用户账号（bot_id=%d）结果 = %d，期望 LearningSkippedForeign"+
			"（ParentMissing 会把游标卡死：这种行永远不会变成机器人）", peerHuman, res.Outcome)
	}
	if res.Reason != LearningSkipBotKind {
		t.Fatalf("bot_id=%d 的 reason = %q，期望 LearningSkipBotKind —— 号段与归属两道判据"+
			"都会放行这种形态，只有 account_kind 能拦，日志必须说清是这一道",
			peerHuman, res.Reason)
	}
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("统计越权条目失败：%v", err)
	}
	if n != 0 {
		t.Fatalf("🔴 挂到普通用户账号上的条目被写进库了（%d 行）", n)
	}

	// ② 正向对照：同一个 id、同一份内容，只把 bot_id 换成**对端自己的**机器人
	//    → 必须写进去，且挂在 peerBot 名下。没有这一条，① 的"拒绝"可能只是
	//    "这条路径根本不工作"造成的假绿。
	res, err = st.UpsertRemoteLearningItem(ctx, 1, mk(peerBot))
	if err != nil || res.Outcome != LearningApplied {
		t.Fatalf("对端自己机器人的条目 Apply 结果 = (%+v, %v)，期望 LearningApplied", res, err)
	}
	// 正向对照的 reason 也必须是零值：三条拒绝用例的 reason 若都是"随手写的
	// 某个常量"，这里会把"写成功却也报了 reason"暴露出来。
	if res.Reason != LearningSkipNone {
		t.Fatalf("成功写入的 reason = %q，期望 LearningSkipNone", res.Reason)
	}
	var gotBot int64
	if err := st.pool.QueryRow(ctx,
		`SELECT bot_id FROM bot_learning_items WHERE id = $1`, id).Scan(&gotBot); err != nil {
		t.Fatalf("读回条目：%v", err)
	}
	if gotBot != peerBot {
		t.Fatalf("落库后的 bot_id = %d，期望 %d（对端自己的机器人）", gotBot, peerBot)
	}
}

// TestLearningFedNoOpUpsertIsNotReportedAsAppliedAgainstPostgres 「静默让位」
// 不等于「对调用方说写成功了」。
//
// `ON CONFLICT (id) DO UPDATE ... WHERE bot_learning_items.home_node = $13`
// 在「本地同 id 的那行归属别的节点」时是 **0 行受影响且不报错**。这时若返回
// LearningApplied，fedsync 会把它计进 applied、把 bot 记进 bots、日志打
// 「已同步 N 条」—— 而库里一个字都没写，且这个异常之后再查不出来。
//
// 造这个状态：手工插一行 id 在 1 号号段、home_node 却是 0 的行（正常写入不可能
// 产生，只能来自人工改库 —— 这正是 SQL 那道闸存在的理由）。
func TestLearningFedNoOpUpsertIsNotReportedAsAppliedAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	peerBot := insertFedBotAccount(t, st, 1, 990401)
	const id = (int64(1) << 43) | 998301
	const body = "这条在本地被手工改坏过归属。"
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO bot_learning_items
			(id, bot_id, scope, owner_user_id, kind, title_cipher, body_cipher,
			 body_sha256, body_chars, source, confidence, state, home_node, fed_seq)
		VALUES ($1,$2,'bot',NULL,'knowledge',NULL,$3,$4,$5,'admin',1,'active',0,1)`,
		id, peerBot, []byte("original-cipher"), learn.BodySHA256(body), len([]rune(body)),
	); err != nil {
		t.Fatalf("造「归属对不上号段」的脏行失败：%v", err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM bot_learning_items WHERE id = $1`, id)
	})

	res, err := st.UpsertRemoteLearningItem(ctx, 1, RemoteLearningItem{
		ID: id, BotID: peerBot, Scope: "bot", Kind: "knowledge",
		BodyCipher: []byte("attacker-cipher"), BodySHA256: learn.BodySHA256("篡改"),
		BodyChars: len([]rune("篡改")), Source: "admin", Confidence: 1,
		State: "archived", HomeNode: 1, FedSeq: 2,
	})
	if err != nil {
		t.Fatalf("守着归属不符的行不该报错（那不是故障，是让位）：%v", err)
	}
	if res.Outcome == LearningApplied {
		t.Fatal("🔴 0 行受影响却报了 LearningApplied —— 对端会显示「已同步」，" +
			"而库里一个字都没写（这类静默失败永远查不出来）")
	}
	if res.Outcome != LearningSkippedForeign {
		t.Fatalf("outcome = %d，期望 LearningSkippedForeign（归属冲突）", res.Outcome)
	}
	// 🔴 这一条是本用例存在的全部理由：no_op_upsert 与 bot_segment / bot_home /
	// bot_kind / item_home / item_segment 的 outcome 完全相同，只有 reason 能把
	// 「SQL 发出去了、0 行受影响」与「SQL 根本没发」分开 —— 前者说明对端数据与
	// 本机归属对不上（人工改库），后者说明对端在越权，处置方向完全不同。
	if res.Reason != LearningSkipNoOpUpsert {
		t.Fatalf("reason = %q，期望 LearningSkipNoOpUpsert —— 日志里与越权类拒绝"+
			"混成一团，就再也看不出「SQL 发了但 0 行」这条线索", res.Reason)
	}

	var (
		state    string
		homeNode int16
		gotBody  []byte
	)
	if err := st.pool.QueryRow(ctx,
		`SELECT state, home_node, body_cipher FROM bot_learning_items WHERE id = $1`, id,
	).Scan(&state, &homeNode, &gotBody); err != nil {
		t.Fatalf("读回脏行：%v", err)
	}
	if state != "active" || homeNode != 0 || string(gotBody) != "original-cipher" {
		t.Fatalf("脏行被改动了：state=%q home_node=%d body_cipher=%q", state, homeNode, gotBody)
	}
}
