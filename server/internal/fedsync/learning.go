// 学习条目（知识 + 记忆）的跨节点复制（v0.53.0）。
//
// ── 为什么单开一条通道，而不是塞进 syncBots 的 payload ──
// 机器人配置（profile / slot / persona）是按「台」组织的，一台机器人几十 KB，
// 所以 syncBots 的分页游标是 account_id、每轮全量。知识库不是这个量级：
// 一台机器人可以有几千条，而且**每喂一条都会变**。塞进同一个 payload 的后果
// 是「一台带三千条知识的机器人把它那一页撑到几十 MB」——整轮同步撞隧道超时，
// 而超时是整轮重来，于是这台机器人的配置也永远同步不完。
//
// ── 取舍：真增量 + 两条硬上限 ──
// 本实现按 `fed_seq` 走**真增量**（每个对端一条 learning_cursor），不是全量：
//
//	· 单页 50 条（learningPageLimit）。单条正文上限 4000 字符
//	  （learn.MaxBodyChars，与库里 body_chars 的 CHECK 同值），密文 base64
//	  之后单条约 16KB，一页 ≈ 800KB。再大就会和文章一样撞隧道超时。
//	· 每轮每对端最多 40 页（maxLearningPagesPerPeer）= **2000 条/轮**。
//	  知识库上千条时第一轮就能拉完；更多则第二轮继续拉（游标不丢，自愈）。
//	  触顶不是错误，只是一行 Warn —— 数据已经落库了，游标也已推进，
//	  没有"半份数据要对账"的问题（本通道不做删除对账，见下）。
//	· 页数上限同时是**防死循环**的上限：对端有 bug 一直回 more=true 时，
//	  没有它这个循环会空转到超时。
//
// ── 为什么不做「摘要漂移对账」 ──
// 文章 / 房间 / 目录都有一段 digest 对账（游标到顶但摘要变了 → 退回全量重拉），
// 用来发现「对端硬删了一批行」。本通道不需要：**复制从不删除**，归档是软删
// （state='archived'，行仍在目录里，而且软删本身会涨 fed_seq 通知对端）。
// 硬删只发生在账号被删（ON DELETE CASCADE），那时对端连条目一起没掉，
// 本地副本留着也不影响任何读路径（它的 bot_id 已经不在了）。
//
// ── scope='user' 的记忆也复制：这是隐私取舍，不是疏忽 ──
//  1. **复制**：这条通道搬运 `bot_learning_items` 的**全部**行，scope='bot' 的
//     知识（FAQ、政策、设定）与 scope='user' 的记忆（"他养了一只叫豆豆的猫"、
//     "他在成都工作"）一视同仁，不做过滤。
//  2. **为什么必须复制**：记忆是"机器人越来越像人"的全部依据，而它的主人会
//     换机器登录。不复制的话，「用户在 n0 被记住的事，他换到 n1 就不记得了」——
//     而这正是本项目反复踩过三次的那个坑：**一切依赖 home_node 做路由 / 授权 /
//     判断的地方，在异地登录后必然失效**。记忆若留在写它的那台机器上，
//     异地登录就等于失忆，且完全没有报错。
//  3. **代价：记忆在两台机器上各有一份拷贝**，而它可能含住址、病史、家庭关系
//     这类内容。这是本项目既定的架构权衡（目录、好友图谱、消息、角色卡全部
//     是"复制到两端"），不是这条通道新引入的 —— 边界不在"传不传"，而在
//     「传过去之后谁能读」：读路径由 `WHERE bot_id = $1`（清记忆隔离的另一半）
//     与 scope/owner 共同守着，密文只以密文形态落库，日志里绝不打正文。
//
// 🔴 后来者请勿把上面第 3 条当成"应该改成按需拉取"的理由：本项目没有
// "向对端实时查询"的通道，也没有离线可用的假设 —— 对端挂掉时机器人必须还能
// 用它已经知道的全部内容回话。
//
// ── 三条落库纪律（每一条少写一次就是一次事故）──
//  1. **失败不推进游标**：推进了等于永久跳过那批知识，现象是「有些知识在别的
//     节点上就是不存在」。唯一的例外是下面那条 holdback。
//  2. **父行缺失要 holdback，不是丢掉**：bot / owner 账号还没落库时（三条通道
//     之间有窗口），那条条目会撞 23503。如果照常推进游标，它就永远补不回来了。
//     所以游标卡在**第一条**这样的条目前一格，下一轮从那里重发。
//     （这正是 v0.29.0 那条教训的轻量版：那次是"跳过但推进游标"导致某个账号
//     永久丢失；这里不退回 0 重拉全量，只卡住那一条之前的位置。）
//  3. **内容相同但 id 不同 → 跳过并计数**：两边各自导入了同一份文档时会稳定
//     撞 bot_learning_bot_uniq / bot_learning_user_uniq（23505）。这不是错误，
//     也**不合并**（合并会丢掉一条机器的 id，而 id 是密文 AAD 的一部分）。
package fedsync

