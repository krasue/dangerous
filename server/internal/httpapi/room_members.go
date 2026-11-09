package httpapi

// 群成员轻量搜索（v0.20.0）：给前端「@ 选择器」用。
//
// 为什么单独一个文件、单独一条路由，而不是改 rooms.go：
//   - rooms.go 的 /rooms/{id} 详情是「打开群资料页」用的一次性全量拉取；
//   - 选择器是「边打字边刷新」的高频轻量查询，必须限流 + 强制分页，
//     两者混在一个 handler 里必然出现「为了给选择器加 limit 把详情页也改了」的耦合。
//
// 只读、只返回 @ 真正需要的字段（id / username / nickname / avatar_object /
// account_kind / role），绝不带 phone_* / 全局 role / status。

import (
	"net/http"
	"strings"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

const (
	// memberSearchDefaultLimit 是未指定 limit 时返回的成员数。
	memberSearchDefaultLimit = 30
	// memberSearchMaxLimit 是硬上限：群成员上限 2000，绝不允许一次吐全量。
	memberSearchMaxLimit = 50
	// memberSearchMaxQueryRunes 是关键字长度上限，防止把超长串灌进 ILIKE。
	memberSearchMaxQueryRunes = 32
)

// handleSearchRoomMembers 处理 GET /api/v1/rooms/{id}/members?q=&limit=。
//
// 权限：必须是该群当前成员（与 rooms.go 的 handleGetRoom 同款判定）。
// 语义：
//   - q 为空 → 返回最近加入的 limit 个成员（打开选择器就有内容可点）；
//   - q 非空 → nickname / username 的 ILIKE 子串匹配；
//   - limit 缺省 30、上限 50（服务端钳制，不信客户端）。
func (app *App) handleSearchRoomMembers(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
	if err != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if runes := []rune(q); len(runes) > memberSearchMaxQueryRunes {
		q = string(runes[:memberSearchMaxQueryRunes])
	}
	limit := parseQueryInt(r.URL.Query().Get("limit"), memberSearchDefaultLimit)
	if limit <= 0 {
		limit = memberSearchDefaultLimit
	}
	if limit > memberSearchMaxLimit {
		limit = memberSearchMaxLimit
	}

	rows, err := app.Store.SearchRoomMembers(r.Context(), roomID, q, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.RoomMemberBrief, 0, len(rows))
	for _, m := range rows {
		out = append(out, view.RoomMemberBrief{
			ID: m.ID, Username: m.Username, Nickname: m.Nickname,
			AvatarObject: m.AvatarObject, AccountKind: m.AccountKind, Role: m.Role,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out, "limit": limit})
}
