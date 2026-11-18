// 机器人配置同步（v0.49.0）。
//
// 为什么需要它：目录同步只搬 `accounts` 行，而机器人干活靠的三张表
// （bot_profiles / bot_model_slots / bot_personas）从来没被复制过。
// 于是「人在 n1 私聊一台住在 n0 的机器人」时，n1 的 dispatchDirect 调
// GetBot 拿不到配置 → 直接 return → 机器人一声不吭，两边日志都干净。
//
// 与好友关系同一个形态：**每轮全量**，不造游标。
//   - 机器人是个位数，全量一轮几十 KB，比造信号（触发器 + 游标 + 墓碑）便宜；
//   - 配置没有"删了要传墓碑"的语义：对端不再声明的机器人，我们直接删副本
//     （见 store.PruneRemoteBots），全量天然覆盖。
//
// 四条硬约束（每一条少写一次就是一次事故）：
//  1. **拉在目录之后**：bot_profiles.account_id 有外键指向 accounts，账号没落库
//     就插不进去。顺序靠调用方（syncPeer）保证，这里只做自己的事。
//  2. **只有完整拉完才 prune**：半份数据 prune 等于把对端一半机器人的配置删光。
//  3. **失败不回滚目录进度**：机器人和目录是两件独立的事，下一轮会重试。
//  4. **prune 只删「对端拥有的行」**：这条防线在 SQL 里（home_node 条件），
//     不在 Go 里 —— 见 store/bot_fed.go 的三条 prune 语句。
package fedsync

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// botPageLimit 单页条数。一台机器人带三份槽位配置 + 若干张角色卡（密文），
	// 20 台一页大约几十 KB。机器人数量是个位数，这个值几乎不会成为瓶颈。
	botPageLimit = 20
	// maxBotPages 是防死循环的上限。触顶说明对端的分页坏了 —— 停手且不对账。
	maxBotPages = 50
)

// syncBots 全量拉一个对端的机器人配置并落成本地副本。
//
// 返回写入的机器人台数。出错时不执行 prune，直接返回 —— 删与不删的选择，
// "少删"永远比"多删"安全（少删只是多留一份过期配置，多删是机器人直接失声）。
func (s *Syncer) syncBots(ctx context.Context, nodeID int16, apiBase string) (int, error) {
	var (
		after             int64
		kept              []int64
		written, rejected int
		foreign           int
		complete          bool
	)
	for page := 0; page < maxBotPages; page++ {
		p, err := s.client.FetchBots(ctx, apiBase, after, botPageLimit)
		if err != nil {
			return written, err
		}
		if p.Realm != s.cfg.Realm {
			// 清单说同域、它自己说不是 → 清单过期或它被换过人。两种都不该继续写。
			return written, fmt.Errorf("对端 bots 的 realm=%q 与本节点 %q 不一致",
				p.Realm, s.cfg.Realm)
		}
		if len(p.Bots) == 0 {
			if p.More {
				// 空页却说还有更多：对端游标算错了。此时绝不能当成本轮拉完
				// （下面会跳过 prune），只能中止并留痕。
				return written, fmt.Errorf("对端返回空页但 more=true，已中止（本轮不对账）")
			}
			complete = true
			break
		}

		for _, w := range p.Bots {
			if err := validateRemoteBot(w, nodeID); err != nil {
				// 单台脏数据不中止整轮：中止会让它对所有机器人陪葬。
				// 但也不静默 —— 被拒的机器人在对端看来"已同步"，而这边它不回复。
				rejected++
				s.log.Warn("联邦：机器人配置未通过校验，已跳过",
					"node", federation.NodeIDString(nodeID),
					"account", w.Profile.AccountID, "err", err)
				continue
			}
			b := toRemoteBot(w)
			outcome, err := s.store.UpsertRemoteBot(ctx, nodeID, b)
			if err != nil {
				return written, fmt.Errorf("写入机器人配置 %d 失败：%w", w.Profile.AccountID, err)
			}
			switch outcome {
			case store.BotSkippedAccountMissing:
				// 账号还没同步过来（目录与机器人是两条通道，中间有窗口）。
				// 下一轮就补上，不进 kept —— 本地本来也没有它的行可留。
				rejected++
				continue
			case store.BotSkippedForeignOwner:
				// 越权：accounts.home_node 不是这个对端。单独计数，日志级别更高。
				foreign++
				continue
			}
			written++
			// 🔴 只有真的写进去的才进 kept：把被拒的放进来等于告诉 prune
			// "这台我留着了"，而那台在本地根本没写成。
			kept = append(kept, w.Profile.AccountID)
		}

		last := p.Bots[len(p.Bots)-1].Profile.AccountID
		if last <= after {
			return written, fmt.Errorf("对端分页游标未推进（%d），已中止（本轮不对账）", after)
		}
		after = last
		if !p.More {
			complete = true
			break
		}
	}
	if !complete {
		return written, fmt.Errorf("超过 %d 页仍未拉完，本轮不对账", maxBotPages)
	}
	if foreign > 0 {
		// 这条不是"脏数据"，是安全事件：对端在尝试覆盖不属于它的机器人配置
		// （包括 API Key）。用 Warn 而不是 Error，是因为轮询会每分钟重复一次，
		// Error 级会把日志冲干净；但必须留下一行可归因的记录。
		s.log.Warn("联邦：对端送来了不属于它的机器人配置，已全部拒绝",
			"node", federation.NodeIDString(nodeID), "rejected", foreign)
	}
	if rejected > 0 {
		s.log.Warn("联邦：部分机器人配置未写入，已跳过",
			"node", federation.NodeIDString(nodeID), "skipped", rejected, "applied", written)
	}

	pruned, err := s.store.PruneRemoteBots(ctx, nodeID, kept)
	if err != nil {
		return written, fmt.Errorf("对账失败：%w", err)
	}
	if pruned > 0 {
		s.log.Info("联邦：对端已删除的机器人，本地配置副本已清理",
			"node", federation.NodeIDString(nodeID), "pruned", pruned)
	}
	return written, nil
}

