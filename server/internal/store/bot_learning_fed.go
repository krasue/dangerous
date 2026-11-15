// 学习条目的跨节点复制（v0.53.0）。
//
// 为什么需要它：知识库与记忆都在 bot_learning_items 里，而这张表从来没有被
// 复制过。于是「机器人在哪台机器上」决定「它知道什么」—— 人在 n1 私聊一台
// 住在 n0 的机器人，n1 的运行时 PickCandidates 查的是本地表，一条都没有，
// 机器人照样回话、语气正常，但什么都不知道，两边日志全绿。
//
// 三条落库规则，每一条少写一次就是一次事故：
//
//  1. **`home_node` 只由归属节点写。** 接收端的 ON CONFLICT 段刻意**不含**
//     `home_node = EXCLUDED.home_node`：归属只有归属节点能改（与 bot_personas
//     不同 —— 那里因为要"整台机器人跟着走"而允许覆盖，这里不需要，也不该）。
//     少了这条纪律，一台改坏的对端就能把别人的知识行改判成自己的，之后
//     那一行会跟着对端的副本一起被清掉。
//  2. **冲突不是错误，是两个计数。** 内容相同但 id 不同（两边各自导入了同一份
//     文档）会撞 bot_learning_bot_uniq / bot_learning_user_uniq（23505）；
//     机器人账号还没落库会撞外键（23503）。两者都必须**跳过并计数**，
//     绝不能让整个同步轮次失败 —— v0.52.0 刚因为「23503 中止整轮」修过一次。
//  3. **复制从不删除。** 归档（state='archived'）的条目照原样复制，对端落库后
//     同样 archived：运行时召回（PickCandidates 的 `state='active'`）取不到它，
//     这就够了。物理删除不同步 —— 硬删的行没有任何信号能表达"它没了"，
//     而"复制从不删除"是本项目既定的纪律（见 0035 的墓碑设计）。
//
// 关于密文：**原样搬运，不解密也不重新加密**。两端共享同一把消息 KEK，
// 且 LearnAAD 只绑 `learn:<bot_id>:<item_id>:<field>`、不含节点号 ——
// 所以同一份 body_cipher 在两端都能解开。这与文章 / 朋友圈相反（那两条搬的是
// 明文，由接收端用自己的 KEK 重加密），差别的原因是：学习条目的 AAD 里没有
// 任何节点相关的东西，而"重新加密"会多一处必须两端同时正确的密钥路径。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RemoteLearningItem 是 bot_learning_items 的一行（跨节点格式，**含密文，不解密**）。
//
// Scope / Kind / Source / State 用的是 string 而不是 learn 包的具名类型：
// 本包不依赖 internal/bot/learn（那会把 store 拉进一条它不需要的依赖边），
// 合法性由 fedsync 的 validateRemoteLearningItem 在 Go 层逐字段校验，
// 库层的 CHECK 只是最后一道闸。
type RemoteLearningItem struct {
	ID          int64
	BotID       int64
	Scope       string
	OwnerUserID *int64
	Kind        string
	TitleCipher []byte
	BodyCipher  []byte
	BodySHA256  []byte
	BodyChars   int
	Source      string
	Confidence  float64
	State       string
	HomeNode    int16
	FedSeq      int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
	LastUsedAt  *time.Time
}

// ── 导出侧（归属节点 → 镜像节点）──

// learningExportColumns 与 UpsertRemoteLearningItem 的参数顺序**逐列一致**，
// 改一处就要改两处（下面有单测钉住"两边列数相同"）。
const learningExportColumns = `id, bot_id, scope, owner_user_id, kind,
	title_cipher, body_cipher, body_sha256, body_chars, source, confidence, state,
	home_node, fed_seq, created_at, updated_at, last_used_at`

// listLearningForNodeSQL 的 `home_node = $1` 是「只导出自己的」那条线。
//
// 少了它，每个节点都会把**从对端复制来的副本**再吐回去：n0 导出 n1 复制来的
// 知识，n1 又导出 n0 复制来的同一批 —— 两台机器互相回声，行数一轮比一轮多，
// 而 fed_seq 会来回打架（谁都不是权威，谁都在覆盖）。
//
// `fed_seq > $2` 是增量：0 表示全量第一页。回填在 0044 的 B 段做，
// 所以现网的历史条目也有号（否则它们永远进不了这条流）。
//
// ORDER BY fed_seq 而不是 created_at：游标必须单调，而 created_at 会因为
// 时钟回拨 / 批量导入而乱序 —— 那会让「翻到第 2 页时游标退回去」，
// 表现为同一批条目每轮重发。
const listLearningForNodeSQL = `
		SELECT ` + learningExportColumns + `
		  FROM bot_learning_items
		 WHERE home_node = $1 AND fed_seq > $2
		 ORDER BY fed_seq
		 LIMIT $3`

