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
	"os"
	"regexp"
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

// TestUpsertRemoteLearningItemRefusesForeignBotID 跨 bot 的号段闸：
// 对端不许把条目写进**本机机器人**名下。
//
// 判据是 bot_id **也**要落在对端号段里。这条判据看起来可疑（`accounts.id` 的
// 列类型是 `BIGSERIAL`），但它成立，因为序列的起点被启动流程抬到了
// `node_id<<43`：`store.EnsureGlobalIDBase` 的白名单第一行就是
// `accounts/accounts_id_seq`（node_config.go），`main.go` 要求它在**任何业务
// 插入之前**跑。旁证：账号目录通道（fedsync/sync.go 的 validateRemote）对
// accounts.id 用同一条规则，机器人配置通道（fedsync/bots.go）对 AccountID 也是。
//
// 为什么这条必须在 store 层也成立，而不能只信 fedsync 的 validator：
//   - `UpsertRemoteLearningItem` 是 exported 的。将来加一个调用方（后台修复
//     工具 / 另一条通道 / 一次重构）不会有任何东西提醒他「要先校验 bot_id」；
//   - **INSERT 没有 WHERE** —— `WHERE home_node = $13` 只管「更新谁」，不管
//     「插在谁名下」。伪造一条 bot_id 落在本机号段的条目会被原样插进本机某台
//     机器人的知识库，之后本机改不了它（home_node 在对端），对端也不会删了
//     重发（id 相同）。症状是「B 机器人突然知道 A 的用户住址」，而所有日志都
//     显示"同步成功"。
//
// 号段闸之外还有一道**语义闸**（碰库前 `SELECT home_node, account_kind FROM
// accounts`，需要真库，见 bot_learning_fed_pg_test.go）：号段闸认「这个 id 是哪个
// 节点发的」，认不出「本地这行账号的归属被人工改过」，也认不出「这行根本不是
// 机器人」（bot_id 指向对端的普通用户账号）。三条判据互补，不是重复。
//
// 判据：bot_id 不在对端号段 → LearningSkippedForeign，且**一条 SQL 都不发**。
// 用 nil store 恰好能证明"没碰库"：闸门若漏了，代码会走到 ErrDisabled。
func TestUpsertRemoteLearningItemRefusesForeignBotID(t *testing.T) {
	ctx := context.Background()
	peer := int16(1)
	base := int64(peer) << 43
	var nilStore *Store

	// 每种都是"看起来像合法条目、只有 bot_id 不对"的形态：
	// id 在对端号段内、home_node 就是 peer —— 唯一被拒的理由只能是 bot_id。
	cases := []struct {
		name  string
		botID int64
	}{
		{"本机号段的机器人（伪造 / 库被改过的典型形态）", 7},
		{"另一个节点（n0）号段的机器人", int64(0)<<43 | 5},
		{"对端号段的上界（开区间之外）", base + (int64(1) << 43)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
				ID: base | 11, BotID: c.botID, HomeNode: peer,
			})
			if err != nil {
				t.Fatalf("bot_id=%d 应被静默拒绝（不是报错），得到 err=%v", c.botID, err)
			}
			if res.Outcome != LearningSkippedForeign {
				t.Fatalf("bot_id=%d 的结果 = %d，期望 %d（LearningSkippedForeign）"+
					"—— 放行就意味着能写进别的机器人名下", c.botID, res.Outcome,
					int(LearningSkippedForeign))
			}
		})
	}

	// 反向对照：bot_id 在对端号段内 → 必须过闸，走到 nil store → ErrDisabled。
	// 没有这一条，上面三个用例可能只是"什么入参都被拒"造成的假绿。
	res, err := nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 11, BotID: base | 12, HomeNode: peer,
	})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("对端号段内的 bot_id 应通过闸门（nil store → ErrDisabled），得到 (%+v, %v)", res, err)
	}

	// 条目 id 越界也必须拒：那是另一条判据，不要因为修 bot_id 顺手丢掉。
	res, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: 11, BotID: base | 12, HomeNode: peer,
	})
	if err != nil || res.Outcome != LearningSkippedForeign {
		t.Fatalf("号段外的条目 id 应返回 (LearningSkippedForeign, nil)，得到 (%+v, %v)", res, err)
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
		wantReason LearningSkipReason
		note       string
	}{
		{"unique_violation", &pgconn.PgError{Code: "23505"}, LearningSkippedDuplicate, true, LearningSkipDuplicate, "同内容不同 id"},
		{"foreign_key_violation", &pgconn.PgError{Code: "23503"}, LearningSkippedParentMissing, true, LearningSkipParentMissing, "账号还没落库"},
		{"check_violation", &pgconn.PgError{Code: "23514"}, LearningSkippedInvalid, true, LearningSkipCheckViolation, "脏数据"},
		{"undefined_table", &pgconn.PgError{Code: "42P01"}, LearningApplied, false, LearningSkipNone, "真故障必须上抛"},
		{"连接断开", errors.New("conn closed"), LearningApplied, false, LearningSkipNone, "真故障必须上抛"},
	}
	for _, c := range cases {
		out, reason, known := classifyLearningUpsertError(c.err)
		if known != c.wantKnown || (known && out != c.wantOut) {
			t.Fatalf("%s：得到 (outcome=%d, known=%v)，期望 (outcome=%d, known=%v) —— %s",
				c.name, out, known, c.wantOut, c.wantKnown, c.note)
		}
		// 归因口径与计数口径必须同时正确：只对 outcome 的断言看不出
		// 「23505 与 23503 被记成同一个 reason」这类错误。
		if reason != c.wantReason {
			t.Fatalf("%s：得到 reason=%q，期望 %q —— %s", c.name, reason, c.wantReason, c.note)
		}
	}
	// nil 也走同一个函数（"这条写成功了"）。
	if out, reason, known := classifyLearningUpsertError(nil); !known || out != LearningApplied ||
		reason != LearningSkipNone {
		// 期望值由常量拼进来，不写字面量：字面量会在常量改名/改值之后继续用旧名字
		// 报出「期望 LearningSkipNone」，而断言实际比的是另一个值 —— 诊断信息从此
		// 开始撒谎，且没有任何测试会因此变红。
		t.Fatalf("nil error 应返回 (%d, %q, true)，期望 (%d, %q, true)，实得 known=%v",
			int(out), string(reason), int(LearningApplied), string(LearningSkipNone), known)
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
	res, err := nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 7, BotID: base | 8, HomeNode: 0,
	})
	if err != nil || res.Outcome != LearningSkippedForeign {
		t.Fatalf("越权归属应返回 (LearningSkippedForeign, nil)，得到 (%+v, %v)", res, err)
	}

	// id 不在对端号段 → 拒绝（否则 n1 能写 n0 号段的 id，主键会撞）。
	res, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: 7, BotID: base | 8, HomeNode: peer,
	})
	if err != nil || res.Outcome != LearningSkippedForeign {
		t.Fatalf("号段外 id 应返回 (LearningSkippedForeign, nil)，得到 (%+v, %v)", res, err)
	}

	// 合法的条目 + nil store → ErrDisabled（不是 panic，也不是静默成功）。
	res, err = nilStore.UpsertRemoteLearningItem(ctx, peer, RemoteLearningItem{
		ID: base | 7, BotID: base | 8, HomeNode: peer,
	})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil store 应返回 ErrDisabled，得到 (%+v, %v)", res, err)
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

