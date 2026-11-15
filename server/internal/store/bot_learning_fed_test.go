package store

// 学习条目跨节点复制（0044 + bot_learning_fed.go）的**无库**用例。
//
// 这一组钉住三件「错了不会编译失败、也不会让任何功能测试变红」的事：
//
//  1. **接收端不许改归属**（`home_node =` 不能出现在 ON CONFLICT 的 SET 段）；
//  2. **导出只发本节点自己的行**（`home_node = $1`），否则两台机器互相回声，
//     行数一轮比一轮多；
//  3. **冲突分类要逐码正确**（23505 跳过 / 23503 挂起 / 23514 跳过 / 其余中止），
//     分类错了的后果是「一条脏数据冻住整个知识库」或「一批知识被永久跳过」。
//
// 真库的那一半在 bot_learning_fed_pg_test.go（未设 DANGEROUS_TEST_DATABASE_URL 时 skip）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestUpsertRemoteLearningItemNeverOverwritesHomeNode 🔴 接收端只能改内容列。
//
// 归属（home_node）只有归属节点能改。接收端一旦允许覆盖，一台改坏或伪造的对端
// 就能把别人的知识行改判成自己的 —— 之后那一行会跟着对端的副本一起被清掉，
// 而真正的归属节点再也导不出它（它的 home_node 变了）。
//
// learn/store.go 的本机 upsert 段同样不含这一项，两处是同一个纪律；
// 但那边是"第二次 Upsert 不改归属"，这边是"对端永远不能改归属"，必须分别断言。
func TestUpsertRemoteLearningItemNeverOverwritesHomeNode(t *testing.T) {
	const marker = "ON CONFLICT (id) DO UPDATE"
	idx := strings.Index(upsertRemoteLearningItemSQL, marker)
	if idx < 0 {
		t.Fatalf("🔴 接收端 upsert 的冲突目标必须是主键 id（否则同一条在两端的 id 会漂移，"+
			"而 id 是 LearnAAD 的输入 —— 密文从此解不开）：\n%s", upsertRemoteLearningItemSQL)
	}
	set := upsertRemoteLearningItemSQL[idx+len(marker):]
	// SET 段到 WHERE 为止（WHERE 里的 home_node 是我们**要**的守卫，见下一条断言）。
	if w := strings.Index(set, " WHERE "); w >= 0 {
		set = set[:w]
	}
	if strings.Contains(set, "home_node") {
		t.Fatalf("🔴 SET 段里出现了 home_node —— 对端可以改写归属（越权）：\n%s", set)
	}
	// 内容列必须真的被更新：只写 id 冲突不改内容的话，对端改一条知识本机永远看不到。
	for _, want := range []string{
		"body_cipher  = EXCLUDED.body_cipher",
		"body_sha256  = EXCLUDED.body_sha256",
		"state        = EXCLUDED.state",
		"fed_seq      = EXCLUDED.fed_seq",
	} {
		if !strings.Contains(set, want) {
			t.Fatalf("SET 段缺少 %q：\n%s", want, set)
		}
	}
	// last_used_at 是**本机**的使用统计，不是对端的事实。
	if strings.Contains(set, "last_used_at") {
		t.Fatalf("🔴 SET 段更新了 last_used_at —— 那是本机的使用统计，不该被对端覆盖：\n%s", set)
	}
	// 第三道闸：本地同 id 但归属别的节点时静默让位（不覆盖、不报错）。
	if !strings.Contains(upsertRemoteLearningItemSQL, "WHERE bot_learning_items.home_node = $13") {
		t.Fatalf("缺少「只更新归属等于对端那些行」的守卫：\n%s", upsertRemoteLearningItemSQL)
	}
	// 复制从不删除。
	if strings.Contains(upsertRemoteLearningItemSQL, "DELETE") {
		t.Fatal("🔴 接收端出现 DELETE：复制从不删除，归档是软删（state='archived'）")
	}
}