// ListLearningForNode 增量导出一页本节点自己拥有的学习条目。
//
// 返回 (本页条目, 新游标, 是否还有更多)。more 由「是否还有下一条」判定，
// 不看 len == limit —— 正好整除时前者才不会误报"还有更多"（那会让接收端
// 多拉一页空数据，而空页 + more=true 会被当成对端游标坏了，整轮放弃）。
//
// limit 上限 200：一页 200 条 × 每条最长 4000 字符（≈12KB 明文）≈ 3MB 密文
// （base64 之后还要 ×1.33）。隧道上那是已经偏重的一口，服务端不许再放大。
func (s *Store) ListLearningForNode(ctx context.Context, homeNode int16, since int64, limit int) ([]RemoteLearningItem, int64, bool, error) {
	out := make([]RemoteLearningItem, 0, 16)
	if s == nil || s.pool == nil {
		return out, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// 多取一条只为了回答"还有没有下一页"，返回前会丢掉。
	rows, err := s.pool.Query(ctx, listLearningForNodeSQL, homeNode, since, limit+1)
	if err != nil {
		return out, since, false, fmt.Errorf("list learning for node: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var it RemoteLearningItem
		if err := rows.Scan(&it.ID, &it.BotID, &it.Scope, &it.OwnerUserID, &it.Kind,
			&it.TitleCipher, &it.BodyCipher, &it.BodySHA256, &it.BodyChars,
			&it.Source, &it.Confidence, &it.State, &it.HomeNode, &it.FedSeq,
			&it.CreatedAt, &it.UpdatedAt, &it.LastUsedAt); err != nil {
			return out, since, false, fmt.Errorf("scan learning item: %w", err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return out, since, false, fmt.Errorf("iterate learning items: %w", err)
	}

	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	cursor := since
	if n := len(out); n > 0 {
		cursor = out[n-1].FedSeq
	}
	return out, cursor, more, nil
}

// ── 接收侧（镜像节点落库）──

// LearningUpsertOutcome 描述一次远端条目写入的结果。
//
// 单独区分五种，是因为该报的日志级别与后续动作完全不同：
//   - Duplicate / ParentMissing 是**正常时序**（下一轮会好，或本来就不用管），
//   - Invalid / Foreign 是**安全事件或对端 bug**（必须留一行可归因的 Warn），
//   - 其余错误（连接断了）才是真故障，必须中止本轮。
//
// 糊成一个 bool 就只能靠猜，而猜错的代价是"某台机器人的知识永远少几条"。
type LearningUpsertOutcome int

const (
	// LearningApplied 表示这一条写进去了（新行或覆盖更新）。
	LearningApplied LearningUpsertOutcome = iota
	// LearningSkippedDuplicate 表示本地已有**同内容不同 id**的行（23505）。
	// 不是故障：两边各自导入了同一份文档时会稳定出现。
	LearningSkippedDuplicate
	// LearningSkippedParentMissing 表示 bot 或 owner 账号还没落库（23503）。
	// 目录 / 机器人配置与学习条目是三条通道，中间有窗口，下一轮就补上。
	LearningSkippedParentMissing
	// LearningSkippedInvalid 表示撞了库里的 CHECK（23514）。
	// 理论上不该出现（fedsync 已经在 Go 层逐字段校验），但它一旦出现，
	// 唯一正确的处置是跳过这一条 —— 让整轮失败等于「一条脏数据冻住整个知识库」。
	LearningSkippedInvalid
	// LearningSkippedForeign 表示这一条的归属不是这个对端（越权），拒绝写入。
	LearningSkippedForeign
)

// LearningSkipReason 是「为什么没写进去」的归因口径 —— **只进日志，不参与计数**。
//
// 为什么必须单独有一维：Outcome 里塌进 LearningSkippedForeign 的有**五条**判据
// （条目归属 / 条目号段 / 机器人号段 / 机器人归属 / 机器人种类），再加一处
// 「静默让位」（UPSERT 影响 0 行）。日志只打 outcome 时这六种情况长得一模一样，
// 于是「被安全闸拦下（可能有人越权）」与「23505 正常跳过」在日志里无法区分。
// 真出事时的症状是「B 机器人突然知道 A 用户的知识」，而排查者面对的是
// 一行行 outcome=4 —— 日志无法归因，就是对运维者撒谎的一种。
// （同族事故：v0.49.1 把上游 402「余额不足」记成 error_class=unknown +
// http_status=NULL，把排查整整引到网络与密钥上绕了一圈。）
//
// 用 **string 型**而不是再定义一套 int 枚举（对齐本包 search.go 的
// `type SearchChannel string` 先例）：
//   - 日志直接打，不需要 String() 方法 —— 少一个「加了枚举忘写 String()」的坑，
//     那种坑的表现是日志里出现 `reason=4`，等于没写；
//   - 值域与 LearningUpsertOutcome **完全分开**，新增一个 reason 不会碰到
//     fedsync 的计数 switch（v0.52.0 踩过：新增 outcome 值落进"没人计数"的空档）。
type LearningSkipReason string

const (
	// LearningSkipNone 表示真写进去了。取零值，所以
	// `LearningUpsertResult{Outcome: LearningApplied}` 读起来就是对的。
	LearningSkipNone LearningSkipReason = ""
	// LearningSkipItemHome 表示条目自称的归属（it.HomeNode）不是这个对端。
	LearningSkipItemHome LearningSkipReason = "item_home"
	// LearningSkipItemSegment 表示条目 id 不在对端的号段里。
	LearningSkipItemSegment LearningSkipReason = "item_segment"
	// LearningSkipBotSegment 表示 bot_id 不在对端号段里（一次比较就判掉，不发 SQL）。
	LearningSkipBotSegment LearningSkipReason = "bot_segment"
	// LearningSkipBotHome 表示库里那行账号的 home_node 不是这个对端 ——
	// 号段对得上、归属被人工改过，只有查库才知道。
	LearningSkipBotHome LearningSkipReason = "bot_home"
	// LearningSkipBotKind 表示 bot_id 指向的账号不是机器人（account_kind != 'bot'）。
	// 这条**不会**自愈，所以是终态拒绝而不是挂起（见函数内注释）。
	LearningSkipBotKind LearningSkipReason = "bot_kind"
	// LearningSkipNoOpUpsert 表示 UPSERT 一行都没写（RowsAffected = 0），
	// 即「静默让位」：本地同 id 的那行归属别的节点。
	LearningSkipNoOpUpsert LearningSkipReason = "no_op_upsert"
	// LearningSkipMalformed 表示入参本身不成立（id 或 bot_id 非正数）。
	LearningSkipMalformed LearningSkipReason = "malformed"
	// LearningSkipCheckViolation 表示撞了库里的 CHECK（PG 23514）。
	LearningSkipCheckViolation LearningSkipReason = "check_violation"
	// LearningSkipDuplicate 表示本地已有同内容不同 id 的行（PG 23505，正常时序）。
	LearningSkipDuplicate LearningSkipReason = "duplicate"
	// LearningSkipParentMissing 表示 bot / owner 账号还没落库
	// （PG 23503，或 accounts 里查不到这位 bot）—— 下一轮会好，游标要挂住。
	LearningSkipParentMissing LearningSkipReason = "parent_missing"
	// LearningSkipNoStore 表示没有可用的库连接（无 DB 运行模式）。
	// 见调用点：这是唯一一个 «Outcome 是 Applied 却没写库» 的 reason（历史包袱）。
	LearningSkipNoStore LearningSkipReason = "no_store"
)

// LearningUpsertResult 是「写没写成」+「没写成的原因」两维。
//
// 分两维而不是塞进一个枚举：
//   - Outcome 是**计数口径** —— fedsync 的 switch 靠它累加
//     applied / duplicated / pending / rejected，值域不能动；
//   - Reason 是**归因口径** —— 只进日志，加值不需要任何调用方跟着改。
//
// 用结构体而不是三返回值：零值可读（`{Outcome: LearningApplied}` 就是"成功了"），
// 且将来要加第三维时不用再动一次签名与全部调用点。
type LearningUpsertResult struct {
	Outcome LearningUpsertOutcome
	Reason  LearningSkipReason
}

// upsertRemoteLearningItemSQL 是 bot_learning_items 的唯一写语句（接收侧）。
//
// 冲突目标是**主键 id**，不是两条去重索引：复制要保持 id 与源节点一致
// （LearnAAD 里含 item_id，id 一变密文就永远解不开）。
//
// 🔴 这里**没有** `home_node = EXCLUDED.home_node`，这是刻意的：
//
//	归属只有归属节点能改。接收端一旦允许改归属，一台改坏或伪造的对端就能把
//	别人的知识行改判成自己的 —— 之后那一行会跟着对端的副本一起被对账清掉，
//	而本地真正的归属节点再也导不出它（它的 home_node 变了）。
//	learn/store.go 的本机 upsert 段同样不含这一项，两处是同一个纪律。
//
// 🔴 也没有 `last_used_at`：那是**本机**的使用统计（这条知识在本机被召回过几次、
// 什么时候），不是对端的事实。搬过去只会让镜像上出现一个自己从没产生过的读数。
//
// `WHERE bot_learning_items.home_node = $13` 是第三道闸（前两道是 fedsync 的
// validateRemoteLearningItem 与本函数的入参检查）：万一本地真有一行同 id 但
// 归属别的节点（比如库被手工改过），这条 upsert 会**什么都不做**而不是覆盖它。
// 条件不成立时 PG 不报错、RowsAffected=0 —— 这是我们要的"静默让位"。
//
// 但"静默"只是说**不当错误、不中止本轮**，不等于"对调用方说写成功了"：
// UpsertRemoteLearningItem 看到 RowsAffected=0 会返回 LearningSkippedForeign
// （reason = no_op_upsert），让 fedsync 把它计入 rejected 并留一行可归因的 Warn
// （见函数内注释）。
//
// ── 关于 `bot_id = EXCLUDED.bot_id`：唯一一个"归属类"赋值，与 home_node 相反 ──
//
// 看起来它该和 home_node 同级（都别让对端改），但两条判据都指向"保留"：
//
//	① **能落到这里的行本来就是对端的**。条目 id 与 bot_id **都**有节点号段语义：
//	   条目 id 是 `(node_id<<43)|seq`（0041 文件头），而 bot_id 就是
//	   `accounts.id`，accounts 同样在这套全局 ID 里 —— `store.EnsureGlobalIDBase`
//	   的白名单第一行就是 `accounts/accounts_id_seq`（store.EnsureGlobalIDBase 的
//	   targets 列表，判据是"这个 id 会不会出现在发给别的节点的数据里"），main.go 在
//	   **任何业务插入之前**把它抬到 `node_id<<43`（main.go 里「2) 全局 ID 基座」
//	   那一步是调用点，顺序纪律写在同文件顶部的启动步骤注释里）。所以 n1 上新建的
//	   机器人，id 一定 ≥ 1<<43；而 id 落在 n1 却归属别处的账号，连目录通道都
//	   进不来（fedsync/sync.go 的 validateRemote 对 accounts.id 用同一条号段规则，
//	   机器人通道 fedsync/bots.go 的 validateRemoteBot 对 AccountID 也是）。
//	   于是本函数有两道归属闸，判据不同、覆盖面也不同：
//	   **号段闸**（下面的 `it.BotID < base`）—— 免费、零 RTT，与上面三处既有
//	   校验同一条规则；**语义闸**（碰库前的 `SELECT home_node FROM accounts`）——
//	   能抓到号段闸抓不到的形态：本地那行账号的归属被人工改过（号段仍在对端、
//	   home_node 却已是本机）。再加上 SQL 的 `WHERE home_node = $13` 要求被更新的
//	   行归属对端，这一行就是对端自己的数据，对端对它的全部内容字段（含"挂在
//	   哪个机器人名下"）都是权威。
//	   它**无法**把一条记忆挪进本机的机器人名下：那需要一个 home_node 是本机的
//	   bot 账号，而本机机器人的 id 在本机号段，号段闸与归属闸都会拒。
//	② **删掉它会让"本机的 bot_id 错了"变成不可修复**。错值只可能来自更早版本的
//	   写入或人工改库；对端每一轮都会带正确值来，保留这一项就是自愈路径。
//	   删掉等于把错误永久锁在镜像上 —— 而且没人能修：本机不能再写这条
//	   （home_node 在别处），对端也不会"删了重发"（id 相同）。
//
// 代价如实记下：对端若真把它的条目从 A 机器人挪到 B 机器人名下，镜像会跟着挪。
// 那是它自己的数据（A、B 同属一个对端节点），而"跟着挪"才是**忠实镜像**：
// 不跟的话，镜像上 A 会继续念一条源端已经挪走的内容，且源端永远修不回来
// （id 相同、home_node 在别处）。而「bot 之间不通用」这条需求的边界在**召回时**
// （读路径的 `WHERE bot_id = $1`），不在复制通道上 —— 复制通道如果过滤 bot，
// 反而会出现"某台机器人的知识少了几条，而没人知道少的是哪几条"。
const upsertRemoteLearningItemSQL = `
		INSERT INTO bot_learning_items
			(id, bot_id, scope, owner_user_id, kind, title_cipher, body_cipher,
			 body_sha256, body_chars, source, confidence, state, home_node, fed_seq,
			 created_at, updated_at, last_used_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (id) DO UPDATE SET
			bot_id       = EXCLUDED.bot_id,
			scope        = EXCLUDED.scope,
			owner_user_id = EXCLUDED.owner_user_id,
			kind         = EXCLUDED.kind,
			title_cipher = EXCLUDED.title_cipher,
			body_cipher  = EXCLUDED.body_cipher,
			body_sha256  = EXCLUDED.body_sha256,
			body_chars   = EXCLUDED.body_chars,
			source       = EXCLUDED.source,
			confidence   = EXCLUDED.confidence,
			state        = EXCLUDED.state,
			fed_seq      = EXCLUDED.fed_seq,
			updated_at   = EXCLUDED.updated_at
		 WHERE bot_learning_items.home_node = $13`

// UpsertRemoteLearningItem 把对端的一条学习条目写成本地副本。
//
// 返回 LearningApplied 之外的值时**库里一个字都没动**：调用方只应计数并继续，
// 不该把整轮同步判失败 —— 一条脏数据不值得让整台机器人的知识陪葬。
//
// 第二维 Reason 说明"具体是哪道闸拦的"，只进日志：Outcome 是计数口径（fedsync 的
// switch 依赖它的值域），Reason 是归因口径。两者不可互相替代 —— 六个返回点共用
// LearningSkippedForeign 与 LearningSkippedInvalid，只看 Outcome 分不出是越权、
// 是对端 bug、还是"静默让位"。
//
// 为什么不做事务、一条一条 Exec：整页放进一个事务的话，任何一条的 23505 /
// 23503 都会把整页一起回滚，于是「本地已有一条同内容」就会变成「这一页的知识
// 全都没同步」。单条语句天然隔离，代价只是多几个网络往返（一页 50 条）。
func (s *Store) UpsertRemoteLearningItem(ctx context.Context, peerNode int16, it RemoteLearningItem) (LearningUpsertResult, error) {
	if it.ID <= 0 || it.BotID <= 0 {
		return LearningUpsertResult{Outcome: LearningSkippedInvalid, Reason: LearningSkipMalformed}, nil
	}
	if it.HomeNode != peerNode {
		// 越权：这一条自称归属别的节点。调用方（fedsync）已经拦过一道，
		// 这里是第二道 —— 归属判定不该只有一个入口。
		return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipItemHome}, nil
	}
	base := int64(peerNode) << 43
	if it.ID < base || it.ID >= base+(int64(1)<<43) {
		return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipItemSegment}, nil
	}
	// 🔴 bot_id 与条目 id **同属一套全局 ID**，所以也必须在**对端号段**里。
	//
	// 为什么这条容易写错（我自己在这里绕过一次弯，把结论记下来）：
	// `accounts.id` 的列类型是 `BIGSERIAL`（0001_init.sql 的 CREATE TABLE accounts
	// 第一列），看起来就是普通自增小整数；但序列的**起点**被启动流程抬到了
	// `node_id<<43`（store.EnsureGlobalIDBase 的目标列表第一行就是
	// accounts/accounts_id_seq；main.go 的启动步骤注释「2) EnsureGlobalIDBase
	// 再抬序列」写着它「必须在**任何业务插入之前**」）。
	// 也就是说 BIGSERIAL 只说明号是谁发的，不说明号从哪开始。
	// 旁证三条：账号目录通道 validateRemote 对 accounts.id 用同一条号段规则
	// （fedsync/sync.go）、机器人配置通道对 AccountID 也是（fedsync/bots.go 的
	// validateRemoteBot）、
	// CHANGELOG 的全局 ID 方案明说「只抬 accounts / messages / rooms 三张表 ——
	// 只有它们的 id 会被别的节点引用」。
	//
	// ⚠️ 这里原来写的是具体行号（`0001_init.sql:6`、`main.go:133-135`）。改成按
	// 符号指的是因为 CHANGELOG 已经记过这条教训：**改别人的注释也会让行号漂移**，
	// 而这种引用失效时不会有任何测试变红。
	//
	// 为什么必须有这一道，而不是只信下面那道 `SELECT home_node FROM accounts`：
	//   · `UpsertRemoteLearningItem` 是 exported 的。将来任何新调用方（后台修复
	//     工具 / 另一条通道 / 一次重构）都不会被提醒"要先校验 bot_id"；
	//   · **INSERT 没有 WHERE** —— `WHERE home_node = $13` 只管"更新谁"，不管
	//     "插在谁名下"。伪造一条 bot_id 落在本机号段的条目，会被原样插进本机
	//     某台机器人的知识库；一旦落库就不可逆（本机不能改它，home_node 在对端；
	//     对端也不会"删了重发"，id 相同），症状是"B 机器人突然知道 A 的用户的
	//     住址"，而所有日志都显示"同步成功"。
	//   · 它是零成本的：一次比较，不发 SQL，挡在最前面。
	//
	// **顺序也不能反**：号段闸必须在语义闸**之前**，这不是风格问题而是正确性问题。
	// 若先查库：一条 bot_id 号段不对、本地又没有这行账号的条目会走
	// `pgx.ErrNoRows → ParentMissing`，而 ParentMissing 在 fedsync 那里是
	// **卡住游标**（holdback 到 `fedSeq-1`，下一轮重试）—— 可那行账号永远不会到
	// （目录通道的 validateRemote 已经拒过它一次），于是游标永久钉在这一条上，
	// 这台对端后续**所有**条目都同步不过来，日志里只有一行行「待补 N 条」。
	// 号段闸先判 Foreign，走的是"计入 rejected、游标照常推进"。
	// 一句话：**「永久缺失的父行」必须判成终态拒绝，不能判成可重试的挂起。**
	//
	// 已知误杀面（不是缺陷，是边界，必须写在代码里而不是只在交接里）：
	// v0.22.0 才引入 `EnsureGlobalIDBase` 抬水位，**在那之前建的账号 id 仍是
	// 小整数**。这类账号若被提升成机器人，它的知识会在镜像端被判 Foreign ——
	// 永久跳过，不报错、不卡通道，症状是"这台机器人的知识一条都同步不过来，
	// 没人知道为什么"。
	// 现有部署是否踩到，由 QA 的真库查询裁定。
	//
	// 🔴 旧判据 `min(id) >= (home_node::bigint << 43)` 有**两个**缺陷，两端生产库
	// 复核后已弃用（留在这里是为了让后来者知道它为什么被换掉）：
	//   1. **恒真**：`home_node = 0` 时右边是 0，任何正整数都 ≥ 0 —— 而 0 号节点
	//      是唯一有机器人的那台（id=472），等于这一行什么都没测；
	//   2. **只查下界**：`min(id)` 看不见高于上界的越界（`id = base + 2^43`
	//      不改变 min），而号段闸查的恰恰是**上下两端**。
	//
	// 换成下面两段。第一段是**已知答案样本**，必须放在前面：谓词本身要先被验一次，
	// 再用它去验数据 —— 没有它，「out_of_range 全 false」与「谓词写反了（或
	// 恒真）」看起来完全一样，而这个项目的判据坑已经踩过不止一次。
	//
	//	-- 已知答案样本：两行 false、一行 true（true 那行是越界，必须被抓到）
	//	WITH v(home_node, id) AS (
	//	  VALUES (0::smallint,        1::bigint),   -- false
	//	         (0::smallint,      472::bigint),   -- false
	//	         (1::smallint, (1::bigint<<43)),    -- false（恰好在下界）
	//	         (1::smallint,        1::bigint)    -- true （越界）
	//	)
	//	SELECT home_node, id,
	//	       id <  (home_node::bigint << 43)
	//	    OR id >= (home_node::bigint << 43) + (1::bigint << 43) AS out_of_range
	//	  FROM v;
	//
	//	-- 生产判据（逐行、带上下界）
	//	SELECT home_node, account_kind, count(*) AS n,
	//	       count(*) FILTER (WHERE id <  (home_node::bigint << 43)
	//	                           OR id >= (home_node::bigint << 43) + (1::bigint << 43)) AS out_of_range
	//	  FROM accounts GROUP BY 1,2 ORDER BY 1,2;
	//
	// v0.53.0 发布后两端实测（只读）：n0 0/bot 1 行(id=472)、0/human 17 行(1..479)、
	// 1/human 11 行；n1 0/bot 1 行(472)、0/human 28 行、1/human 5 行 —— 越界行两端均为 0。
	// home_node=1 的最小 id 恰好 = 1<<43，说明序列抬高之后没有号漏到下面去。
	//
	// 若出现越界行，处理方向是「那台机器人的条目不可跨节点」，**不是把闸删掉**
	// —— 删掉会把上面那条"永久卡住整条通道"的失败模式换回来。
	//
	// 号段闸只认"这个 id 是哪个节点发的"，认不出"这行账号的归属被人工改过"、
	// 也认不出"这行根本不是机器人"—— 那两种交给下面那道语义闸。
	if it.BotID < base || it.BotID >= base+(int64(1)<<43) {
		return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipBotSegment}, nil
	}
	// ⚠️ 历史包袱，别照抄：outcome 返回的是 LearningApplied 却一个字都没写。
	//
	// 为什么不干脆返回一个"没写成"的 outcome：LearningUpsertOutcome 的**值域不能改**
	// （fedsync 的 switch 靠它计数，加值会让新值落进"没人计数"的空档 —— v0.52.0
	// 踩过）。这一处靠 `err != nil`（ErrDisabled）让调用方中止本轮，reason 存在的
	// 意义是：将来若有人改了 ErrDisabled 的处置（比如改成"没库就当成功继续跑"），
	// 日志里还能说清「为什么这条知识没进库」—— 否则它会静默变成"已同步"。
	if s == nil || s.pool == nil {
		return LearningUpsertResult{Outcome: LearningApplied, Reason: LearningSkipNoStore}, ErrDisabled
	}

	// 归属闸：bot 必须存在、**属于这个对端**、而且**真的是机器人**。
	//
	// 四态必须分清，否则会把"账号还没到"变成"永远不写"：
	//   · 查不到       → ParentMissing：与 FK 的 23503 同义（账号行由目录通道
	//                    后到），fedsync 会卡住游标，下一轮补上；
	//   · 归属不是它   → Foreign：对端想写进**本机**机器人名下。与上面的号段闸
	//                    互补：号段闸认"这个 id 是哪个节点发的"，认不出"本地这行
	//                    账号的归属被人工改过"（号段仍落在这个对端里、home_node
	//                    却已是本机）；这一道查的正是库里的**当下事实**。
	//   · 不是机器人   → Foreign（**不是** ParentMissing）：`bot_id` 指向对端自己的
	//                    普通用户账号时，两道号段/归属判据都会放行，条目会挂在
	//                    一个永远不会被 PickCandidates 召回的父行下 —— 不报错、
	//                    不卡通道、永久躺在库里。这种情况**不会**自愈（那行账号
	//                    永远不会变成机器人），所以必须判成终态拒绝：Foreign 是
	//                    "计入 rejected、游标推进"，ParentMissing 是"holdback
	//                    重试"，把永久状态映射成可重试就等于把通道焊死。
	//   · 相等且在      → 放行。
	//
	// account_kind 顺手在**同一次**查询里取回来（多一列，零 RTT）：这次查询本来
	// 就要发，分成两条语句只会多一次往返、还会在两条之间留一个竞态窗口。
	//
	// 为什么放在 Go 层而不是加在 SQL 的 WHERE 里：`ON CONFLICT ... WHERE` 只管
	// "更新谁"，管不到"插在谁名下"；而要管住 INSERT 得把语句改成
	// `INSERT ... SELECT ... WHERE NOT EXISTS(...)`，那在没有真库可验的情况下
	// 不值得动（本机无 PostgreSQL，改了只能等 QA 才知道对不对）。
	var botHome int16
	var botKind string
	switch qerr := s.pool.QueryRow(ctx,
		`SELECT home_node, account_kind FROM accounts WHERE id = $1`,
		it.BotID).Scan(&botHome, &botKind); {
	case errors.Is(qerr, pgx.ErrNoRows):
		return LearningUpsertResult{Outcome: LearningSkippedParentMissing, Reason: LearningSkipParentMissing}, nil
	case qerr != nil:
		// 真故障（连接断了 / 权限）：reason 留空，归因由 err 承担。
		return LearningUpsertResult{Outcome: LearningApplied, Reason: LearningSkipNone},
			fmt.Errorf("查机器人 %d 的归属失败: %w", it.BotID, qerr)
	case botHome != peerNode:
		return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipBotHome}, nil
	case botKind != "bot":
		return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipBotKind}, nil
	}
	// 时间列是 NOT NULL：对端送来的零值会让行落在 0001-01-01（能插进去，
	// 但管理端按时间排序时它会永远排在最后，看起来像"这条坏了"）。
	created, updated := it.CreatedAt, it.UpdatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	if updated.IsZero() {
		updated = created
	}

	tag, err := s.pool.Exec(ctx, upsertRemoteLearningItemSQL,
		it.ID, it.BotID, it.Scope, it.OwnerUserID, it.Kind,
		it.TitleCipher, it.BodyCipher, it.BodySHA256, it.BodyChars,
		it.Source, it.Confidence, it.State, it.HomeNode, it.FedSeq,
		created, updated, it.LastUsedAt)
	if err == nil {
		// 🔴 必须看 RowsAffected：`ON CONFLICT ... DO UPDATE ... WHERE home_node = $13`
		// 在「本地同 id 但那行归属别的节点」时是 **0 行受影响且不报错**。
		//
		// 报 Applied 的后果不是"多报一个数"，是**这个异常再也查不出来**：
		// fedsync 会把它计进 applied、把 bot 记进 bots、日志打「已同步 N 条」，
		// 而库里一个字都没写 —— 症状只有"某台机器人的知识少了几条"，日志全绿。
		// 这正是"静默让位"最容易退化成"静默谎言"的地方。
		//
		// 复用 LearningSkippedForeign 而不新增枚举值：语义就是"归属冲突，拒绝
		// 写入"（这一行的归属不是这个对端）；而新增一个值要同时改 fedsync 的
		// switch，不改的话新值会落进"没人计数"的空档 —— 比现在更糟。
		// 归因由 reason 承担：`no_op_upsert` 与上面两道归属闸的 outcome 相同，
		// 但一条 SQL 确实发出去了、只是 0 行受影响 —— 这两件事在排查时完全不同。
		if tag.RowsAffected() == 0 {
			return LearningUpsertResult{Outcome: LearningSkippedForeign, Reason: LearningSkipNoOpUpsert}, nil
		}
		return LearningUpsertResult{Outcome: LearningApplied, Reason: LearningSkipNone}, nil
	}
	outcome, reason, classified := classifyLearningUpsertError(err)
	if classified {
		return LearningUpsertResult{Outcome: outcome, Reason: reason}, nil
	}
	// 剩下的都是真故障（连接断了 / 权限 / 表不存在）：必须上抛，
	// 由调用方中止本轮并且**不推进游标** —— 吞掉它等于永久丢这批条目。
	return LearningUpsertResult{Outcome: LearningApplied, Reason: LearningSkipNone},
		fmt.Errorf("upsert remote learning item %d: %w", it.ID, err)
}