// ── 归因口径（LearningSkipReason）──
//
// 这一组钉住「日志能不能说清是哪道闸拦的」。它不会让任何功能变红 —— 正因如此，
// 退化了也没人发现：症状就是出事时日志里只有 `outcome=4`，而那正是本组要防的。
//
// 背景（为什么这件事值得一整个测试组）：Outcome 里塌进 LearningSkippedForeign 的
// 有**五**道闸加一处「静默让位」，六种情况的 outcome 一模一样。于是
// 「有人越权往本机机器人名下写知识」与「本地已有同内容、正常跳过」在日志里
// 无法区分 —— 而前者正是本项目最严重的隐私事故形态（症状：B 机器人突然知道
// A 用户的知识）。同族既有事故：v0.49.1 把上游 402「余额不足」记成
// error_class=unknown + http_status=NULL，排查被引到网络/密钥上绕了一整圈。

// learningSkipForms 是 reason → outcome 的**唯一断言表**，同时也是值域的唯一清单。
//
// 为什么用切片而不是 `map[LearningSkipReason]LearningUpsertOutcome{...}` 字面量：
// 两个常量一旦被写成同一个字符串，map 字面量会在**编译期**报 duplicate key，
// 而编译失败在现场通常被当成"别人改坏了"，看不出是"值域撞车"。切片的重复项
// 能被下面那条断言明确指出来（含"哪一个撞了哪一个"）。
// 校验时再把它转成 map —— 需要查表的地方照样是 map。
var learningSkipForms = []struct {
	reason  LearningSkipReason
	outcome LearningUpsertOutcome
	trigger string
}{
	// 成功。零值，所以 `LearningUpsertResult{Outcome: LearningApplied}` 就是"写进去了"。
	{LearningSkipNone, LearningApplied, "真写进去了（新行或覆盖更新）"},
	// ── Foreign 一族：五道闸 + 一处让位，只有 reason 能区分 ──
	{LearningSkipItemHome, LearningSkippedForeign, "条目自称的归属不是这个对端"},
	{LearningSkipItemSegment, LearningSkippedForeign, "条目 id 不在对端号段"},
	{LearningSkipBotSegment, LearningSkippedForeign, "bot_id 不在对端号段（零 RTT）"},
	{LearningSkipBotHome, LearningSkippedForeign, "查库得到 botHome != peerNode"},
	{LearningSkipBotKind, LearningSkippedForeign, "查库得到 botKind != \"bot\""},
	{LearningSkipNoOpUpsert, LearningSkippedForeign, "UPSERT 执行了但影响 0 行（静默让位）"},
	// ── Invalid 一族 ──
	{LearningSkipMalformed, LearningSkippedInvalid, "入参不成立（id / bot_id 非正数）"},
	{LearningSkipCheckViolation, LearningSkippedInvalid, "撞库里的 CHECK（23514）"},
	// ── 两种"正常时序"，处置完全不同：一个终态、一个重试 ──
	{LearningSkipDuplicate, LearningSkippedDuplicate, "本地已有同内容不同 id 的行（23505）"},
	{LearningSkipParentMissing, LearningSkippedParentMissing, "父行还没落库（23503 / ErrNoRows）"},
	// ── 历史包袱：outcome 是 Applied 却没写库 ──
	{LearningSkipNoStore, LearningApplied, "没有可用的库连接（ErrDisabled）"},
}

