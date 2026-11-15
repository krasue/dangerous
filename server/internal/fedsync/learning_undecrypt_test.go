package fedsync

// P0-1（v0.56.0）的用例：**「对端的学习条目解不开」必须看得见，且不能变成噪音**。
//
// 这一组特意全部**不需要真库**（与 learning_test.go 同一个理由：fedsync 的
// syncLearning 要 store + HTTP 客户端两条重资产，而这里要钉的判据都是纯逻辑）。
// 真库 + 真 HTTP 的那一半在 httpapi/learning_roundtrip_e2e_test.go 的
// phase 2（篡改 → auth）与 phase 4（两端 KEK 不同 → auth）：那两处现在会断言
// PeerResult.LearningUndecryptable，也就是说"这条链路真的会涨"是被实测过的，
// 而本文件钉的是"涨了之后说实话的方式"。
//
// 五条必被钉住的判据（逐条对应测试）：
//
//	① 稳态零日志             TestLearningUndecryptStaysQuietAcrossRounds
//	② 重放零日志             TestLearningUndecryptStaysQuietAcrossRounds（replay 段）
//	③ undecryptable⊆applied   TestLearningSyncStatsSubsetHasTeeth
//	④ 两类错误各一条 + 版本号  TestClassifyLearningBody + TestLearningSyncStatsKeyVersions
//	⑤ 去重表自己的用例         internal/warnonce/warnonce_test.go
//
// 外加两条**防假绿**：
//   - 不同的条目 / 不同的对端仍要告警（TestLearningUndecryptDistinctItemsStillWarn）
//     —— 否则"去重"退化成"全局只说一次"，上面几条依然全绿，而线上只剩第一条有日志；
//   - 这个数字真的上得去 JSON（TestPeerResultJSONCarriesUndecryptable）——
//     只在内部正确的数字等于没有。

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/qclaw/dangerous/internal/crypto"
)

// learningWarnSink 是并发安全的日志收集器。
// 用 JSON handler + 只看 Warn 以上：这样断言的"条数"就是"告警行数"，
// 不会被 Info / Debug 干扰。
type learningWarnSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *learningWarnSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *learningWarnSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *learningWarnSink) count(sub string) int {
	return strings.Count(s.text(), sub)
}

