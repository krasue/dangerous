package httpapi

import (
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/store"
)

// handleAdminRelayUsage 是中继用量聚合（GET /api/v1/admin/calls/relay-usage）。
//
// 🔴 三条由产品拍板的边界（Q8 / §13.3 N1），实现不得越过：
//  1. **只读**：不写 admin_audit（admin_audit_action_check 的白名单本版不加值），
//     不改任何通话状态。
//  2. **不做任何拦截**：本版不设配额上限，「用量超了会怎样」这个问题在本版
//     不存在。预埋拦截逻辑没人测，将来加护栏时它会以"看起来能用"的形态误导实现者。
//  3. **按 media_type 分开出数**：语音与视频的成本差一个数量级，合成一个总数
//     会让「视频把带宽吃光了」在账面上看不出来。
//
// 默认时间窗是最近 7 天：不给 from/to 时返回空表是最难用的默认值
// （运维第一眼看到「什么都没有」会以为接口坏了）。
func (app *App) handleAdminRelayUsage(w http.ResponseWriter, r *http.Request, a store.Account) {
	q := r.URL.Query()
	now := time.Now().UTC()
	to := now
	from := now.Add(-7 * 24 * time.Hour)
	if raw := q.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "from 必须是 RFC3339 时间")
			return
		}
		from = t
	}
	if raw := q.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "to 必须是 RFC3339 时间")
			return
		}
		to = t
	}
	if !from.Before(to) {
		writeError(w, http.StatusBadRequest, "bad_request", "from 必须早于 to")
		return
	}
	groupBy := q.Get("group_by")
	if groupBy != "day" {
		// 任何非法值都落回 account：这是 handler 校验后的兜底，
		// 不是给前端留的开关（前端永远只会传 account 或 day）。
		groupBy = "account"
	}

	rows, err := app.Store.RelayUsage(r.Context(), from, to, groupBy)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"bucket":          row.Bucket,
			"account_id":      row.AccountID,
			"username":        row.Username,
			"media_type":      row.MediaType,
			"calls":           row.Calls,
			"relay_ms":        row.RelayMS,
			"relay_bytes_in":  row.RelayBytesIn,
			"relay_bytes_out": row.RelayBytesOut,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":    items,
		"group_by": groupBy,
		"from":     store.TimeString(from),
		"to":       store.TimeString(to),
	})
}