// TestListLearningForNodeIsScopedAndIncremental 导出只发自己的行 + 只发新行。
//
// 少了 `home_node = $1`：n0 导出 n1 复制来的知识，n1 又导出 n0 复制来的同一批，
// 两台机器互相回声 —— 行数一轮比一轮多，而 fed_seq 来回打架（谁都在覆盖）。
// 少了 `fed_seq > $2`：每一轮都把整个知识库重发一遍（几千条 × 每个周期）。
func TestListLearningForNodeIsScopedAndIncremental(t *testing.T) {
	for _, want := range []string{
		"home_node = $1",   // 只发本节点拥有的
		"fed_seq > $2",     // 增量
		"ORDER BY fed_seq", // 游标必须单调（created_at 会因时钟回拨乱序）
		"LIMIT $3",
	} {
		if !strings.Contains(listLearningForNodeSQL, want) {
			t.Fatalf("导出 SQL 缺少 %q：\n%s", want, listLearningForNodeSQL)
		}
	}
	if strings.Contains(listLearningForNodeSQL, "state = 'active'") {
		// 归档的条目**必须**发出去：它是"这条被删了"的唯一信号。
		t.Fatal("🔴 导出过滤掉了 archived 条目 —— 软删永远传不到对端，那边的机器人会继续念已删的知识")
	}
}

// TestLearningExportColumnsMatchUpsertArity 两边列数必须一致。
//
// 导出 17 列、接收端 17 个占位符 —— 少一个就是「扫描时列错位」，
// 症状是「body_chars 变成了 source、state 变成了 confidence」，
// 而库里每一条都能插进去（类型恰好兼容），最难查。
func TestLearningExportColumnsMatchUpsertArity(t *testing.T) {
	exportCols := strings.Split(strings.Join(strings.Fields(learningExportColumns), " "), ",")
	if got := len(exportCols); got != 17 {
		t.Fatalf("导出列数 = %d，期望 17：%s", got, learningExportColumns)
	}
	// 占位符最大编号就是参数个数。
	maxPlaceholder := 0
	for i := 0; i < len(upsertRemoteLearningItemSQL); i++ {
		if upsertRemoteLearningItemSQL[i] != '$' {
			continue
		}
		n := 0
		j := i + 1
		for j < len(upsertRemoteLearningItemSQL) && upsertRemoteLearningItemSQL[j] >= '0' &&
			upsertRemoteLearningItemSQL[j] <= '9' {
			n = n*10 + int(upsertRemoteLearningItemSQL[j]-'0')
			j++
		}
		if n > maxPlaceholder {
			maxPlaceholder = n
		}
	}
	if maxPlaceholder != 17 {
		t.Fatalf("接收端占位符最大编号 = %d，期望 17（与导出列数不一致会静默错位）", maxPlaceholder)
	}
}

// TestUpsertRemoteLearningItemAcceptsSmallBotIDs bot_id **不是** node<<43|seq，
// 不许拿条目 id 的号段规则去套它。
//
// 判据来自库本身：`accounts` 是 `id BIGSERIAL`（0001_init.sql:6），所以 bot_id
// 是普通小整数（55、1234…）——n0 上的 55 与 n1 上的 55 都是合法机器人。
// 而条目 id 才是 `(node_id<<43)|local_seq`（0041 文件头）。**两个 id 空间不是
// 一回事**，把它们"顺手对齐"是本项目已经发生过一次的真实缺陷：
//
//	UpsertRemoteLearningItem 与 fedsync 的 validateRemoteLearningItem 都曾用
//	`bot_id >= peerNode<<43` 校验归属。这个条件对 peerNode == 0 恒真、对任何
//	peerNode != 0 恒假 —— 于是「单节点 / 只与 n0 互联」的部署一切正常，
//	而两台以非 0 号节点互联的机器上，对端送来的**每一条**学习条目都被判越权，
//	现象是「那个节点上的知识一条都同步不过来」，日志里只有一行行 Warn。
//
// 所以这条用例钉住本包的口径：id 在对端号段内 + bot_id 是小整数 → 必须过闸
// （走到 nil store → ErrDisabled）。真正的归属判据是**那个 bot 账号的
// home_node 是不是这个对端**（需要真库，见 bot_learning_fed_pg_test.go 的
// TestLearningFedApplyRefusesForeignBotAccountAgainstPostgres）。
func TestUpsertRemoteLearningItemAcceptsSmallBotIDs(t *testing.T) {
	ctx := context.Background()
	peer := int16(1)
	base := int64(peer) << 43
	var nilStore *Store

	// 现实形态：条目 id 在 n1 号段内，bot_id 是 BIGSERIAL 给出的 55。
	out, err := nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 11, BotID: 55, HomeNode: peer,
	})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("bot_id=55（合法小整数）应通过 Go 层闸门（nil store → ErrDisabled），"+
			"得到 (outcome=%d, err=%v) —— 是否有人把 bot_id 也按号段校验了？", out, err)
	}

	// 条目 id 越界仍然必须拒：那条闸是**真的**该有（id 有节点号段语义）。
	out, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: 11, BotID: 55, HomeNode: peer,
	})
	if err != nil || out != LearningSkippedForeign {
		t.Fatalf("号段外的条目 id 应返回 (LearningSkippedForeign, nil)，得到 (%d, %v)", out, err)
	}
}