// newTestLearningUndecrypt 造一份接到 sink 上的可见性组件。
func newTestLearningUndecrypt(t *testing.T) (*learningUndecrypt, *learningWarnSink) {
	t.Helper()
	sink := &learningWarnSink{}
	log := slog.New(slog.NewJSONHandler(sink, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return newLearningUndecrypt(log), sink
}

// TestLearningUndecryptStaysQuietAcrossRounds 是 ①② 的合体用例。
//
// 第一轮：落库成功但解不开 → **一条** Warn、undecryptable 涨 1。
// 之后每一轮：holdback 把游标压回去 → 同一批条目**原样重放**，此时必须
// **零新增日志、零新增计数**。
//
// 为什么这条最重要：v0.55.0 之前那 1307 行日志的形状就是
// 「每轮重试同一条 + 每次都说」，它把真正的新问题埋掉了。P0-1 的价值一半在
// 「看得见」，另一半在「不吵」—— 只做前一半就是把 1307 换成 1307×N。
func TestLearningUndecryptStaysQuietAcrossRounds(t *testing.T) {
	u, sink := newTestLearningUndecrypt(t)
	it := wireLearningItem()

	round1 := learningSyncStats{applied: 1}
	u.observe(&round1, 1, it.BotID, it.ID, reasonAuth, 0)
	if got := sink.count("解不开"); got != 1 {
		t.Fatalf("第一轮告警 %d 条，期望 1 条 —— 解不开的条目必须看得见（原文：%s）",
			got, sink.text())
	}
	if round1.undecryptable != 1 || round1.undecryptableAuth != 1 {
		t.Fatalf("第一轮计数不对：undecryptable=%d auth=%d，期望 1/1",
			round1.undecryptable, round1.undecryptableAuth)
	}
	if round1.undecryptableKeyVersion != 0 || round1.undecryptableCipherShort != 0 {
		t.Fatalf("auth 被同时算进了别的桶：kv=%d short=%d",
			round1.undecryptableKeyVersion, round1.undecryptableCipherShort)
	}
	// 日志里必须有归因字段：只有「解不开」四个字的话，运维还得自己猜是
	// 密钥对不上、版本不认识，还是对端发了坏字节。
	for _, want := range []string{"auth", "item"} {
		if !strings.Contains(sink.text(), want) {
			t.Fatalf("告警行缺少归因字段 %q：%s", want, sink.text())
		}
	}
	// 🔴 绝不打正文 / 标题：wireLearningItem 的密文是两个字面量，
	// 一并检查（真实场景里这两个字段就是正文与标题的密文）。
	if strings.Contains(sink.text(), "body-cipher") || strings.Contains(sink.text(), "title-cipher") {
		t.Fatalf("日志里出现了密文内容：%s", sink.text())
	}

	// ② 重放：同一批条目被原样重放（holdback 之后每一轮都会这样）。
	for round := 2; round <= 6; round++ {
		replay := learningSyncStats{applied: 1}
		u.observe(&replay, 1, it.BotID, it.ID, reasonAuth, 0)
		if got := sink.count("解不开"); got != 1 {
			t.Fatalf("第 %d 轮（重放）之后告警涨到了 %d 条 —— 同一行每轮都说一次，"+
				"就是 1307 条那个形状", round, got)
		}
		if replay.undecryptable != 0 {
			t.Fatalf("第 %d 轮（重放）undecryptable 涨了 %d —— 这个数字必须是"+
				"「本轮新落库」的条数，不是尝试次数", round, replay.undecryptable)
		}
		if !replay.assertSubset() {
			t.Fatalf("第 %d 轮破坏不变式：undecryptable=%d applied=%d",
				round, replay.undecryptable, replay.applied)
		}
	}
}

// TestLearningUndecryptDistinctItemsStillWarn 是防假绿：**去重不能退化成「只说一次」**。
//
// 三种「不同」都要各说各的：
//   - 同对端不同条目（另一条也坏了）；
//   - 同条目不同对端（表按 (node,item) 去重，node 那一维也必须在 key 里）；
//   - 同一行换原因码 → **刻意不再说**（见最后一段的注释）。
func TestLearningUndecryptDistinctItemsStillWarn(t *testing.T) {
	u, sink := newTestLearningUndecrypt(t)
	it := wireLearningItem()

	st := learningSyncStats{applied: 2}
	u.observe(&st, 1, it.BotID, it.ID, reasonAuth, 0)
	u.observe(&st, 1, it.BotID, it.ID+1, reasonAuth, 0)
	if got := sink.count("解不开"); got != 2 {
		t.Fatalf("两条不同的条目只说了 %d 次，期望 2 次 —— 去重粒度写成「全局一次」了吗", got)
	}
	if st.undecryptable != 2 {
		t.Fatalf("undecryptable=%d，期望 2", st.undecryptable)
	}

	other := learningSyncStats{applied: 1}
	u.observe(&other, 2, it.BotID, it.ID, reasonKeyVersion, 7)
	if got := sink.count("解不开"); got != 3 {
		t.Fatalf("同条目来自另一个对端没被告警（共 %d 条）—— (node,item) 的 node 那一维没起作用", got)
	}
	if other.undecryptableKeyVersion != 1 {
		t.Fatalf("key_version 桶=%d，期望 1", other.undecryptableKeyVersion)
	}
	if !strings.Contains(sink.text(), "key_version") {
		t.Fatalf("未知版本号没写进日志：%s", sink.text())
	}

	// 同一行换原因：**不再说**。理由是这个门问的是「这一行我说过吗」，
	// 而不是「这个理由我说过吗」—— 一行坏数据因为密钥修好了一半而从
	// key_version 变成 auth（比如只配回了旧 KEK、新 KEK 还是错的），
	// 再说一遍对运维没有新信息，只会把「上周不是已经修好了吗」变成一次误判。
	same := learningSyncStats{applied: 1}
	u.observe(&same, 1, it.BotID, it.ID, reasonKeyVersion, 9)
	if got := sink.count("解不开"); got != 3 {
		t.Fatalf("同一 (node,item) 换了原因码又告警了一次（共 %d 条）", got)
	}
}

// TestLearningUndecryptSilentWhenReasonEmpty 验「解开了就什么都不做」。
//
// 这条看着废话，其实是稳态零日志的另一半：正常同步（几千条都能解开）时，
// 这个组件**一行都不该产出**。写漏了 `reason == ""` 的判据就会变成
// 「每次同步都刷一遍」。
func TestLearningUndecryptSilentWhenReasonEmpty(t *testing.T) {
	u, sink := newTestLearningUndecrypt(t)
	it := wireLearningItem()
	st := learningSyncStats{applied: 100}
	for i := 0; i < 100; i++ {
		u.observe(&st, 1, it.BotID, it.ID+int64(i), "", 0)
	}
	if got := sink.count("解不开"); got != 0 {
		t.Fatalf("解开了却告警了 %d 条：%s", got, sink.text())
	}
	if st.undecryptable != 0 {
		t.Fatalf("解开了却把 undecryptable 涨到了 %d", st.undecryptable)
	}
	if !st.assertSubset() {
		t.Fatal("applied=100 undecryptable=0 竟然不自洽")
	}
}

// TestLearningUndecryptNilIsLoudNotSilent 验装配漏了时的兜底语义。
//
// 如果哪天有人把兜底改成「返回 nil 且 observe 空转」，本用例会红 ——
// 而线上的现象会是「解不开又变回完全不可见」，那正是 P0-1 要消灭的状态。
func TestLearningUndecryptNilIsLoudNotSilent(t *testing.T) {
	// 这里要验的正好是"没有 logger 时也照说"，那句话会落到 slog.Default()
	// 上。为了不让 `go test` 的输出被一条预期内的告警污染（也为了证明
	// 它**真的**走了默认 logger，而不是被谁悄悄吞掉），临时把默认
	// logger 指向一个记账用的 sink，结束后恢复。
	defSink := &learningWarnSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(defSink, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// ① 直接对 nil 组件 observe：不 panic，且**仍计数**
	//    （日志走 slog.Default，这里只关心不崩 + 计数），否则装配漏了就是彻底静默。
	var nilU *learningUndecrypt
	st := learningSyncStats{applied: 1}
	nilU.observe(&st, 1, 1, 2, reasonAuth, 0)
	if st.undecryptable != 1 {
		t.Fatalf("nil 组件不计数（undecryptable=%d）—— 装配漏了就等于静默", st.undecryptable)
	}
	if got := defSink.count("解不开"); got != 1 {
		t.Fatalf("nil 组件没有落到默认 logger 上（%d 条）—— 装配漏了就等于静默", got)
	}

	// ② 零值 Syncer（缺装配）也要拿到一个可用的组件。
	bare := &Syncer{log: slog.New(slog.NewJSONHandler(&learningWarnSink{},
		&slog.HandlerOptions{Level: slog.LevelWarn}))}
	u := bare.learningUndecryptVisibility()
	if u == nil {
		t.Fatal("零值 Syncer 的兜底返回了 nil —— 装配漏了会彻底静默")
	}
	if u.seen != nil {
		t.Fatal("兜底竟然带上了去重表：那会把「装配漏了」伪装成「一切正常」")
	}
	if u.log == nil {
		t.Fatal("兜底没有接上 Syncer 的 logger")
	}

	// ③ nil Syncer 也不能 panic（learningUndecryptVisibility 永远被方法调用）。
	var nilS *Syncer
	if got := nilS.learningUndecryptVisibility(); got != nil {
		t.Fatalf("nil Syncer 应该返回 nil 组件，得到 %+v", got)
	}
}

// TestClassifyLearningBody 是 ④ 的前半：**三类**解不开各归各的。
//
// 三类的运维处置完全不同：
//
//	auth         → 核对两端 KEK（常见：换了 KEK 但只配了一端）
//	key_version  → 本机缺新版本的 KEK（对端已经轮换）
//	cipher_short → 对端写路径有 bug / 字节被截断（跟密钥无关）
//
// 全归成 auth 会让人去查密钥，而真因是对端 bug —— 那正是 v0.49.1 那次
// 事故的形状（把 402 记成 unknown，排查方向被引到网络与密钥上）。
func TestClassifyLearningBody(t *testing.T) {
	const hexKEK = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	mc, err := crypto.NewMessageCipher(hexKEK, "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败：%v", err)
	}
	const botID, itemID = int64(1)<<43 | 21, int64(1)<<43 | 31
	aad := crypto.LearnAAD(botID, itemID, "body")
	ct, err := mc.Seal([]byte("一段正文"), aad)
	if err != nil {
		t.Fatalf("Seal 失败：%v", err)
	}

	// 基线：刚封好的密文必须能解开 —— 否则下面的负例都可能是"什么都解不开"。
	if _, oerr := mc.Open(ct, aad); oerr != nil {
		t.Fatalf("刚封好的密文自己解不开：%v", oerr)
	}

	t.Run("auth_末字节被改", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		bad[len(bad)-1] ^= 0xff
		_, oerr := mc.Open(bad, aad)
		if oerr == nil {
			t.Fatal("改了一个字节还解得开 —— AEAD 没生效，下面的归因无意义")
		}
		reason, kv := classifyLearningBody(bad, oerr)
		if reason != reasonAuth {
			t.Fatalf("归因=%q，期望 %q（错误：%v）", reason, reasonAuth, oerr)
		}
		if kv != 0 {
			t.Fatalf("auth 不该带版本号，得到 %d", kv)
		}
	})

	t.Run("key_version_首字节不认识", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		const unknown = 0x7f
		bad[0] = unknown
		_, oerr := mc.Open(bad, aad)
		if oerr == nil {
			t.Fatal("版本号改了还能解开？")
		}
		reason, kv := classifyLearningBody(bad, oerr)
		if reason != reasonKeyVersion {
			t.Fatalf("归因=%q，期望 %q（错误：%v）", reason, reasonKeyVersion, oerr)
		}
		if kv != unknown {
			t.Fatalf("key_version=%d，期望 %d（版本号就在密文首字节上，不该去解析错误串）",
				kv, unknown)
		}
	})

	t.Run("cipher_short_不够一个头", func(t *testing.T) {
		short := []byte{0x01, 0x02, 0x03}
		_, oerr := mc.Open(short, aad)
		if oerr == nil {
			t.Fatal("3 字节的密文解开了？")
		}
		reason, kv := classifyLearningBody(short, oerr)
		if reason != reasonCipherShort {
			t.Fatalf("归因=%q，期望 %q（短密文与密钥无关，记成 auth 会把排查引到 KEK 上）",
				reason, reasonCipherShort)
		}
		if kv != 0 {
			t.Fatalf("短密文不该报版本号，得到 %d", kv)
		}
	})

	// 三个原因码必须互不相同：它们原样进日志的 reason 字段，
	// 一旦有两个相等，运维就再也分不清是哪一种。
	if reasonAuth == reasonKeyVersion || reasonAuth == reasonCipherShort || reasonKeyVersion == reasonCipherShort {
		t.Fatalf("原因码撞了：%q / %q / %q", reasonAuth, reasonKeyVersion, reasonCipherShort)
	}
}