// classifyLearningUpsertError 把 PG 的 SQLSTATE 映射成「跳过还是中止」。
//
// 只认 SQLSTATE，不认文本：错误串里含表名 / 索引名 / 值片段，拿字符串匹配
// 既脆（本地化 / 版本差异）又会把密文片段带进日志。
//
// 返回的第二个值表示「这个错误已经被归类，调用方按 outcome 处理即可」。
// 它单独返回而不是用哨兵错误，是因为零值 LearningApplied 与"没事"的零值
// 语义不能混 —— 一个 nil error 也会落到 0 号常量上。
//
// 第三个返回值是**归因**（进日志用的 reason）。与 outcome 一起返回而不是让
// 调用方从 SQLSTATE 再推一遍：判据只有一份，推两遍必然分叉。
func classifyLearningUpsertError(err error) (LearningUpsertOutcome, LearningSkipReason, bool) {
	if err == nil {
		return LearningApplied, LearningSkipNone, true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return LearningApplied, LearningSkipNone, false
	}
	switch pgErr.Code {
	case "23505":
		// unique_violation：bot_learning_bot_uniq / bot_learning_user_uniq。
		// 本地已有同内容不同 id 的一行 —— 复制从不合并两行（合并会丢掉一条
		// 机器的 id，而 id 是密文 AAD 的一部分），所以这里跳过。
		return LearningSkippedDuplicate, LearningSkipDuplicate, true
	case "23503":
		// foreign_key_violation：bot_id 或 owner_user_id 指向的账号还没落库。
		// 正常时序，下一轮（账号到了之后）就会成功。
		return LearningSkippedParentMissing, LearningSkipParentMissing, true
	case "23514":
		// check_violation：scope/owner 一致性、body_chars 越界、state 枚举…
		// 一条不合规的数据不该冻住整台机器人的知识库。
		return LearningSkippedInvalid, LearningSkipCheckViolation, true
	}
	return LearningApplied, LearningSkipNone, false
}