// TestClassifyLearningUpsertError 逐码钉住「跳过还是中止」。
//
// 两个方向的错都致命：
//   - 把 23505 / 23503 当成中止 → 整轮同步失败，知识库里一条都同步不过来
//     （v0.52.0 刚因为「23503 中止整轮」修过一次，同一个坑不能再踩）；
//   - 把连接错误当成"跳过" → 那批条目被永久丢掉，而日志里只有一行"跳过 N 条"。
func TestClassifyLearningUpsertError(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantOut    LearningUpsertOutcome
		wantKnown  bool
		wantReason string
	}{
		{"unique_violation", &pgconn.PgError{Code: "23505"}, LearningSkippedDuplicate, true, "同内容不同 id"},
		{"foreign_key_violation", &pgconn.PgError{Code: "23503"}, LearningSkippedParentMissing, true, "账号还没落库"},
		{"check_violation", &pgconn.PgError{Code: "23514"}, LearningSkippedInvalid, true, "脏数据"},
		{"undefined_table", &pgconn.PgError{Code: "42P01"}, LearningApplied, false, "真故障必须上抛"},
		{"连接断开", errors.New("conn closed"), LearningApplied, false, "真故障必须上抛"},
	}
	for _, c := range cases {
		out, known := classifyLearningUpsertError(c.err)
		if known != c.wantKnown || (known && out != c.wantOut) {
			t.Fatalf("%s：得到 (outcome=%d, known=%v)，期望 (outcome=%d, known=%v) —— %s",
				c.name, out, known, c.wantOut, c.wantKnown, c.wantReason)
		}
	}
	// nil 也走同一个函数（"这条写成功了"）。
	if out, known := classifyLearningUpsertError(nil); !known || out != LearningApplied {
		t.Fatalf("nil error 应返回 (LearningApplied, true)，得到 (%d, %v)", out, known)
	}
}

// TestUpsertRemoteLearningItemGuardsWithoutDB 归属 / 号段两道闸在**碰库之前**就要拦住。
//
// 这一组不需要数据库：它的价值是证明「越权的条目根本不会产生一条 SQL」。
// 归属判定若只写在 SQL 里，一旦哪天 SQL 被改坏，没有任何 Go 层的证据能发现。
func TestUpsertRemoteLearningItemGuardsWithoutDB(t *testing.T) {
	ctx := context.Background()
	peer := int16(1)
	base := int64(peer) << 43
	// nil store：所有方法都要安全降级（无 DB 运行模式）。
	var nilStore *Store

	// 归属不是这个对端 → 拒绝，且不碰库。
	out, err := nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 7, BotID: base | 8, HomeNode: 0,
	})
	if err != nil || out != LearningSkippedForeign {
		t.Fatalf("越权归属应返回 (LearningSkippedForeign, nil)，得到 (%d, %v)", out, err)
	}

	// id 不在对端号段 → 拒绝（否则 n1 能写 n0 号段的 id，主键会撞）。
	out, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: 7, BotID: base | 8, HomeNode: peer,
	})
	if err != nil || out != LearningSkippedForeign {
		t.Fatalf("号段外 id 应返回 (LearningSkippedForeign, nil)，得到 (%d, %v)", out, err)
	}

	// 合法的条目 + nil store → ErrDisabled（不是 panic，也不是静默成功）。
	out, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 7, BotID: base | 8, HomeNode: peer,
	})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil store 应返回 ErrDisabled，得到 (%d, %v)", out, err)
	}

	// 游标读写同样要安全降级。
	if _, err := nilStore.GetPeerLearningState(ctx, peer); !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil store 的 GetPeerLearningState 应返回 ErrDisabled，得到 %v", err)
	}
	if err := nilStore.SavePeerLearningProgress(ctx, peer, 3); !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil store 的 SavePeerLearningProgress 应返回 ErrDisabled，得到 %v", err)
	}
	if _, _, _, err := nilStore.ListLearningForNode(ctx, 0, 0, 10); !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil store 的 ListLearningForNode 应返回 ErrDisabled，得到 %v", err)
	}
}