// TestLearningSyncStatsKeyVersions 是 ④ 的后半：key_versions 去重、升序、有上限。
//
// 为什么要有上限：这个切片会进每一轮那一行 INFO 摘要。真出现十个以上互不相同的
// 未知版本号，那已经不是「版本对不上」而是「对端 keyring 在乱跳」，
// 多列几个数字不增加信息，只让日志变难读、变长。
func TestLearningSyncStatsKeyVersions(t *testing.T) {
	var st learningSyncStats
	// 顺序故意打乱 + 混入重复 + 混入非法值（0 / 负数）。
	for _, v := range []int{7, 3, 7, 0, -1, 9, 3, 1, 11, 13, 17, 19, 23, 29} {
		st.noteKeyVersion(v)
	}
	if got := len(st.missingKeyVersions); got != maxMissingKeyVersions {
		t.Fatalf("记了 %d 个版本号，期望上限 %d（多余的必须丢掉，否则摘要行会被撑爆）",
			got, maxMissingKeyVersions)
	}
	for i := 1; i < len(st.missingKeyVersions); i++ {
		if st.missingKeyVersions[i-1] >= st.missingKeyVersions[i] {
			t.Fatalf("版本号没去重或没升序：%v", st.missingKeyVersions)
		}
	}
	if st.missingKeyVersions[0] != 1 {
		t.Fatalf("最小的版本号是 %d，期望 1（0 与负数不该进来）", st.missingKeyVersions[0])
	}
}

