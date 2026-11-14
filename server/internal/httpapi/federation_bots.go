// 机器人配置跨节点导出（v0.49.0）。
//
// GET /api/v1/federation/bots?after_account_id=&limit=
//
// 为什么需要这个接口：机器人的账号行走目录同步（accounts 表），但**配置**
// 在 bot_profiles / bot_model_slots / bot_personas 三张表里，从来没被复制过。
// 后果是「人在阿里云私聊一台住在树莓派上的机器人，机器人一声不吭」——
// 接收端 dispatchDirect 拿不到配置就直接 return，两边日志都干净。
//
// 为什么必须签名：响应体里带 bot_model_slots.api_key_cipher 与角色卡的三份
// 密文。虽然它们是密文（各节点共享 KEK），但**能解开它们的东西只有 KEK**，
// 而 KEK 是全网同一把 —— 等于说：谁能拿到这段响应，谁就拿到了模型 API Key
// 和全部人设原文。所以这个接口与目录 / 好友图谱同级，只给清单内同 realm 的节点。
//
// 只导出**本节点拥有的**机器人（store.ListBotsForNode 里的 a.home_node = $1）。
// 收窄导出集合不是省流量，是防止回声：把自己从对端复制来的副本再吐回去，
// 两台机器会互相认定"对方还有这台"，行数一轮比一轮多。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// handleFederationBots 键集分页导出本节点自己的机器人配置。
func (app *App) handleFederationBots(w http.ResponseWriter, r *http.Request) {
	// 先验签再碰库存不存在：否则陌生人能靠 503/500 的差异探出这台机器有没有连库。
	peer, err := app.authenticateS2S(r, nil)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if peer.ID == "" {
		writeError(w, http.StatusForbidden, "unknown_node", "无法确认对端身份")
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	q := r.URL.Query()
	after, _ := strconv.ParseInt(q.Get("after_account_id"), 10, 64)
	if after < 0 {
		after = 0
	}
	limit := 0
	if v, err := strconv.Atoi(q.Get("limit")); err == nil {
		limit = v
	}

	bots, more, err := app.Store.ListBotsForNode(r.Context(), app.Config.NodeID, after, limit)
	if err != nil {
		if errors.Is(err, store.ErrDisabled) {
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
			return
		}
		slog.Error("federation: list bots failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "机器人配置查询失败")
		return
	}

	out := federation.BotPage{
		Node:  federation.NodeIDString(app.Config.NodeID),
		Realm: app.Config.Realm,
		Bots:  make([]federation.WireBot, 0, len(bots)),
		More:  more,
	}
	for _, b := range bots {
		out.Bots = append(out.Bots, toWireBot(b))
	}
	// no-store：这里面是密文 + 人设正文密文，任何中间层缓存都等于多存了一份。
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// toWireBot 把内部行转成线上格式。
//
// 密文列**原样复制字节**（[]byte → base64），不解密也不重新加密：AAD 只绑
// (bot_id, slot, field) 与 (bot_id, persona_id, field)，不含节点号，
// 所以同一把 KEK 下搬过去仍然解得开。重加密反而会引入"两端 KEK 不同"时
// 更隐蔽的失败（能写进去，但只有一边能读）。
func toWireBot(b store.RemoteBot) federation.WireBot {
	out := federation.WireBot{
		Profile: federation.WireBotProfile{
			AccountID:       b.Profile.AccountID,
			HomeNode:        b.Profile.HomeNode,
			Enabled:         b.Profile.Enabled,
			PrimarySlot:     b.Profile.PrimarySlot,
			FailoverEnabled: b.Profile.FailoverEnabled,
			ContextTurns:    b.Profile.ContextTurns,
			TimeoutMS:       b.Profile.TimeoutMS,
			RatePerMin:      b.Profile.RatePerMin,
			RoomRatePerMin:  b.Profile.RoomRatePerMin,
			MaxTriggers:     b.Profile.MaxTriggers,
			FallbackMode:    b.Profile.FallbackMode,
			FallbackText:    b.Profile.FallbackText,
			PersonaID:       b.Profile.PersonaID,
			CreatedAt:       b.Profile.CreatedAt,
			UpdatedAt:       b.Profile.UpdatedAt,
		},
		// 空数组而不是 nil：nil 在 JSON 里是 null，而接收端要把"这台机器人
		// 一个槽都没有"与"对端是旧版本、压根没这个字段"分开处理。
		Slots:    make([]federation.WireBotSlot, 0, len(b.Slots)),
		Personas: make([]federation.WireBotPersona, 0, len(b.Personas)),
	}
	for _, sl := range b.Slots {
		out.Slots = append(out.Slots, federation.WireBotSlot{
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
	for _, pr := range b.Personas {
		out.Personas = append(out.Personas, federation.WireBotPersona{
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
			ScanResult:    append([]byte(nil), pr.ScanResult...),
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