// validateRemoteBot 是「这台机器人的配置能不能落库」的最后一道闸。
//
// 能走到这里说明签名已经验过（对端确实是清单里那台机器）。但**签名只证明
// 「是它发的」，不证明「它发的东西合法」**：一个有 bug 或已被改过的节点可以
// 送来任意归属、任意 id、任意枚举值。逐字段校验，让坏数据在 Go 层被拒，
// 而不是撞库里的 CHECK / FK → 事务回滚 → 500（对端会把它当成可重试的故障，
// 于是每分钟重试一次，日志刷满而数据永远进不来）。
func validateRemoteBot(b federation.WireBot, peerNode int16) error {
	p := b.Profile
	if p.AccountID <= 0 {
		return fmt.Errorf("account_id 非法（%d）", p.AccountID)
	}
	// id 必须落在该节点的全局号段里（node_id<<43 起），与 validateRemote 同一条规则。
	base := int64(peerNode) << 43
	if p.AccountID < base || p.AccountID >= base+(int64(1)<<43) {
		return fmt.Errorf("机器人 %d 不在节点 %d 的号段内", p.AccountID, peerNode)
	}
	if p.HomeNode != peerNode {
		return fmt.Errorf("机器人 %d 自称归属 %d（越权）", p.AccountID, p.HomeNode)
	}
	if p.PrimarySlot < 1 || p.PrimarySlot > 3 {
		return fmt.Errorf("机器人 %d 的主槽位 %d 非法", p.AccountID, p.PrimarySlot)
	}
	if p.ContextTurns < 0 || p.ContextTurns > 50 {
		return fmt.Errorf("机器人 %d 的上下文轮数 %d 越界", p.AccountID, p.ContextTurns)
	}
	if p.TimeoutMS < 1000 || p.TimeoutMS > 120000 {
		return fmt.Errorf("机器人 %d 的超时 %d 越界", p.AccountID, p.TimeoutMS)
	}
	if p.RatePerMin < 1 || p.RatePerMin > 600 || p.RoomRatePerMin < 1 || p.RoomRatePerMin > 600 {
		return fmt.Errorf("机器人 %d 的限流配置越界", p.AccountID)
	}
	if p.MaxTriggers < 1 || p.MaxTriggers > 3 {
		return fmt.Errorf("机器人 %d 的触发上限 %d 越界", p.AccountID, p.MaxTriggers)
	}
	if p.FallbackMode != "silent" && p.FallbackMode != "message" {
		return fmt.Errorf("机器人 %d 的兜底模式 %q 非法", p.AccountID, p.FallbackMode)
	}

	seenSlot := make(map[int]bool, len(b.Slots))
	for _, sl := range b.Slots {
		if sl.Slot < 1 || sl.Slot > 3 {
			return fmt.Errorf("机器人 %d 的槽位号 %d 非法", p.AccountID, sl.Slot)
		}
		if seenSlot[sl.Slot] {
			return fmt.Errorf("机器人 %d 重复下发了槽位 %d", p.AccountID, sl.Slot)
		}
		seenSlot[sl.Slot] = true
		switch sl.Protocol {
		// 四种协议必须与 bot 包 Protocol* 常量集合、DB CHECK 约束三处保持一致。
		// codebuddy_cli（v0.59）曾漏在此处 → 整台机器人配置被跳过（见守卫测试）。
		case "openai_chat", "anthropic_messages", "gemini_generate", "codebuddy_cli":
		default:
			return fmt.Errorf("机器人 %d 槽位 %d 的协议 %q 非法", p.AccountID, sl.Slot, sl.Protocol)
		}
	}

	active := 0
	// 同一 bot 的 (slug, card_version) 必须唯一 —— 库里有唯一索引
	// bot_personas_slug_version_uniq。对端送来两条重复的会让整台机器人
	// 撞 23505、事务回滚，而这台机器人对端看来"已经同步过了"。
	seenCard := make(map[string]bool, len(b.Personas))
	for _, pr := range b.Personas {
		if pr.BotID != p.AccountID {
			return fmt.Errorf("角色卡 %d 挂在机器人 %d 名下，但这一条属于 %d",
				pr.ID, pr.BotID, p.AccountID)
		}
		if pr.ID < base || pr.ID >= base+(int64(1)<<43) {
			return fmt.Errorf("角色卡 %d 不在节点 %d 的号段内", pr.ID, peerNode)
		}
		if pr.HomeNode != peerNode {
			return fmt.Errorf("角色卡 %d 自称归属 %d（越权）", pr.ID, pr.HomeNode)
		}
		if n := len([]rune(pr.Slug)); n < 1 || n > 64 {
			return fmt.Errorf("角色卡 %d 的 slug 长度 %d 越界", pr.ID, n)
		}
		if n := len([]rune(pr.Title)); n < 1 || n > 64 {
			return fmt.Errorf("角色卡 %d 的标题长度 %d 越界", pr.ID, n)
		}
		cardKey := pr.Slug + "/" + fmt.Sprintf("%d", pr.CardVersion)
		if seenCard[cardKey] {
			return fmt.Errorf("角色卡 %s 被重复下发（同一 slug + 版本只允许一条）", cardKey)
		}
		seenCard[cardKey] = true
		if pr.CardVersion < 1 {
			return fmt.Errorf("角色卡 %d 的版本 %d 非法", pr.ID, pr.CardVersion)
		}
		if pr.ByteSize < 0 || pr.ByteSize > 65536 {
			return fmt.Errorf("角色卡 %d 的字节数 %d 越界", pr.ID, pr.ByteSize)
		}
		// sha256 必须是 32 字节（库里有 CHECK，但拦在事务里就是 500）。
		if len(pr.BodySHA256) != 32 {
			return fmt.Errorf("角色卡 %d 的 body_sha256 长度 %d ≠ 32", pr.ID, len(pr.BodySHA256))
		}
		switch pr.ContentRating {
		case "general", "teen", "mature":
		default:
			return fmt.Errorf("角色卡 %d 的评级 %q 非法", pr.ID, pr.ContentRating)
		}
		if len(pr.BodyCipher) == 0 || len(pr.ParsedCipher) == 0 {
			return fmt.Errorf("角色卡 %d 缺少密文", pr.ID)
		}
		// jsonb 列吃不下非法 JSON。不在这里拦的话，一条坏数据会让这台机器人的
		// 写入每轮都失败（对端把它当成可重试故障），而其余机器人跟着陪葬 ——
		// 因为整个事务是一个整体。
		if len(pr.ScanResult) > 0 && !json.Valid(pr.ScanResult) {
			return fmt.Errorf("角色卡 %d 的 scan_result 不是合法 JSON", pr.ID)
		}
		if pr.IsActive && pr.DeletedAt == nil {
			active++
		}
	}
	// bot_personas_one_active_uniq 是部分唯一索引（每个 bot 只允许一张 active
	// 且未删的卡）。对端送来两张就会在事务里撞 23505，整台机器人写不进去 ——
	// 在这里拒绝只影响这台机器人，而且日志能说清原因。
	if active > 1 {
		return fmt.Errorf("机器人 %d 有 %d 张同时生效的角色卡（库里只允许 1 张）",
			p.AccountID, active)
	}
	return nil
}