// TestLearningSyncStatsSubsetHasTeeth 是 ③：把 `undecryptable <= applied`
// 写成**有牙的**断言。
//
// 只写「正常路径下成立」是不算的 —— 那样把实现改成
// `undecryptable = applied + 1` 也照样绿。所以必须给一个反例，
// 证明那条断言真的会红。
func TestLearningSyncStatsSubsetHasTeeth(t *testing.T) {
	u, _ := newTestLearningUndecrypt(t)
	it := wireLearningItem()

	// 正例：两条落库，其中一条解不开。
	ok := learningSyncStats{applied: 2}
	u.observe(&ok, 1, it.BotID, it.ID, reasonAuth, 0)
	if ok.undecryptable != 1 {
		t.Fatalf("undecryptable=%d，期望 1", ok.undecryptable)
	}
	if !ok.assertSubset() {
		t.Fatalf("undecryptable=%d applied=%d 竟然不自洽", ok.undecryptable, ok.applied)
	}

	// 反例：一个「不该出现」的读数必须被判成不自洽。
	//
	// 这不是在测一个不存在的场景，而是给那条不变式做**变异**：
	// 如果哪天有人把 undecryptable 挪到 upsert 之前去涨（挂起 / 被拒的条目
	// 也涨），真实读数就会长成这个样子 —— 面板上「解不开 300 条」里
	// 可能混着 300 条根本没落库的数据。
	broken := learningSyncStats{applied: 1, undecryptable: 2}
	if broken.assertSubset() {
		t.Fatal("undecryptable=2 > applied=1 竟然被判成自洽 —— 这条不变式没有牙，" +
			"面板上的数字随时可能自相矛盾而没人知道")
	}

	// 零值自洽（空轮次不该报错）。
	var zero learningSyncStats
	if !zero.assertSubset() {
		t.Fatal("零值不自洽")
	}
}