// skipReasonConstRe 抓 bot_learning_fed.go 里的 reason 常量声明。
//
// 直接扫源码，而不是维护第二份手抄清单：手抄清单的作用是"发现有人加了常量没加
// 用例"，而手抄清单本身也会忘（这正是这个仓库反复记录的那类失败模式）。
var skipReasonConstRe = regexp.MustCompile(
	`(?m)^\t(LearningSkip\w+)\s+LearningSkipReason\s+=\s+"([^"]*)"`)

// declaredLearningSkipReasons 返回源码里**实际声明**的全部 reason 常量（名字 → 值）。
func declaredLearningSkipReasons(t *testing.T) map[string]LearningSkipReason {
	t.Helper()
	raw, err := os.ReadFile("bot_learning_fed.go")
	if err != nil {
		t.Fatalf("读取 bot_learning_fed.go 失败：%v", err)
	}
	out := make(map[string]LearningSkipReason, 16)
	for _, m := range skipReasonConstRe.FindAllStringSubmatch(string(raw), -1) {
		out[m[1]] = LearningSkipReason(m[2])
	}
	if len(out) == 0 {
		t.Fatal("没有从 bot_learning_fed.go 里扫到任何 LearningSkipReason 常量：本用例已失效" +
			"（常量声明的写法变了，正则要跟着改）")
	}
	return out
}

