package fedsync

// 本文件是「对端送来的学习条目正文解不开」这件事的**全部**可见性逻辑（v0.56.0 / P0-1）。
//
// ── 为什么需要它 ──
// 学习条目搬的是**密文，落库不解密**（见 store/bot_learning_fed.go 文件头）。
// 所以一份用别的 KEK 封出来的正文会**安安静静地落库**：upsert 成功、游标推进、
// 同步日志全绿，而本机真正要用它的那一刻（PickCandidates / Get）才解不开 ——
// 前者 `continue` 掉那一条，于是机器人在异地登录后「知道得比原来少」，
// 而两台机器的日志里一个字都没有。A-3 的 phase 4 已把这件事验成实测结论。
//
// ── 为什么不改写入语义（照旧落库、不拒收、不 continue）──
//  1. 两端 KEK 分叉时**整库都解不开**。此时拒收等于把「先同步过来、等密钥修好
//     就能读」变成「一条都不同步」，修好 KEK 之后还要再等一整轮全量。
//  2. fedsync **无法判断哪一端是对的**：它只能看见「我解不开」。把无法归因的
//     判断做成删除 / 拒绝，是本项目反复踩过的坑（v0.49.1 的 error_class=unknown
//     就是把"猜"写成了结论）。
//  3. 落库的数据本身没错 —— 错的是密钥。数据是对的，只是此刻读不出来。
//
// ── 三条口径（写错任何一条，这个数字就变成噪音）──
//  1. **计数只在「本轮新落库」时涨**：它是 applied 的**子集**，不统计尝试次数。
//     重放（holdback 把游标压回去）不会重复涨 —— 见 observe 的去重门。
//  2. **per-item 告警按 (node,item) 去重**：1307 条形状的根因是「每轮重试同一条
//     + 每次都说」，不是 per-item 日志本身。所以日志可以有，重复不行。
//  3. **绝不打正文 / 标题**：只打 node / bot / item / reason / key_version。
//     这条条目的正文是运营方的知识与真人的记忆，进了日志就等于绕过了整套加密存储。

import (
	"errors"
	"log/slog"
	"sort"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/warnonce"
)

// 「解不开」的三个原因码。它们对应 crypto.Open 的三条失败路径，
// **运维处置完全不同** —— 混成一个数字等于让人从零开始猜：
const (
	// reasonAuth 是 GCM 认证失败：两端 KEK 不一致 / 密文被搬过 / 被篡改。
	// 处置方向是「核对两端 KEK」。
	reasonAuth = "auth"
	// reasonKeyVersion 是密文版本号不在本机 keyring 里：对端已经轮换到更新的
	// KEK，而本机没跟上。处置方向是「把新 KEK 配到本机」，**不是**重建知识库。
	// 把它记成 auth 会让人去查「谁改了库」，方向完全错。
	reasonKeyVersion = "key_version"
	// reasonCipherShort 是密文不足 13 字节（版本号 1 + nonce 12），
	// 只可能是对端写路径的 bug 或密文被截断，与密钥无关。
	reasonCipherShort = "cipher_short"
)

// maxMissingKeyVersions 是摘要行里 key_versions 的上限。
//
// 有上限的理由与「页数上限」同源：这个字段会进每一轮的一行 INFO 日志。
// 真出现十个以上互不相同的未知版本号，那已经不是"版本对不上"而是
// "对端的 keyring 在乱跳"，多列几个数字不增加任何信息，只让日志变难读。
const maxMissingKeyVersions = 8