import (
	"context"
	"errors"
	"fmt"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// learningPageLimit 单页条数。50 条 ≈ 800KB 密文（估算见文件头），
	// 与 articles 的 20 篇一个量级，但这条通道每个周期都跑，所以不能更重。
	learningPageLimit = 50
	// maxLearningPagesPerPeer 是一轮里单个对端最多翻多少页（50 × 40 = 2000 条）。
	// 触顶不是错误：已落库的部分保留，游标推进到那里，下一轮接着拉。
	maxLearningPagesPerPeer = 40
)

// syncLearning 增量拉一个对端的学习条目，返回本轮的计数（见 learningSyncStats）。
//
// 出错时**不推进游标**（除 holdback 那一处刻意回退），直接返回 —— 下一轮重试。
// 与目录 / 文章同一个理由：少了半份知识比"晚一轮"糟得多。
//
// v0.56.0：返回值从「写入条数」换成 learningSyncStats。单看一个 int 分不清
// 「一条都没拉到」与「拉到了、写入成功、但本机解不开」—— 后者的现象是
// 「机器人换台机器就变笨」，而它在旧版本里的所有可见面都是正常的（见
// learning_undecrypt.go 文件头）。
func (s *Syncer) syncLearning(ctx context.Context, nodeID int16, apiBase string) (learningSyncStats, error) {
	st, err := s.store.GetPeerLearningState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return learningSyncStats{}, fmt.Errorf("读取学习条目同步进度失败：%w", err)
	}
	cursor := st.Cursor

	// holdback 是本轮结束时的游标上限：第一条「父行缺失」条目的前一格。
	// 0 号条目本身是合法的（fed_seq 从 1 起），所以 fed_seq-1 最小是 0，
	// 与"还没同步过"同义 —— 不会出现负数游标。
	var (
		holdback    int64
		hasHoldback bool
		complete    bool
	)
	// stats 是**本轮**的计数（每轮新建，跨轮不保留）。
	// 与去重表（learningUndecrypt.seen）严格分开：那张表只回答「见过了吗」，
	// 它的长度永远不代表「有多少条坏数据」。
	var stats learningSyncStats
	// undec 是本轮「解不开」的出口（计数 + 分类 + 去重告警）。
	undec := s.learningUndecryptVisibility()
	// bots 只用于日志里报「涉及几台机器人」。用 map 而不是计数器：
	// 一页 50 条多半都挂在同一台机器人身上，计数字不计数会报出"50 台"。
	bots := make(map[int64]struct{}, 4)

	for page := 0; page < maxLearningPagesPerPeer; page++ {
		p, err := s.client.FetchLearning(ctx, apiBase, cursor, learningPageLimit)
		if err != nil {
			return stats, err
		}
		if p.Realm != s.cfg.Realm {
			// 清单说同域、它自己说不是 → 清单过期或它被换过人。两种都不该继续写。
			return stats, fmt.Errorf("对端 learning 的 realm=%q 与本节点 %q 不一致",
				p.Realm, s.cfg.Realm)
		}
		if len(p.Items) == 0 {
			if p.More {
				// 空页却说还有更多：对端游标算错了。绝不能当成"本轮拉完"，
				// 只能中止并留痕（此时不保存进度，下一轮从同一个游标重试）。
				return stats, errors.New("对端返回空页但 more=true，已中止（本轮不保存进度）")
			}
			complete = true
			break
		}

		for i := range p.Items {
			w := p.Items[i]
			if verr := validateRemoteLearningItem(w, nodeID); verr != nil {
				// 单条脏数据不中止整轮：中止会让整台机器人的知识陪葬。
				// 但也不静默 —— 这条在对端看来"已同步"，而这边它不存在。
				// 🔴 只打 id 与原因，**绝不打正文 / 标题**（内容是运营方 + 真人的数据）。
				stats.rejected++
				s.log.Warn("联邦：学习条目未通过校验，已跳过",
					"node", federation.NodeIDString(nodeID),
					"bot", w.BotID, "item", w.ID, "err", verr)
				continue
			}

			// v0.56.0（P0-1）：**只试解，不改写入语义**。
			//
			// 学习条目搬的是密文、接收端不解密（store/bot_learning_fed.go 文件头），
			// 所以一份用别的 KEK 封出来的正文会静默落库：upsert 成功、游标推进、
			// 日志全绿，而召回时 PickCandidates 解不开就跳过 —— 「机器人换台机器
			// 就变笨」，没有任何东西指向密钥。这里用本机 KEK 解一次正文，
			// 解不开就留痕，但**这条照样落库**（理由见 learning_undecrypt.go 文件头）。
			//
			// 代价是每条多一次 AES-GCM 解密（正文上限 4000 字符，一页 50 条 = 50 次）。
			// 换来的是这条路径上**唯一的**运行期证据，值得。
			//
			// 没有消息密钥时**不试解**：那种情况下"每一条都解不开"是必然的，
			// 报出来只是噪音，而"没配 KEK"在启动日志里已经说过了。
			var (
				undecReason string
				undecKeyVer int
			)
			if s.cipher != nil {
				if _, oerr := s.cipher.Open(w.BodyCipher, crypto.LearnAAD(w.BotID, w.ID, "body")); oerr != nil {
					undecReason, undecKeyVer = classifyLearningBody(w.BodyCipher, oerr)
				}
			}

			res, uerr := s.store.UpsertRemoteLearningItem(ctx, nodeID, toRemoteLearningItem(w))
			if uerr != nil {
				// 真故障（连接断了 / 权限 / 表不存在）：中止且不保存进度。
				// 吞掉它等于永久丢这批条目，而现象只是"有些知识不在"。
				return stats, fmt.Errorf("写入学习条目 %d 失败：%w", w.ID, uerr)
			}
			switch res.Outcome {
			case store.LearningApplied:
				stats.applied++
				bots[w.BotID] = struct{}{}
				if undecReason != "" {
					// 只有在**真落库**之后才记账：挂起（下一轮重来）与被拒的条目
					// 涨这个数字，会让「解不开 N 条」里混着 N 条根本没落库的数据。
					undec.observe(&stats, nodeID, w.BotID, w.ID, undecReason, undecKeyVer)
				}
			case store.LearningSkippedDuplicate:
				// 本地已有同内容不同 id 的一行。正常（两边各自导入过同一份文档），
				// 游标照常推进 —— 重发一万轮也不会改变结论。
				// 这一条**不涨 undecryptable**：它不是"本轮新落库的坏数据"，
				// 本地那行能解开与否是另一件事（由读路径自己报警）。
				stats.duplicated++
			case store.LearningSkippedParentMissing:
				// 机器人或记忆主人的账号还没落库。**必须卡住游标**，否则这条永久丢失。
				stats.pending++
				if !hasHoldback {
					hasHoldback = true
					holdback = w.FedSeq - 1
					if holdback < 0 {
						holdback = 0
					}
				}
			case store.LearningSkippedInvalid, store.LearningSkippedForeign:
				// 越权归属 / 撞 CHECK。这类是安全事件或对端 bug，重试一万轮也不会好，
				// 所以游标照常推进（卡住它等于让一条脏数据冻住整个知识库），
				// 但必须留一行可归因的 Warn。
				//
				// 🔴 `reason` 是这一行日志的全部价值所在：LearningSkippedForeign
				// 底下压着五道闸（item_home / item_segment / bot_segment /
				// bot_home / bot_kind）外加「静默让位」（no_op_upsert），只打
				// outcome 的话这六种情况在日志里长得一模一样 —— 出了「B 机器人
				// 突然知道 A 用户的知识」这种事，分不清是有人越权、对端 bug，
				// 还是 UPSERT 影响 0 行（同族事故见 v0.49.1 的 error_class=unknown）。
				stats.rejected++
				s.log.Warn("联邦：对端送来的学习条目被拒绝写入",
					"node", federation.NodeIDString(nodeID),
					"bot", w.BotID, "item", w.ID,
					"outcome", int(res.Outcome), "reason", res.Reason)
			}
		}

		last := p.Items[len(p.Items)-1].FedSeq
		if last <= cursor {
			// 对端送来的条目全都 <= 游标，说明它的筛选或排序坏了 ——
			// 继续翻就是死循环。停手且不保存进度。
			return stats, fmt.Errorf("对端学习条目游标未推进（%d），已中止（本轮不保存进度）", cursor)
		}
		cursor = last
		if !p.More {
			complete = true
			break
		}
	}
	if !complete {
		// 触页数上限但还有更多。这不是失败：已落库的都在，游标也会存下来，
		// 下一轮从那里继续。留一行 Warn 让人知道"知识库很大，需要几轮"。
		s.log.Warn("联邦：学习条目本轮未拉完（到达页数上限），下一轮从游标继续",
			"node", federation.NodeIDString(nodeID), "pages", maxLearningPagesPerPeer,
			"cursor", cursor)
	}

	next := cursor
	if hasHoldback && holdback < next {
		// 卡在第一条父行缺失的条目前一格。下一轮从那里重发，
		// 一旦账号落库（目录 / 机器人配置通道补上），这条与它后面的都会写进去。
		next = holdback
		s.log.Warn("联邦：有学习条目的机器人/主人账号尚未到达，游标已卡在其前一格",
			"node", federation.NodeIDString(nodeID), "cursor", next, "pending", stats.pending)
	}
	if err := s.store.SavePeerLearningProgress(ctx, nodeID, next); err != nil {
		return stats, fmt.Errorf("保存学习条目同步进度失败：%w", err)
	}

	if stats.applied > 0 || stats.duplicated > 0 || stats.rejected > 0 || stats.undecryptable > 0 {
		// 一行摘要：几台机器人、写了几条、跳过几条（重复）、拒绝几条、游标到哪。
		// 🔴 绝不打正文 / 标题 —— 那是运营方的知识与人物的记忆，
		// 一旦进了日志就等于绕过了整个加密存储。
		//
		// v0.56.0：`undecryptable` 与它的三个细分**只在非零时**才加进这一行
		// （不开新行：日志行数是按"每轮每对端一行"设计的，多一行就多一份
		// 需要人扫的东西）。三个细分同列出来的理由是处置不同：
		// auth = 两端 KEK 不一致，key_version = 本机缺新 KEK，cipher_short = 对端 bug。
		args := []any{
			"node", federation.NodeIDString(nodeID),
			"bots", len(bots), "items", stats.applied,
			"duplicated", stats.duplicated, "rejected", stats.rejected, "cursor", next,
		}
		if stats.undecryptable > 0 {
			args = append(args,
				"undecryptable", stats.undecryptable,
				"auth", stats.undecryptableAuth,
				"key_version", stats.undecryptableKeyVersion)
			if stats.undecryptableCipherShort > 0 {
				args = append(args, "cipher_short", stats.undecryptableCipherShort)
			}
			if len(stats.missingKeyVersions) > 0 {
				args = append(args, "key_versions", stats.missingKeyVersions)
			}
		}
		s.log.Info("联邦：学习条目已同步", args...)
	}
	if !stats.assertSubset() {
		// 走到这里说明计数逻辑被改坏了（undecryptable 只能在 LearningApplied
		// 分支里涨）。不 panic：同步协程 panic 会带走整轮同步与后台循环，
		// 而这里损失只是"这个数字不可信"，必须说出来而不是憋着。
		s.log.Error("联邦：学习条目计数不自洽（undecryptable > applied），本轮这个数字不可信",
			"node", federation.NodeIDString(nodeID),
			"items", stats.applied, "undecryptable", stats.undecryptable)
	}
	return stats, nil
}

