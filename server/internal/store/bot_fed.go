// 机器人配置的跨节点复制（v0.49.0）。
//
// 为什么需要单独一个文件：`accounts` 目录同步只搬账号行，而机器人真正干活的
// 配置在另外三张表里（bot_profiles / bot_model_slots / bot_personas），
// 它们从来没有被复制过。症状很具体：用户在 n1 私聊一台住在 n0 的机器人，
// n1 的 bot.Service.dispatchDirect 调 GetBot 拿不到行（GetBot 是
// `accounts JOIN bot_profiles`）→ 直接 return → 机器人一声不吭。
//
// 四条落库规则，每一条少写一次就是一次事故：
//
//  1. **只写「归属确实是这个对端」的机器人。** 归属的权威在 accounts.home_node，
//     不是请求里自称的那台机器。少了这道闸，一个改坏或伪造的对端就能覆盖
//     别人家机器人的 API Key —— 而 API Key 是长期凭据，泄露即永久泄露。
//  2. **一个机器人的三张表在同一事务里写完。** 半成品的形状是「profile 有、
//     slot 没有」：此时 GetBot 成功、任何一次调用必然失败，症状是
//     「机器人收到消息但不回」—— 本项目最难查的一类故障，因为所有日志都正常。
//  3. **persona 的 id 原样保留。** (node_id << 43) | seq 是全局 ID 规则
//     （0039 迁移文件头）。用本地序列重新生成的话两端 id 不同，而
//     bot_profiles.persona_id 指向的是源节点那个 id；更糟的是三份密文的 AAD
//     都含 persona_id，id 一变密文就永远解不开。
//  4. **对账只删「对端拥有的行」。** 这是本项目第二处会物理删除数据的地方
//     （第一处是好友关系），删除条件必须同时带 `a.home_node = $对端`。
//     少了它，一次不完整的拉取就会把**本节点自己的机器人**配置全删掉 ——
//     那台机器人从此不回复，而日志里只有一行「已清理 N 条」。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RemoteBotProfile 是 bot_profiles 的一行（跨节点格式）。
type RemoteBotProfile struct {
	AccountID       int64
	HomeNode        int16
	Enabled         bool
	PrimarySlot     int
	FailoverEnabled bool
	ContextTurns    int
	TimeoutMS       int
	RatePerMin      int
	RoomRatePerMin  int
	MaxTriggers     int
	FallbackMode    string
	FallbackText    string
	PersonaID       *int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// RemoteBotSlot 是 bot_model_slots 的一行（含密文，**不解密**）。
//
// 密文原样搬运的前提是两端共享同一把 KEK；AAD 只绑 (bot_id, slot, field)，
// 不含节点号，所以搬过去之后仍然解得开（见 federation/wire.go 的说明）。
type RemoteBotSlot struct {
	BotID              int64
	Slot               int
	Enabled            bool
	Protocol           string
	ProviderKey        string
	BaseURL            string
	Model              string
	APIKeyCipher       []byte
	APIKeyLast4        string
	APIKeyVersion      int
	HeadersJSONCipher  []byte
	HeadersKeyVersion  int
	TemperaturePresent bool
	Temperature        *float64
	MaxTokens          *int
	SystemPrompt       string
	Stream             bool
	TimeoutMS          *int
	ContextTurns       *int
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// RemoteBotPersona 是 bot_personas 的一行（含三份密文，**不解密**）。
type RemoteBotPersona struct {
	ID            int64
	BotID         int64
	Slug          string
	Title         string
	SpecVersion   string
	CardVersion   int
	BodyCipher    []byte
	ParsedCipher  []byte
	FrontCipher   []byte
	ContentRating string
	ByteSize      int
	BodySHA256    []byte
	// ScanResult 是**原样的 JSON 文本**（库里是 jsonb）。留成字节而不是
	// 解析后的结构：扫描结果只影响管理端展示，复制路径不该对它做任何解释，
	// 解释错了反而会把一张合法的卡弄成 500。
	ScanResult []byte
	ScanAck    bool
	IsActive   bool
	HomeNode   int16
	FedSeq     int64
	OriginNode *int16
	CreatedBy  *int64
	UpdatedBy  *int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DeletedAt  *time.Time
}

// RemoteBot 是一台机器人的完整配置（三张表捆成一个整体）。
//
// 为什么捆在一起而不是分三条通道：接收端必须在一个事务里写完三张表，
// 而"一个对象 = 一个事务"是最不容易写错的分组方式。
type RemoteBot struct {
	Profile  RemoteBotProfile
	Slots    []RemoteBotSlot
	Personas []RemoteBotPersona
}

// ── 导出侧（归属节点 → 镜像节点）──

// listBotsForNodeSQL 的 `a.home_node = $1` 是「只导出自己的」那条线。
//
// 少了它，每个节点都会把**从对端复制来的副本**再吐回去：n0 导出 n1 复制来的
// 机器人，n1 又导出 n0 复制来的同一台 —— 两台机器互相回声，行数一轮比一轮多，
// 而且 home_node 判断会来回打架（谁都不是权威，谁都在覆盖）。
//
// `a.deleted_at IS NULL`：已软删的机器人不再导出。它的配置副本会在对端被
// prune 掉 —— 这与硬删时 `ON DELETE CASCADE` 的效果一致，只是不会连带
// 删掉历史消息。
const listBotsForNodeSQL = `
		SELECT p.account_id, a.home_node, p.enabled, p.primary_slot, p.failover_enabled,
		       p.context_turns, p.timeout_ms, p.rate_per_min, p.room_rate_per_min,
		       p.max_triggers, p.fallback_mode, p.fallback_text, p.persona_id,
		       p.created_at, p.updated_at
		  FROM accounts a
		  JOIN bot_profiles p ON p.account_id = a.id
		 WHERE a.home_node = $1
		   AND a.account_kind = 'bot'
		   AND a.deleted_at IS NULL
		   AND a.id > $2
		 ORDER BY a.id
		 LIMIT $3`

const listBotSlotsSQL = `
		SELECT bot_id, slot, enabled, protocol, provider_key, base_url, model,
		       api_key_cipher, api_key_last4, api_key_version,
		       headers_json_cipher, headers_key_version,
		       temperature_present, temperature, max_tokens, system_prompt, stream,
		       timeout_ms, context_turns, created_at, updated_at
		  FROM bot_model_slots
		 WHERE bot_id = ANY($1::bigint[])
		 ORDER BY bot_id, slot`

// listBotPersonasSQL 带**软删的行**：bot_profiles.persona_id 可能正好指向一张
// 已被软删的卡，不复制它，接收端写指针时就会撞外键（整台机器人的配置都写不进）。
// 历史版本也是"回滚到上一版人设"的前提，体积只有几十 KB。
const listBotPersonasSQL = `
		SELECT id, bot_id, slug, title, spec_version, card_version,
		       body_cipher, parsed_cipher, front_cipher, content_rating, byte_size,
		       body_sha256, COALESCE(scan_result, '{}'::jsonb), scan_ack, is_active,
		       home_node, fed_seq, origin_node, created_by, updated_by,
		       created_at, updated_at, deleted_at
		  FROM bot_personas
		 WHERE bot_id = ANY($1::bigint[])
		 ORDER BY id`

// ListBotsForNode 按键集游标（account_id 升序）导出本节点自己拥有的机器人配置。
//
// 分页用 account_id 而不是 offset：同步过程中对端随时可能新建/删除机器人，
// offset 会漏行或重复行。more 由「是否还有下一条」判定，不看 len == limit ——
// 正好整除时前者才不会误报"还有更多"（那会让接收端多拉一页空数据，
// 而空页 + more=true 会被当成对端游标坏了，整轮放弃）。
func (s *Store) ListBotsForNode(ctx context.Context, nodeID int16, afterAccountID int64, limit int) ([]RemoteBot, bool, error) {
	if s == nil || s.pool == nil {
		return nil, false, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// 多取一条只为了回答"还有没有下一页"，返回前会丢掉。
	rows, err := s.pool.Query(ctx, listBotsForNodeSQL, nodeID, afterAccountID, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("list bots: %w", err)
	}
	defer rows.Close()

	out := make([]RemoteBot, 0, limit)
	for rows.Next() {
		var b RemoteBot
		p := &b.Profile
		if err := rows.Scan(&p.AccountID, &p.HomeNode, &p.Enabled, &p.PrimarySlot,
			&p.FailoverEnabled, &p.ContextTurns, &p.TimeoutMS, &p.RatePerMin,
			&p.RoomRatePerMin, &p.MaxTriggers, &p.FallbackMode, &p.FallbackText,
			&p.PersonaID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, false, fmt.Errorf("scan bot profile: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate bots: %w", err)
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	if len(out) == 0 {
		return out, more, nil
	}

	ids := make([]int64, 0, len(out))
	index := make(map[int64]int, len(out))
	for i := range out {
		ids = append(ids, out[i].Profile.AccountID)
		index[out[i].Profile.AccountID] = i
		out[i].Slots = []RemoteBotSlot{}
		out[i].Personas = []RemoteBotPersona{}
	}

	slotRows, err := s.pool.Query(ctx, listBotSlotsSQL, ids)
	if err != nil {
		return nil, false, fmt.Errorf("list bot slots: %w", err)
	}
	defer slotRows.Close()
	for slotRows.Next() {
		var sl RemoteBotSlot
		if err := slotRows.Scan(&sl.BotID, &sl.Slot, &sl.Enabled, &sl.Protocol,
			&sl.ProviderKey, &sl.BaseURL, &sl.Model, &sl.APIKeyCipher, &sl.APIKeyLast4,
			&sl.APIKeyVersion, &sl.HeadersJSONCipher, &sl.HeadersKeyVersion,
			&sl.TemperaturePresent, &sl.Temperature, &sl.MaxTokens, &sl.SystemPrompt,
			&sl.Stream, &sl.TimeoutMS, &sl.ContextTurns, &sl.CreatedAt, &sl.UpdatedAt); err != nil {
			return nil, false, fmt.Errorf("scan bot slot: %w", err)
		}
		if i, ok := index[sl.BotID]; ok {
			out[i].Slots = append(out[i].Slots, sl)
		}
	}
	if err := slotRows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate bot slots: %w", err)
	}

	personaRows, err := s.pool.Query(ctx, listBotPersonasSQL, ids)
	if err != nil {
		return nil, false, fmt.Errorf("list bot personas: %w", err)
	}
	defer personaRows.Close()
	for personaRows.Next() {
		var pr RemoteBotPersona
		if err := personaRows.Scan(&pr.ID, &pr.BotID, &pr.Slug, &pr.Title,
			&pr.SpecVersion, &pr.CardVersion, &pr.BodyCipher, &pr.ParsedCipher,
			&pr.FrontCipher, &pr.ContentRating, &pr.ByteSize, &pr.BodySHA256,
			&pr.ScanResult, &pr.ScanAck, &pr.IsActive, &pr.HomeNode, &pr.FedSeq,
			&pr.OriginNode, &pr.CreatedBy, &pr.UpdatedBy, &pr.CreatedAt,
			&pr.UpdatedAt, &pr.DeletedAt); err != nil {
			return nil, false, fmt.Errorf("scan bot persona: %w", err)
		}
		if i, ok := index[pr.BotID]; ok {
			out[i].Personas = append(out[i].Personas, pr)
		}
	}
	if err := personaRows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate bot personas: %w", err)
	}
	return out, more, nil
}

// ── 接收侧（镜像节点落库）──

// RemoteBotOutcome 描述一次远端机器人写入的结果。
//
// 单独区分"账号还没同步过来"与"归属不是这个对端"，是因为两者该报的日志级别
// 完全不同：前者是**正常时序**（目录慢一轮，下一轮自动补上），后者是安全事件
// （对端在尝试覆盖别人的机器人）—— 糊成一个 bool 就只能靠猜。
type RemoteBotOutcome int

const (
	// BotApplied 表示三张表都写成功了。
	BotApplied RemoteBotOutcome = iota
	// BotSkippedAccountMissing 表示账号行还不在本地（目录还没拉到）。
	// 不是故障：目录与机器人分两条通道，下一轮就补上。
	BotSkippedAccountMissing
	// BotSkippedForeignOwner 表示 accounts.home_node 不是这个对端 —— 越权，拒绝写入。
	BotSkippedForeignOwner
)

// botBelongsToPeer 是归属判定的**纯函数**，单独提出来是为了能被无库单测钉住。
//
// 两个条件缺一不可：
//   - home_node == peer：否则一个节点能改别人家机器人的 API Key；
//   - account_kind == 'bot'：否则对端可以借这条通道往一个**真人**账号名下写
//     机器人配置（那台"人"会突然开始自动回复，而且用的是对端给的 Key）。
func botBelongsToPeer(homeNode int16, accountKind string, peerNode int16) bool {
	return homeNode == peerNode && accountKind == "bot"
}

// upsertRemoteBotProfileSQL 是 bot_profiles 的唯一写语句。
//
// 归属守卫不在这条 SQL 里，而在 UpsertRemoteBot 的事务开头（先 SELECT 一次
// accounts.home_node）：三张表共用同一个判定，写在 SQL 里就要写三遍，
// 漏一遍就是一条越权路径。那条判定的纯函数形式见 botBelongsToPeer。
const upsertRemoteBotProfileSQL = `
		INSERT INTO bot_profiles
			(account_id, enabled, primary_slot, failover_enabled, context_turns,
			 timeout_ms, rate_per_min, room_rate_per_min, max_triggers,
			 fallback_mode, fallback_text, persona_id, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		ON CONFLICT (account_id) DO UPDATE SET
			enabled = EXCLUDED.enabled,
			primary_slot = EXCLUDED.primary_slot,
			failover_enabled = EXCLUDED.failover_enabled,
			context_turns = EXCLUDED.context_turns,
			timeout_ms = EXCLUDED.timeout_ms,
			rate_per_min = EXCLUDED.rate_per_min,
			room_rate_per_min = EXCLUDED.room_rate_per_min,
			max_triggers = EXCLUDED.max_triggers,
			fallback_mode = EXCLUDED.fallback_mode,
			fallback_text = EXCLUDED.fallback_text,
			persona_id = EXCLUDED.persona_id,
			updated_at = EXCLUDED.updated_at`

const upsertRemoteBotSlotSQL = `
		INSERT INTO bot_model_slots
			(bot_id, slot, enabled, protocol, provider_key, base_url, model,
			 api_key_cipher, api_key_last4, api_key_version,
			 headers_json_cipher, headers_key_version,
			 temperature_present, temperature, max_tokens, system_prompt, stream,
			 timeout_ms, context_turns, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
		ON CONFLICT (bot_id, slot) DO UPDATE SET
			enabled = EXCLUDED.enabled,
			protocol = EXCLUDED.protocol,
			provider_key = EXCLUDED.provider_key,
			base_url = EXCLUDED.base_url,
			model = EXCLUDED.model,
			api_key_cipher = EXCLUDED.api_key_cipher,
			api_key_last4 = EXCLUDED.api_key_last4,
			api_key_version = EXCLUDED.api_key_version,
			headers_json_cipher = EXCLUDED.headers_json_cipher,
			headers_key_version = EXCLUDED.headers_key_version,
			temperature_present = EXCLUDED.temperature_present,
			temperature = EXCLUDED.temperature,
			max_tokens = EXCLUDED.max_tokens,
			system_prompt = EXCLUDED.system_prompt,
			stream = EXCLUDED.stream,
			timeout_ms = EXCLUDED.timeout_ms,
			context_turns = EXCLUDED.context_turns,
			updated_at = EXCLUDED.updated_at`

// upsertRemoteBotPersonaSQL 的冲突目标是**主键 id**，不是 (bot_id, slug, version)。
//
// 为什么：复制要保持 id 与源节点一致（见文件头第 3 条）。按唯一索引冲突去
// update 的话，一条"本地残留的同 slug 同版本、但 id 不同"的行会被匹配上，
// 结果是 id 保持本地的值、而密文是源节点用另一个 id 加密的 —— 永远解不开。
// 那种残留行的清理放在 UpsertRemoteBot 里做（先删掉本轮没声明的 id）。
const upsertRemoteBotPersonaSQL = `
		INSERT INTO bot_personas
			(id, bot_id, slug, title, spec_version, card_version,
			 body_cipher, parsed_cipher, front_cipher, content_rating,
			 byte_size, body_sha256, scan_result, scan_ack, is_active,
			 home_node, fed_seq, origin_node, created_by, updated_by,
			 created_at, updated_at, deleted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14,$15,
		        $16,$17,$18,$19,$20,$21,$22,$23)
		ON CONFLICT (id) DO UPDATE SET
			bot_id = EXCLUDED.bot_id,
			slug = EXCLUDED.slug,
			title = EXCLUDED.title,
			spec_version = EXCLUDED.spec_version,
			card_version = EXCLUDED.card_version,
			body_cipher = EXCLUDED.body_cipher,
			parsed_cipher = EXCLUDED.parsed_cipher,
			front_cipher = EXCLUDED.front_cipher,
			content_rating = EXCLUDED.content_rating,
			byte_size = EXCLUDED.byte_size,
			body_sha256 = EXCLUDED.body_sha256,
			scan_result = EXCLUDED.scan_result,
			scan_ack = EXCLUDED.scan_ack,
			is_active = EXCLUDED.is_active,
			home_node = EXCLUDED.home_node,
			fed_seq = EXCLUDED.fed_seq,
			origin_node = EXCLUDED.origin_node,
			created_by = EXCLUDED.created_by,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at,
			deleted_at = EXCLUDED.deleted_at`

// 两条「清掉本轮没声明的行」语句。
//
// 为什么需要它们（而不只是 upsert）：源节点删掉一个槽位 / 硬删一张卡之后，
// 镜像上那一行会永远留着。槽位尤其危险 —— 主槽指针切到 1，而 2 号槽还挂着
// 一份过期的 Key，failover 会拿它去调一个早已作废的模型。
const deleteUnlistedBotSlotsSQL = `
		DELETE FROM bot_model_slots
		 WHERE bot_id = $1 AND NOT (slot = ANY($2::smallint[]))`

const deleteUnlistedBotPersonasSQL = `
		DELETE FROM bot_personas
		 WHERE bot_id = $1 AND NOT (id = ANY($2::bigint[]))`

// deactivateBotPersonasSQL 把本地的 active 卡先全部摘掉。
//
// 为什么要先摘再写（而不是按 id 顺序 upsert）：bot_personas_one_active_uniq
// 是「每个 bot 只允许一张 active 且未删的卡」的部分唯一索引。源节点把一张
// **老版本**卡重新激活时，它在本地的 id 比当前 active 那张小，按 id 顺序写
// 就会在"新的 active 已插入、旧的还没被置 false"的瞬间撞 23505 → 整个事务
// 回滚 → 这台机器人一条配置都没有。先无条件摘掉，顺序就无关了。
//
// 与 activatePersonaTx 的顺序约定一致（先 false 再 true），只是这里一次性
// 处理整套卡。
const deactivateBotPersonasSQL = `
		UPDATE bot_personas SET is_active = FALSE
		 WHERE bot_id = $1 AND is_active AND deleted_at IS NULL`

// UpsertRemoteBot 把对端的一台机器人写成本地副本（三张表，同一事务）。
//
// 返回 BotApplied 之外的值时三张表**一个字都没动**（事务已回滚）：调用方只应
// 计数并继续，不该把整轮同步判失败 —— 一条脏数据不值得让其余机器人陪葬。
func (s *Store) UpsertRemoteBot(ctx context.Context, peerNode int16, b RemoteBot) (RemoteBotOutcome, error) {
	if b.Profile.AccountID <= 0 {
		return BotSkippedForeignOwner, nil
	}
	if s == nil || s.pool == nil {
		return BotApplied, ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BotApplied, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 🔴 归属判定的唯一位置。用 accounts 表里的值，不用请求里自称的 home_node：
	// 后者由对端填写，改一个字就能覆盖别人家的机器人。
	var home int16
	var kind string
	err = tx.QueryRow(ctx,
		`SELECT home_node, account_kind FROM accounts WHERE id = $1`,
		b.Profile.AccountID).Scan(&home, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		// 目录还没把账号拉过来。不是故障，下一轮会补。
		return BotSkippedAccountMissing, nil
	}
	if err != nil {
		return BotApplied, fmt.Errorf("read bot owner %d: %w", b.Profile.AccountID, err)
	}
	if !botBelongsToPeer(home, kind, peerNode) {
		return BotSkippedForeignOwner, nil
	}

	slotIDs := make([]int16, 0, len(b.Slots))
	for _, sl := range b.Slots {
		slotIDs = append(slotIDs, int16(sl.Slot))
	}
	if _, err := tx.Exec(ctx, deleteUnlistedBotSlotsSQL, b.Profile.AccountID, slotIDs); err != nil {
		return BotApplied, fmt.Errorf("prune bot slots %d: %w", b.Profile.AccountID, err)
	}
	personaIDs := make([]int64, 0, len(b.Personas))
	for _, pr := range b.Personas {
		personaIDs = append(personaIDs, pr.ID)
	}
	if _, err := tx.Exec(ctx, deleteUnlistedBotPersonasSQL, b.Profile.AccountID, personaIDs); err != nil {
		return BotApplied, fmt.Errorf("prune bot personas %d: %w", b.Profile.AccountID, err)
	}
	if _, err := tx.Exec(ctx, deactivateBotPersonasSQL, b.Profile.AccountID); err != nil {
		return BotApplied, fmt.Errorf("deactivate bot personas %d: %w", b.Profile.AccountID, err)
	}

	for _, sl := range b.Slots {
		if _, err := tx.Exec(ctx, upsertRemoteBotSlotSQL,
			b.Profile.AccountID, sl.Slot, sl.Enabled, sl.Protocol, sl.ProviderKey,
			sl.BaseURL, sl.Model, sl.APIKeyCipher, sl.APIKeyLast4, sl.APIKeyVersion,
			sl.HeadersJSONCipher, sl.HeadersKeyVersion, sl.TemperaturePresent,
			sl.Temperature, sl.MaxTokens, sl.SystemPrompt, sl.Stream,
			sl.TimeoutMS, sl.ContextTurns, sl.CreatedAt, sl.UpdatedAt); err != nil {
			return BotApplied, fmt.Errorf("upsert bot slot %d/%d: %w",
				b.Profile.AccountID, sl.Slot, err)
		}
	}

	// 卡必须先落库：profile.persona_id 有外键指向 bot_personas(id)，
	// 顺序反了就是 23503 → 整个事务回滚 → 这台机器人一条配置都没有。
	for _, pr := range b.Personas {
		scan := pr.ScanResult
		if len(scan) == 0 {
			// jsonb 列不吃空串；'{ }' 是这张表的默认值，语义上等于"没有命中"。
			scan = []byte("{}")
		}
		if _, err := tx.Exec(ctx, upsertRemoteBotPersonaSQL,
			pr.ID, b.Profile.AccountID, pr.Slug, pr.Title, pr.SpecVersion,
			pr.CardVersion, pr.BodyCipher, pr.ParsedCipher, pr.FrontCipher,
			pr.ContentRating, pr.ByteSize, pr.BodySHA256, string(scan), pr.ScanAck,
			pr.IsActive, pr.HomeNode, pr.FedSeq, pr.OriginNode, pr.CreatedBy,
			pr.UpdatedBy, pr.CreatedAt, pr.UpdatedAt, pr.DeletedAt); err != nil {
			return BotApplied, fmt.Errorf("upsert bot persona %d: %w", pr.ID, err)
		}
	}

	p := b.Profile
	if _, err := tx.Exec(ctx, upsertRemoteBotProfileSQL,
		p.AccountID, p.Enabled, p.PrimarySlot, p.FailoverEnabled, p.ContextTurns,
		p.TimeoutMS, p.RatePerMin, p.RoomRatePerMin, p.MaxTriggers,
		p.FallbackMode, p.FallbackText, p.PersonaID, p.CreatedAt, p.UpdatedAt); err != nil {
		return BotApplied, fmt.Errorf("upsert bot profile %d: %w", p.AccountID, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return BotApplied, fmt.Errorf("commit bot %d: %w", p.AccountID, err)
	}
	return BotApplied, nil
}

// ── 对账（删掉对端已经没有的副本）──

// 三条删除语句都带 `a.home_node = $1`，这是**本节点自己的机器人不会被误删**
// 的那条防线（与 fedfriend.go 的 pruneRemoteFriendshipsSQL 同款）。
//
// 光有 keep 集合不够：keep 只表达"对端这一轮声明了什么"，它对本地哪些行
// 可以动**一无所知**。少了 home_node 条件，一次空集合（对端真的没有机器人，
// 或者端点刚上线还没数据）就会把 n1 上自己建的机器人配置全部删掉。
const pruneRemoteBotSlotsSQL = `
		DELETE FROM bot_model_slots s
		 USING accounts a
		 WHERE a.id = s.bot_id
		   AND a.home_node = $1
		   AND a.account_kind = 'bot'
		   AND NOT (s.bot_id = ANY($2::bigint[]))`

const pruneRemoteBotPersonasSQL = `
		DELETE FROM bot_personas p
		 USING accounts a
		 WHERE a.id = p.bot_id
		   AND a.home_node = $1
		   AND a.account_kind = 'bot'
		   AND NOT (p.bot_id = ANY($2::bigint[]))`

const pruneRemoteBotProfilesSQL = `
		DELETE FROM bot_profiles pf
		 USING accounts a
		 WHERE a.id = pf.account_id
		   AND a.home_node = $1
		   AND a.account_kind = 'bot'
		   AND NOT (pf.account_id = ANY($2::bigint[]))`

// PruneRemoteBots 删掉「对端已经没有、我们这边还留着」的机器人配置。
//
// keep 必须是**完整拉完所有页**之后累积的集合。调用方只应在 complete 时调用 ——
// 半份数据 prune 等于把对端一半机器人的配置删光（那几台会立刻停止回复，
// 而且没有任何报错）。
//
// 返回删掉的 bot_profiles 行数（一台机器人算一条，便于和「本轮写入 N 台」对照）。
// 三张表在一个事务里删：只剩 personas/slots 而没有 profile 的孤儿行虽然不影响
// 读取，但下一轮会让人误以为"这台机器人还在"（外键都在 accounts 上，不会自动清）。
func (s *Store) PruneRemoteBots(ctx context.Context, peerNode int16, keep []int64) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if keep == nil {
		// 🔴 nil 切片会被 pgx 编码成 SQL NULL，于是 `NOT (id = ANY(NULL))`
		// 求值为 NULL → 一行都不删。而 keep 为空恰恰是「对端一台机器人都没有了」
		// 这一种真要删光的情况，两者语义完全不同。显式换成空数组。
		keep = []int64{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, pruneRemoteBotSlotsSQL, peerNode, keep); err != nil {
		return 0, fmt.Errorf("prune remote bot slots: %w", err)
	}
	// 顺序：slots → personas → profiles。
	// personas 先删会触发 bot_profiles.persona_id 的 ON DELETE SET NULL，
	// 这是安全的（紧接着 profile 行本身也要删）；反过来先删 profiles 也不会
	// 报错，但会把"指针悬空"这个中间态暴露给并发读。
	if _, err := tx.Exec(ctx, pruneRemoteBotPersonasSQL, peerNode, keep); err != nil {
		return 0, fmt.Errorf("prune remote bot personas: %w", err)
	}
	tag, err := tx.Exec(ctx, pruneRemoteBotProfilesSQL, peerNode, keep)
	if err != nil {
		return 0, fmt.Errorf("prune remote bot profiles: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