// TestLearningSkipReasonIsUniqueAcrossAllForms 值域必须是一一映射。
//
// 两条断言各挡一种退化：
//  1. **一个 reason 只映射到一个 outcome**（撞值时日志再也分不清是哪道闸）；
//  2. **断言表覆盖全部已声明常量**（加了常量却没进表 = 新 reason 永远没人验，
//     而且它的 outcome 归属可能没人想过）。
//
// 为什么"唯一"值得单独一条：reason 的**全部**价值就是可区分。两个常量撞成同一个
// 字符串之后，代码照样编译、调用点照样传值、日志照样打印 —— 唯一的症状是
// 「日志看起来有序，实际上把两件事说成了一件」。
func TestLearningSkipReasonIsUniqueAcrossAllForms(t *testing.T) {
	// ① 一个 reason 只能对应一个 outcome。
	byReason := make(map[LearningSkipReason]LearningUpsertOutcome, len(learningSkipForms))
	for _, f := range learningSkipForms {
		if prev, dup := byReason[f.reason]; dup {
			t.Fatalf("🔴 reason 值 %q 被两个常量共用（前一处映射到 outcome=%d，这一处映射到 %d）："+
				"撞值之后「%s」与「%s」在日志里长得一模一样 —— reason 的全部价值就是可区分",
				string(f.reason), prev, f.outcome,
				triggerOf(f.reason, prev), f.trigger)
		}
		byReason[f.reason] = f.outcome
	}

	// ② 表必须覆盖源码里的全部 reason 常量：多一个少一个都红。
	declared := declaredLearningSkipReasons(t)
	for name, val := range declared {
		if _, ok := byReason[val]; !ok {
			t.Fatalf("🔴 源码里声明了 %s = %q，但断言表里没有它：新 reason 没有任何用例"+
				"钉住它的 outcome，等于新增了一个没人验的口径", name, string(val))
		}
	}
	if len(declared) != len(learningSkipForms) {
		t.Fatalf("源码里声明了 %d 个 reason 常量，断言表里有 %d 条 —— 数量不一致说明"+
			"有常量没进表（或有两条表项对应同一个常量）", len(declared), len(learningSkipForms))
	}

	// ③ outcome 的值域一个字都不能改：fedsync 的 switch 靠它计数
	// （applied / duplicated / pending / rejected），多一个值就落进"没人计数"的空档。
	for _, f := range learningSkipForms {
		switch f.outcome {
		case LearningApplied, LearningSkippedDuplicate, LearningSkippedParentMissing,
			LearningSkippedInvalid, LearningSkippedForeign:
		default:
			t.Fatalf("🔴 reason %q 映射到未定义的 outcome %d —— LearningUpsertOutcome 的值域"+
				"不能改（v0.52.0 踩过：新值落进没人计数的空档）", string(f.reason), f.outcome)
		}
	}
}

// triggerOf 只是给失败信息用的：找出某个 reason 值在表里的第一条说明。
func triggerOf(reason LearningSkipReason, outcome LearningUpsertOutcome) string {
	for _, f := range learningSkipForms {
		if f.reason == reason && f.outcome == outcome {
			return f.trigger
		}
	}
	return "（同值的另一条）"
}