// TestUndecryptObserveSitsInsideAppliedBranch 钉住**位置**：计数只能在
// `case store.LearningApplied:` 分支里涨。
//
// 为什么这条必须有：observe 的三个单元用例都直接调它，所以「调用点被挪到
// upsert 之前」这种改动一条都不会红，而后果很具体 —— 挂起（parent_missing，
// 下一轮原样重来）与被拒的条目也会涨计数，于是「解不开 300 条」里可能混着
// 300 条根本没落库的数据。这与 learning_test.go 里那条「失败不推进游标」
// 的结构断言是同一个手法：有些纪律只能靠源码位置钉。
func TestUndecryptObserveSitsInsideAppliedBranch(t *testing.T) {
	src := mustReadLearningSource(t)

	appliedAt := strings.Index(src, "case store.LearningApplied:")
	if appliedAt < 0 {
		t.Fatal("找不到 LearningApplied 分支，本用例失效")
	}
	dupAt := strings.Index(src, "case store.LearningSkippedDuplicate:")
	if dupAt < 0 || dupAt < appliedAt {
		t.Fatal("找不到 LearningSkippedDuplicate 分支，本用例失效")
	}
	branch := src[appliedAt:dupAt]
	if !strings.Contains(branch, "undec.observe(") {
		t.Fatal("🔴 LearningApplied 分支里没有 observe：解不开的条目又变成不可见了，" +
			"或者它被挪到了 upsert 之前（那样挂起 / 被拒的条目也会涨计数）")
	}

	// 反向：整个循环里只允许出现**一处** observe 调用。
	if got := strings.Count(src, "undec.observe("); got != 1 {
		t.Fatalf("learning.go 里有 %d 处 observe 调用，期望恰好 1 处"+
			"（多一处就多一条不受 LearningApplied 约束的计数路径）", got)
	}
}

// TestPeerResultJSONCarriesUndecryptable 钉住「这个数字真的能被看见」。
//
// 前面的用例证明计数是对的，这条证明它**上得去** /federation/status ——
// 一个只在内部正确、却没有出口的数字等于没有（v0.52.0 的挂起计数就是为了
// 同一个理由进 RunStatus 的）。
//
// 同时钉住 omitempty：正常同步时 JSON 里不该多出一个 0 字段。
// 这不是洁癖 —— 验收脚本与前端都按「没有这个键 = 一切正常」读，
// 多一个恒为 0 的键会让「字段存在」不再意味着「有问题」。
func TestPeerResultJSONCarriesUndecryptable(t *testing.T) {
	healthy, err := json.Marshal(PeerResult{Node: "n1", Learning: 5})
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if strings.Contains(string(healthy), "learning_undecryptable") {
		t.Fatalf("一切正常时不该出现这个键（omitempty 失效）：%s", healthy)
	}

	bad, err := json.Marshal(PeerResult{Node: "n1", Learning: 5, LearningUndecryptable: 5})
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if !strings.Contains(string(bad), `"learning_undecryptable":5`) {
		t.Fatalf("解不开的条数没进 JSON —— 这个数字没有出口：%s", bad)
	}
}