// validateRemoteLearningItem 是「这条远端条目能不能落库」的最后一道闸。
//
// 能走到这里说明签名已经验过（对端确实是清单里那台机器）。但**签名只证明
// 「是它发的」，不证明「它发的东西合法」**：一个有 bug 或已被改过的节点可以
// 送来任意归属、任意 id、任意枚举值、任意长度。逐字段校验，让坏数据在 Go 层
// 被拒，而不是撞库里的 CHECK / FK → 整条语句失败（23514 / 23503）。
//
// 这里**不判** bot 归属：`bot_id` 就是 `accounts.id`，归属的权威事实是
// `accounts.home_node`，由 store.UpsertRemoteLearningItem 的语义闸判定（并区分
// "账号还没到 → 挂起等下一轮"与"归属不符 → 永久跳过"）。两处都判就会分叉 ——
// 上一轮 fedAuthReject 与 articles 的 switch 就是现成例子。
// 也不在这里用号段推归属：号段是**部署不变量**（序列在 v0.22.0 才被抬到
// node_id<<43，之前建的账号 id 仍是小整数），拿它做准入会误杀那些账号，而报错
// 写着"不属于节点 X"，与真因（这台节点的序列没抬过）毫无关系。
//
// 反过来，owner_user_id **不能**要求在对端号段：记忆的主人是**和机器人聊天的人**，
// 他可能在第三个节点上（他的账号行由目录通道复制过来，本地存在即可）。
func validateRemoteLearningItem(w federation.WireLearningItem, peerNode int16) error {
	if w.ID <= 0 {
		return fmt.Errorf("条目 id 非法（%d）", w.ID)
	}
	base := int64(peerNode) << 43
	if w.ID < base || w.ID >= base+(int64(1)<<43) {
		return fmt.Errorf("条目 %d 不在节点 %d 的号段内", w.ID, peerNode)
	}
	if w.HomeNode != peerNode {
		return fmt.Errorf("条目 %d 自称归属 %d（越权）", w.ID, w.HomeNode)
	}
	if w.BotID <= 0 {
		return fmt.Errorf("条目 %d 的 bot_id 非法（%d）", w.ID, w.BotID)
	}

	scope := learn.Scope(w.Scope)
	if !scope.Valid() {
		return fmt.Errorf("条目 %d 的 scope %q 非法", w.ID, w.Scope)
	}
	switch scope {
	case learn.ScopeBot:
		if w.OwnerUserID != nil {
			// 知识必须无主（bot_learning_scope_ck）。带 owner 的知识落库会 23514。
			return fmt.Errorf("条目 %d 是知识却带了 owner（%d）", w.ID, *w.OwnerUserID)
		}
	case learn.ScopeUser:
		if w.OwnerUserID == nil || *w.OwnerUserID <= 0 {
			// 记忆必须有主：否则它就成了"所有人的记忆"，而库里 CHECK 也会拦。
			return fmt.Errorf("条目 %d 是记忆却没有合法的 owner", w.ID)
		}
	}
	if !learn.Kind(w.Kind).Valid() {
		return fmt.Errorf("条目 %d 的 kind %q 非法", w.ID, w.Kind)
	}
	if !learn.Source(w.Source).Valid() {
		return fmt.Errorf("条目 %d 的 source %q 非法", w.ID, w.Source)
	}
	switch learn.State(w.State) {
	case learn.StateActive, learn.StateArchived:
	default:
		return fmt.Errorf("条目 %d 的 state %q 非法", w.ID, w.State)
	}
	// body_chars 的库层 CHECK 是 1..4000，Go 侧必须同值（learn.MaxBodyChars）。
	// 越界在这里拒，而不是让它撞 23514 —— 后者会把一条不合规的数据
	// 变成"这一条写不进去"的静默失败。
	if w.BodyChars < 1 || w.BodyChars > learn.MaxBodyChars {
		return fmt.Errorf("条目 %d 的正文字符数 %d 越界（1..%d）",
			w.ID, w.BodyChars, learn.MaxBodyChars)
	}
	// 32 字节是去重键的输入。长度错了（比如把 hex 串当字节塞进来）会让
	// 这条条目永远无法参与去重 —— 表现为"同一份知识被反复喂进去"。
	if len(w.BodySHA256) != 32 {
		return fmt.Errorf("条目 %d 的 body_sha256 长度 %d ≠ 32", w.ID, len(w.BodySHA256))
	}
	if len(w.BodyCipher) == 0 {
		return fmt.Errorf("条目 %d 缺少正文密文", w.ID)
	}
	// confidence 落的是 NUMERIC(3,2) + CHECK BETWEEN 0 AND 1。
	// 越界的入参不该让整条被拒（它只影响排序权重），但也不能让它撞 23514，
	// 所以在 Go 层钳住 —— 与 learn 的 normalizeForCreate 同一个口径。
	if w.Confidence < 0 || w.Confidence > 1 {
		return fmt.Errorf("条目 %d 的置信度 %v 越界（0..1）", w.ID, w.Confidence)
	}
	if w.FedSeq <= 0 {
		// 0 号永远落在「游标 > 0」之后，对端一条都拉不到。能在增量流里出现
		// 一条 0 号行，说明源节点的写路径漏了赋号（0044 的注释写了这件事）。
		return fmt.Errorf("条目 %d 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	return nil
}

// toRemoteLearningItem 把线上格式转成 store 的行结构。
//
// 这里**没有**任何"修正式"转换（对比 toRemoteBot 清悬空指针那一段）：
// 学习条目的外键只有 bot_id 与 owner_user_id，两者都由别人保证（前者已在
// validateRemoteLearningItem 里按号段校验，后者缺失时 23503 会按
// LearningSkippedParentMissing 跳过），不需要在这里猜。
func toRemoteLearningItem(w federation.WireLearningItem) store.RemoteLearningItem {
	return store.RemoteLearningItem{
		ID:          w.ID,
		BotID:       w.BotID,
		Scope:       w.Scope,
		OwnerUserID: w.OwnerUserID,
		Kind:        w.Kind,
		TitleCipher: w.TitleCipher,
		BodyCipher:  w.BodyCipher,
		BodySHA256:  w.BodySHA256,
		BodyChars:   w.BodyChars,
		Source:      w.Source,
		Confidence:  w.Confidence,
		State:       w.State,
		HomeNode:    w.HomeNode,
		FedSeq:      w.FedSeq,
		CreatedAt:   w.CreatedAt,
		UpdatedAt:   w.UpdatedAt,
		LastUsedAt:  w.LastUsedAt,
	}
}