// TestLearningSkipReasonNotEmptyOnEverySkip 跳过就必须说得出原因。
//
// 「跳过但 reason 为空」正是这次的原始缺陷：六个返回点全塌成同一个 outcome，
// 日志里只有一句话、没有一个能指方向的信息。所以这条断言的方向是
// **凡 Outcome != LearningApplied，reason 必须非空**。
//
// 反向也要钉住：Applied 只允许两种 reason —— 零值（真写了）与 no_store
// （历史包袱，见下）。若哪天出现第三种"Applied + 某 reason"，说明有个返回点
// 既说"写成了"又想解释"为什么没写"，那种自相矛盾必须在这里炸掉。
func TestLearningSkipReasonNotEmptyOnEverySkip(t *testing.T) {
	for _, f := range learningSkipForms {
		if f.outcome == LearningApplied {
			continue
		}
		if f.reason == LearningSkipNone {
			t.Fatalf("outcome=%d（跳过）却没有 reason：运维只能看到「没写进去」，"+
				"看不到是哪道闸拦的 —— %s", f.outcome, f.trigger)
		}
	}
	for _, f := range learningSkipForms {
		if f.outcome != LearningApplied {
			continue
		}
		switch f.reason {
		case LearningSkipNone:
			// 真写进去了。
		case LearningSkipNoStore:
			// 历史包袱：outcome 返回 Applied 却一个字都没写，因为
			// LearningUpsertOutcome 的值域不能改；调用方靠 err != nil（ErrDisabled）
			// 中止本轮。reason 存在的意义是"将来有人改了 ErrDisabled 的处置时，
			// 日志还能说清为什么没写" —— 否则它会静默变成"已同步"。
		default:
			t.Fatalf("reason %q 配 LearningApplied：既说写成了又解释为什么没写，"+
				"这是自相矛盾的返回值（合法的只有零值与 no_store）", string(f.reason))
		}
	}

	// 运行期对照：无库路径上的四处跳过必须各自给出**指定的** reason。
	//
	// 🔴 v0.54.0 发版前 QA 用变异实验抓到一个缺口，就在这里：这一组原来只断言
	// 「reason != 空」，不断言「等于哪个」。于是把 `malformed` 与 `item_segment`
	// 的 reason **互相对调**之后，整包 + fedsync 包全绿 —— 因为这两个常量在整个
	// 测试树里各只出现一次，且都在上面那张静态表里，从来没有作为某个调用点的
	// **期望值**出现过。
	//
	// 这就是「守卫本身没有被守卫」：静态表验的是"值域干净 + 常量都进了表"，
	// 验不了"这个返回点返回的是它自己那个常量"。所以每个 case 必须带 want。
	//
	// （有库的那几处由 bot_learning_fed_pg_test.go 逐条断言，那里能造出真状态。）
	ctx := context.Background()
	peer := int16(1)
	base := int64(peer) << 43
	var nilStore *Store
	cases := []struct {
		name string
		item RemoteLearningItem
		want LearningSkipReason
	}{
		{"malformed（id 非正数）", RemoteLearningItem{ID: 0, BotID: base | 12, HomeNode: peer}, LearningSkipMalformed},
		{"item_home", RemoteLearningItem{ID: base | 11, BotID: base | 12, HomeNode: 0}, LearningSkipItemHome},
		{"item_segment", RemoteLearningItem{ID: 11, BotID: base | 12, HomeNode: peer}, LearningSkipItemSegment},
		{"bot_segment", RemoteLearningItem{ID: base | 11, BotID: 7, HomeNode: peer}, LearningSkipBotSegment},
	}
	// 四条期望值必须互不相同：否则"每条都等于自己的期望值"这件事，在期望值
	// 本身写错（复制粘贴时两行都写成 item_segment）的情况下会一起变绿。
	wantOwner := make(map[LearningSkipReason]string, len(cases))
	for _, c := range cases {
		if c.want == LearningSkipNone {
			t.Fatalf("%s：期望 reason 不能是零值（这四条都是跳过路径，零值 = 没归因）", c.name)
		}
		if prev, dup := wantOwner[c.want]; dup {
			t.Fatalf("🔴 %s 与 %s 的期望 reason 都是 %q —— 期望值自己撞了，"+
				"那么它俩中必然有一个返回点没被钉住", c.name, prev, string(c.want))
		}
		wantOwner[c.want] = c.name
	}
	for _, c := range cases {
		res, err := nilStore.UpsertRemoteLearningItem(ctx, peer, c.item)
		if err != nil {
			t.Fatalf("%s：应被静默跳过（不是报错），得到 err=%v", c.name, err)
		}
		if res.Outcome == LearningApplied {
			t.Fatalf("%s：outcome 不能是 Applied（库里一个字都没动）", c.name)
		}
		if res.Reason != c.want {
			t.Fatalf("%s：reason = %q，期望 %q —— 返回点与常量对不上。"+
				"返回点顺序见 bot_learning_fed.go 的实际代码："+
				"Malformed → HomeNode → 条目号段 → bot 号段 → no_store",
				c.name, string(res.Reason), string(c.want))
		}
	}
}