// learningSyncStats 是本轮学习条目同步的计数（v0.56.0 起带「解不开」这一维）。
//
// 为什么不再只返回一个 int：单看「写入了几条」无法区分三种完全不同的处境 ——
// 一条都没拉到（对端没数据）、拉到了但本机解不开（写入成功、读不出来）、
// 拉到了被拒（越权 / 撞 CHECK）。三者的处置分别是「等」「修密钥」「查对端」。
type learningSyncStats struct {
	// applied 是本轮真正写进库的条数（新行或被覆盖更新）。
	applied int
	// duplicated 是「本地已有同内容不同 id 的行」（23505），正常时序。
	duplicated int
	// pending 是本轮因「机器人 / 主人账号还没落库」而被挂起的条数（游标被卡住）。
	pending int
	// rejected 是本轮被拒收的条数（校验失败 / 越权 / 撞 CHECK）。
	rejected int

	// undecryptable 是本轮已落库、但**本机解不开正文**的条数。
	//
	// 🔴 它是 applied 的**子集**：这几条**照样落库了**，applied 已经把它们算进去。
	// 所以恒有 `undecryptable <= applied`（learningSyncStats.assertSubset 兜着）。
	// 它回答的问题是「几千条已同步的知识里有多少条我念不出来」，**不是**
	// 「有几条同步失败」—— 失败的那几条根本不在 applied 里（在 rejected /
	// duplicated / pending 里）。
	undecryptable int
	// undecryptableAuth 是 undecryptable 里「GCM 认证失败」的部分（两端 KEK 不同）。
	undecryptableAuth int
	// undecryptableKeyVersion 是 undecryptable 里「密文版本号不认识」的部分
	// （对端已经轮换到更新的 KEK，本机没跟上）。
	undecryptableKeyVersion int
	// undecryptableCipherShort 是 undecryptable 里「密文短于 13 字节」的部分
	// （对端写路径 bug / 字节被截断）。
	undecryptableCipherShort int
	// missingKeyVersions 是本轮遇到的未知密钥版本号：去重、升序、最多
	// maxMissingKeyVersions 个。单独列出来是因为「1 号」与「7 号」对运维是
	// 两条不同的指令（前者是旧 KEK 没配，后者是遇到了新版本）。
	missingKeyVersions []int
}

// noteKeyVersion 记一个未知的密文版本号（去重、升序、有上限）。
//
// v <= 0 一律丢弃：版本号 0 在 Seal 侧永远不产生（keyring 里最小的版本是 1），
// 它只可能来自「密文为空」或「读不到首字节」，那种情况已经有 reasonCipherShort
// 表达，再记一个 key_version=0 只会让人去找一个不存在的版本。
func (st *learningSyncStats) noteKeyVersion(v int) {
	if st == nil || v <= 0 {
		return
	}
	for _, x := range st.missingKeyVersions {
		if x == v {
			return
		}
	}
	if len(st.missingKeyVersions) >= maxMissingKeyVersions {
		return
	}
	st.missingKeyVersions = append(st.missingKeyVersions, v)
	sort.Ints(st.missingKeyVersions)
}

// assertSubset 是 `undecryptable <= applied` 这条不变式的自检。
//
// 它**不该**失败：undecryptable 只在 `case store.LearningApplied` 分支里涨。
// 所以调用方在失败时记一行 Error 而不是 panic —— 同步协程 panic 会让整轮同步
// 与后台循环一起死，而不变式即使被破坏，损失的也只是"这个数字的可信度"。
// 但也不能不说：一个自相矛盾的数字比没有这个数字更糟（v0.26.2 的教训是
// 「面板上出现不可能的数字，所有人开始不信任何数字」）。
func (st learningSyncStats) assertSubset() bool {
	return st.undecryptable <= st.applied
}

// classifyLearningBody 把「解不开」翻译成原因码 + 未知的版本号。
//
// 判据用 errors.Is 而不是字符串匹配：crypto.Open 会把底层错误包一层
// （`fmt.Errorf("%w: %v", ErrMessageAuth, err)`），字符串在不同版本里会变。
func classifyLearningBody(ct []byte, err error) (reason string, keyVersion int) {
	switch {
	case errors.Is(err, crypto.ErrMessageKeyVersion):
		// 版本号就在密文首字节 —— 不用去解析错误串（那是另一处会随
		// 上游改文案而失效的脆弱点）。
		return reasonKeyVersion, cipherVersionByte(ct)
	case errors.Is(err, crypto.ErrMessageCipherShort):
		return reasonCipherShort, 0
	default:
		// crypto.Open 只有三条失败路径（短密文 / 未知版本 / GCM 认证失败），
		// 剩下的都归 auth：它是「解不开」的兜底口径，而不是「我猜是密钥问题」。
		return reasonAuth, 0
	}
}

// cipherVersionByte 取密文首字节里的版本号。空密文返回 0（0 不是合法版本号）。
func cipherVersionByte(ct []byte) int {
	if len(ct) == 0 {
		return 0
	}
	return int(ct[0])
}