// toRemoteBot 把线上格式转成 store 的行结构。
//
// 唯一一处**修正式**转换：profile.persona_id 指向的卡如果不在 payload 里，
// 就把指针清成 nil。原因：
//   - 库里 bot_profiles.persona_id 有外键指向 bot_personas(id)，指针悬空会让
//     整个事务 23503 回滚 —— 这台机器人一条配置都写不进去，彻底失声；
//   - 角色卡是可选的（nil 完全等同 v0.46 行为），丢掉指针只是少一段人设，
//     而机器人还能正常回话。两害相权，选能回话的那个。
//
// 源节点正常情况下不可能产生这种行（它的 FK 也是 ON DELETE SET NULL），
// 所以走到这里基本意味着对端有 bug —— 但仍然不该让整台机器人陪葬。
func toRemoteBot(w federation.WireBot) store.RemoteBot {
	p := w.Profile
	if p.PersonaID != nil {
		found := false
		for _, pr := range w.Personas {
			if pr.ID == *p.PersonaID {
				found = true
				break
			}
		}
		if !found {
			p.PersonaID = nil
		}
	}
	out := store.RemoteBot{
		Profile: store.RemoteBotProfile{
			AccountID:       p.AccountID,
			HomeNode:        p.HomeNode,
			Enabled:         p.Enabled,
			PrimarySlot:     p.PrimarySlot,
			FailoverEnabled: p.FailoverEnabled,
			ContextTurns:    p.ContextTurns,
			TimeoutMS:       p.TimeoutMS,
			RatePerMin:      p.RatePerMin,
			RoomRatePerMin:  p.RoomRatePerMin,
			MaxTriggers:     p.MaxTriggers,
			FallbackMode:    p.FallbackMode,
			FallbackText:    p.FallbackText,
			PersonaID:       p.PersonaID,
			CreatedAt:       p.CreatedAt,
			UpdatedAt:       p.UpdatedAt,
		},
		Slots:    make([]store.RemoteBotSlot, 0, len(w.Slots)),
		Personas: make([]store.RemoteBotPersona, 0, len(w.Personas)),
	}
	for _, sl := range w.Slots {
		out.Slots = append(out.Slots, store.RemoteBotSlot{
			BotID:              p.AccountID,
			Slot:               sl.Slot,
			Enabled:            sl.Enabled,
			Protocol:           sl.Protocol,
			ProviderKey:        sl.ProviderKey,
			BaseURL:            sl.BaseURL,
			Model:              sl.Model,
			APIKeyCipher:       sl.APIKeyCipher,
			APIKeyLast4:        sl.APIKeyLast4,
			APIKeyVersion:      sl.APIKeyVersion,
			HeadersJSONCipher:  sl.HeadersJSONCipher,
			HeadersKeyVersion:  sl.HeadersKeyVersion,
			TemperaturePresent: sl.TemperaturePresent,
			Temperature:        sl.Temperature,
			MaxTokens:          sl.MaxTokens,
			SystemPrompt:       sl.SystemPrompt,
			Stream:             sl.Stream,
			TimeoutMS:          sl.TimeoutMS,
			ContextTurns:       sl.ContextTurns,
			CreatedAt:          sl.CreatedAt,
			UpdatedAt:          sl.UpdatedAt,
		})
	}
	for _, pr := range w.Personas {
		out.Personas = append(out.Personas, store.RemoteBotPersona{
			ID:            pr.ID,
			BotID:         pr.BotID,
			Slug:          pr.Slug,
			Title:         pr.Title,
			SpecVersion:   pr.SpecVersion,
			CardVersion:   pr.CardVersion,
			BodyCipher:    pr.BodyCipher,
			ParsedCipher:  pr.ParsedCipher,
			FrontCipher:   pr.FrontCipher,
			ContentRating: pr.ContentRating,
			ByteSize:      pr.ByteSize,
			BodySHA256:    pr.BodySHA256,
			ScanResult:    pr.ScanResult,
			ScanAck:       pr.ScanAck,
			IsActive:      pr.IsActive,
			HomeNode:      pr.HomeNode,
			FedSeq:        pr.FedSeq,
			OriginNode:    pr.OriginNode,
			CreatedBy:     pr.CreatedBy,
			UpdatedBy:     pr.UpdatedBy,
			CreatedAt:     pr.CreatedAt,
			UpdatedAt:     pr.UpdatedAt,
			DeletedAt:     pr.DeletedAt,
		})
	}
	return out
}