// TestLearningSkipReasonDistinguishesThreeGates 🔴 反向对照：reason 必须真的能区分。
//
// 前两条用例只能证明"值域干净"，证明不了"它有用"。这一条拿三条**互相只差一处**
// 的输入走同一个函数，要求拿到**三个不同**的 reason：
//
//	① bot_id 落在本机号段   → bot_segment（号段闸）
//	② HomeNode 不是本对端   → item_home（归属闸）
//	③ 全部闸通过、没有库    → no_store（走到最后一步才停下）
//
// 这三条覆盖了返回值的前、中、后三段。**在这三条覆盖的那三个返回点上**，
// 若哪天有人把 reason 写成别的常量（比如顺手把 bot_segment 写成 bot_home），
// 三条里必然有两条相等，这条用例立刻炸 —— 而其它所有用例仍然是绿的。
//
// ⚠️ 这句话原来写的是「某个返回点」，那是**过头**的：它管不到这三条之外的返回点。
// 反证就在 v0.54.0 发版前 —— 把 malformed 与 item_segment 的 reason 互相对调，
// 三条里没有一条涉及它们，于是整包 + fedsync 全绿。那两处现在由
// TestLearningSkipReasonNotEmptyOnEverySkip 的运行期循环用 want 逐个钉住。
// 教训：**一条能挡住 A 的断言，不要写成"能挡住 A 到 Z"的注释。**
//
// ⚠️ 返回点顺序（照 bot_learning_fed.go 的**实际**代码，不是猜）：
//
//	Malformed → HomeNode → 条目号段 → bot 号段 → no_store → 查库 → 机器人归属
//	→ 机器人种类 → Exec → RowsAffected → classify → 真故障上抛
//
// 所以要命中某一道闸，输入必须让它**前面**的闸全部通过 —— ①的 bot_id 之所以取
// 小整数，是因为条目 id 已经落在对端号段、home_node 也等于对端；②之所以能命中
// HomeNode，是因为 id / bot_id 都是正数（过了 Malformed）。
func TestLearningSkipReasonDistinguishesThreeGates(t *testing.T) {
	ctx := context.Background()
	peer := int16(1)
	base := int64(peer) << 43
	var nilStore *Store

	cases := []struct {
		name   string
		item   RemoteLearningItem
		want   LearningSkipReason
		detail string
	}{
		{
			name: "① bot_id 落在本机号段",
			item: RemoteLearningItem{ID: base | 11, BotID: 7, HomeNode: peer},
			want: LearningSkipBotSegment,
			detail: "条目 id 与 home_node 都对，只有 bot_id 是本机号段 —— 唯一被拒的理由" +
				"只能是号段闸",
		},
		{
			name:   "② home_node 不是本对端",
			item:   RemoteLearningItem{ID: base | 11, BotID: base | 12, HomeNode: 0},
			want:   LearningSkipItemHome,
			detail: "id 与 bot_id 都过了 Malformed 与号段闸，只有归属判据能拦",
		},
		{
			name:   "③ 三道闸全过、没有库",
			item:   RemoteLearningItem{ID: base | 11, BotID: base | 12, HomeNode: peer},
			want:   LearningSkipNoStore,
			detail: "走到最后一步（s == nil）才停下 —— 它证明前两道闸确实放行了",
		},
	}

	got := make([]LearningSkipReason, 0, len(cases))
	for _, c := range cases {
		res, err := nilStore.UpsertRemoteLearningItem(ctx, peer, c.item)
		// ③ 会带 ErrDisabled（历史包袱），①② 必须不带 error。
		if c.want == LearningSkipNoStore {
			if !errors.Is(err, ErrDisabled) {
				t.Fatalf("%s：期望 ErrDisabled，得到 %v", c.name, err)
			}
		} else if err != nil {
			t.Fatalf("%s：应被静默跳过（不是报错），得到 %v", c.name, err)
		}
		if res.Reason != c.want {
			t.Fatalf("%s：reason = %q，期望 %q —— %s",
				c.name, string(res.Reason), string(c.want), c.detail)
		}
		got = append(got, res.Reason)
	}

	// 🔴 三条必须三个不同值。这一句是整条用例的重点：上面逐条比对只能保证
	// "各自等于期望值"，而期望值是我写的 —— 如果我把两个期望写成同一个，
	// 逐条比对会自作多情地一起变绿。这里用输入的真实差异去要求输出必须不同。
	if got[0] == got[1] || got[0] == got[2] || got[1] == got[2] {
		t.Fatalf("🔴 三条不同输入拿到了重复的 reason（%q / %q / %q）："+
			"reason 没起区分作用，日志里仍然是「三道闸长得一样」",
			string(got[0]), string(got[1]), string(got[2]))
	}
}