// learningUndecrypt 是「解不开」的唯一出口：计数 + 分类 + 去重告警。
//
// 为什么把这几件事收在一个类型里，而不是散在 syncLearning 的循环里：
// 三件事必须**同时**正确才不会互相抵消（涨了计数不告警 = 只在面板上有数字；
// 告警了不涨计数 = 日志与面板对不上；不去重 = 1307 条形状）。放在一起，
// 单测就能在不需要真库的情况下把这三件事一起钉住。
type learningUndecrypt struct {
	// seen 是 (node, item) 的去重门。
	//
	// 🔴 计数与告警共用这一道门，但它们**不是一个东西**：
	// 门回答「这一行我是不是第一次见」；计数回答「本轮有多少条新落库且解不开」，
	// 而每轮的 stats 是**新建**的。这张表的长度永远不参与任何指标上报。
	// 混起来的具体样子是「导出日志的人拿表的容量当'坏数据总量'」，
	// 而它在满表清空之后会神秘变小 —— 那种数字比没有更糟。
	seen *warnonce.Table
	log  *slog.Logger
}

// newLearningUndecrypt 装配一份可见性组件。log 可为 nil（回落到 slog.Default）。
func newLearningUndecrypt(log *slog.Logger) *learningUndecrypt {
	return &learningUndecrypt{seen: warnonce.New(warnonce.DefaultCapacity), log: log}
}

// observe 记录一条「已落库但解不开」的条目。
//
// 调用点只有一个：syncLearning 的 `case store.LearningApplied` 分支里。
// 这个位置本身就是"本轮新落库"的定义 —— 放到 upsert **之前**会让
// 挂起（parent_missing，下一轮还会重来）与被拒的条目也涨计数，
// 于是「解不开 3 条」里可能混着三条根本没落库的数据。
func (u *learningUndecrypt) observe(st *learningSyncStats, nodeID int16, botID, itemID int64, reason string, keyVersion int) {
	if st == nil || reason == "" {
		return
	}
	if u != nil && u.seen != nil {
		if !u.seen.First(warnonce.Key(nodeID, itemID)) {
			// 已经说过、也计过。**这里必须直接 return**：
			// holdback 把游标压回去之后，下一轮会把同一批条目原样重放；
			// 若在这里涨计数，那个数字会随"重放了几轮"变化，
			// 而它本该是"有多少条坏数据"。
			return
		}
	}
	st.undecryptable++
	switch reason {
	case reasonKeyVersion:
		st.undecryptableKeyVersion++
	case reasonCipherShort:
		st.undecryptableCipherShort++
	default:
		st.undecryptableAuth++
	}
	if keyVersion > 0 {
		st.noteKeyVersion(keyVersion)
	}

	logger := slog.Default()
	if u != nil && u.log != nil {
		logger = u.log
	}
	args := []any{
		"node", federation.NodeIDString(nodeID),
		"bot", botID, "item", itemID,
		"reason", reason,
	}
	if keyVersion > 0 {
		args = append(args, "key_version", keyVersion)
	}
	// 🔴 只打 id 与原因。这条条目的标题 / 正文是运营方与真人的数据，
	// 一旦进日志就等于绕过了整套加密存储。
	logger.Warn("联邦：学习条目正文解不开（已照常落库，召回时会被跳过）", args...)
}

// learningUndecryptVisibility 返回本机唯一的可见性组件。
//
// 为什么要有这层兜底：装配漏了（New 里少一行）的时候，如果返回 nil 且
// observe 变成空操作，「解不开」这件事就又回到静默 —— 而那正是 P0-1 要消灭的
// 状态。所以装配漏了必须**吵**：seen == nil 时不去重，一条一条说。
// 这里**不**把新建的组件写回字段：并发写 s 的字段是 data race，
// 而这条路径本来就该是一次性暴露装配问题，不需要"顺手修好"。
func (s *Syncer) learningUndecryptVisibility() *learningUndecrypt {
	if s == nil {
		return nil
	}
	if s.learningUndecrypt != nil {
		return s.learningUndecrypt
	}
	return &learningUndecrypt{log: s.log}
}