// ── 每个对端的增量游标 ──

// PeerLearningState 是某个对端的学习条目同步进度。
//
// 没有 Digest：本通道**不做摘要漂移对账**。理由是这张表没有物理删除
// （归档是软删，行仍在目录里，且软删本身会涨 fed_seq 通知对端），
// 所以"行数变少"只可能来自人工改库或账号级联删除 —— 前者重拉一遍也无从判断，
// 后者对端会连 items 一起没掉，游标留着不影响任何读路径。
type PeerLearningState struct {
	Cursor int64
}

// GetPeerLearningState 读对端的学习条目同步进度。
//
// 单独一列（learning_cursor）：学习条目出问题时不该把文章 / 朋友圈 / 目录的
// 游标一起冻住 —— 那会把「知识没同步」升级成「登录不了」。
// 对端还没有 federation_peers 行时返回零值（游标 0 = 全量第一页），不报错。
func (s *Store) GetPeerLearningState(ctx context.Context, nodeID int16) (PeerLearningState, error) {
	var st PeerLearningState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT learning_cursor FROM federation_peers WHERE node_id = $1`, nodeID,
	).Scan(&st.Cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerLearningState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("get peer learning state %d: %w", nodeID, err)
	}
	return st, nil
}

// SavePeerLearningProgress 推进学习条目同步游标。
//
// 🔴 只在「本页全部处置完」时调用，且游标只许前进（调用方保证单调）。
// 推进一个没消费完的游标等于永久跳过那批条目 —— 现象是「有些知识在别的
// 节点上就是不存在」，而日志里只有一行"已同步 N 条"。
func (s *Store) SavePeerLearningProgress(ctx context.Context, nodeID int16, cursor int64) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, learning_cursor)
		VALUES ($1, $2)
		ON CONFLICT (node_id) DO UPDATE
		   SET learning_cursor = EXCLUDED.learning_cursor,
		       updated_at = now()`, nodeID, cursor)
	if err != nil {
		return fmt.Errorf("save peer learning progress %d: %w", nodeID, err)
	}
	return nil
}
