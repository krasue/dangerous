package httpapi

// 发版播报的管理员入口（v0.44.0）。
//
// 注：本文件的文件级说明不写成 package 注释 —— 包的文档在 app.go。
//
// 启动时会自动播报一次（见 push.AnnounceOnStartup），这个接口只解决启动路径
// 覆盖不到的两件事：
//
//  1. **重推**。上一次播报可能「抢到了播报权但一条都没发出去」——推送服务整段
//     挂了、VAPID 临时配错、订阅表被清过。留痕表里那一行已经写下了，自动路径
//     不会再播第二次（这是刻意的：宁可漏一次也不要每次重启都骚扰全站）。
//     所以重推必须是一个**显式的人的决定**，这就是本接口存在的全部理由。
//  2. **补播历史版本**。比如刚接管一台机器，想把「当前版本已发布」告诉本节点订阅者。
//
// 🔴 这个接口会向全站飘通知，权限只能是管理员（withAdmin + handler 内二次判定）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
)

// announceAuditAction 是写进 admin_audit 的动作名。
//
// 🔴 迁移 0038 的 admin_audit_action_check 必须包含它，否则真库上 23514 →
// 接口 500（fake DB 的单测不会暴露这一点）。回归用例见
// TestMigration0038AuditWhitelistKeepsAllPreviousValues。
const announceAuditAction = "version_announce"

// announceAdminTimeout 是手动播报的整体超时。
//
// 为什么不用请求自带的 deadline：几千条订阅要发几十秒，而 http.Server 的
// WriteTimeout 是 15 秒、nginx 也可能先断。广播一旦跟着请求 ctx 一起取消，
// 结果就是「一部分人收到、一部分没收到」且**没法续传**（重推会给前面的人发第二遍）。
// 所以广播跑在一个脱离请求取消的 ctx 上：客户端断开只影响它能不能看到结果，
// 不影响这次播报跑完。
const announceAdminTimeout = 5 * time.Minute

// maxAnnounceBodyBytes 是请求体上限。这里只有一个版本号字符串，1 MiB 太宽松。
const maxAnnounceBodyBytes = 4 << 10

type announceVersionRequest struct {
	// Version 为空表示「用当前服务端版本」。
	Version string `json:"version"`
}

// handleAdminAnnounceVersion 手动触发一次发版播报（仅管理员）。
//
// 响应字段是给管理员看的事实，不是装饰：
//   - sent / failed：这次真的发出去多少条（sent=0 时先查订阅表，别怀疑代码）；
//   - already_announced：调用前这一版是否已经播过。true 且 sent>0 = 这就是一次重推。
func (app *App) handleAdminAnnounceVersion(w http.ResponseWriter, r *http.Request, admin store.Account) {
	// 双保险：路由已经过 withAdmin，这里再判一次。这个接口能给全站飘通知，
	// 任何一次「顺手把它挂到 withApprover 下面」的改动都不该静默提权。
	if !admin.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "需要管理员权限")
		return
	}
	if app.Announcer == nil {
		// 未配 VAPID / 无数据库：没有可发的通道，明确 503 而不是回 200 sent=0。
		writeError(w, http.StatusServiceUnavailable, "push_disabled", "服务端未启用消息推送")
		return
	}

	version, ok := decodeAnnounceVersion(w, r, app.Version)
	if !ok {
		return
	}
	if !push.AnnounceableVersion(version) {
		// 与启动路径共用同一个判据。dev / 空串 / 两段版本在这里也必须被拒：
		// 否则管理员一次手滑就能用 "dev" 给全站推一条「新版本 dev 已发布」。
		writeError(w, http.StatusBadRequest, "invalid_version",
			"版本号必须是形如 v1.2.3 的发布版本")
		return
	}

	// 脱离请求取消的 ctx（理由见 announceAdminTimeout 注释）。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), announceAdminTimeout)
	defer cancel()

	res, err := app.Announcer.Announce(ctx, version, true)
	switch {
	case errors.Is(err, push.ErrAnnouncementInFlight):
		// 连点 / 并发调用：明确告诉调用方「已经有一轮在跑」，不是失败。
		writeError(w, http.StatusConflict, "announce_in_flight", "已有一轮播报正在进行，请稍后查看")
		return
	case errors.Is(err, push.ErrVersionNotAnnounceable):
		writeError(w, http.StatusBadRequest, "invalid_version", "版本号必须是形如 v1.2.3 的发布版本")
		return
	case errors.Is(err, push.ErrAnnouncerUnavailable):
		writeError(w, http.StatusServiceUnavailable, "push_disabled", "服务端未启用消息推送")
		return
	case errors.Is(err, push.ErrPushDisabled), errors.Is(err, push.ErrBroadcastUnsupported):
		writeError(w, http.StatusServiceUnavailable, "push_disabled", "服务端未启用消息推送")
		return
	case err != nil:
		// 部分订阅已经发出去过：如实记审计，别让「发了但报错」变成没人知道的账。
		app.auditAnnounceVersion(ctx, admin.ID, version, res, err)
		writeError(w, http.StatusInternalServerError, "internal", "播报失败，请查看服务端日志")
		return
	}

	app.auditAnnounceVersion(ctx, admin.ID, version, res, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":           res.Version,
		"sent":              res.Sent,
		"failed":            res.Failed,
		"already_announced": res.AlreadyAnnounced,
	})
}

// decodeAnnounceVersion 读请求体里的 version。
//
// 与 decodeJSON 的差别只有一个：**允许空请求体**。需求是「body 省略则用当前版本」，
// 而 decodeJSON 遇到空体会直接 400，所以这里单独读。
func decodeAnnounceVersion(w http.ResponseWriter, r *http.Request, fallback string) (string, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAnnounceBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体过大或读取失败")
		return "", false
	}
	version := ""
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
		var req announceVersionRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
			return "", false
		}
		version = strings.TrimSpace(req.Version)
	}
	if version == "" {
		version = strings.TrimSpace(fallback)
	}
	return version, true
}

// auditAnnounceVersion 写一条 admin_audit 留痕。
//
// 用 `_ =` 之外的形式：审计写失败要留 Warn（这个项目里「静默吞掉审计错误」
// 是明确的返工点，见 bot_bugfix_test.go）。但审计失败也不该把已经发出去的
// 播报报成 500 —— 那会让管理员以为没发、于是再点一次，用户收到两条。
func (app *App) auditAnnounceVersion(ctx context.Context, adminID int64, version string,
	res push.AnnounceResult, cause error) {
	if app.Store == nil {
		return // 无数据库模式：本来就没有 admin_audit 可写
	}
	note := "手动触发发版播报"
	detail := fmt.Sprintf("version=%s sent=%d failed=%d already_announced=%v",
		res.Version, res.Sent, res.Failed, res.AlreadyAnnounced)
	if cause != nil {
		note = "手动触发发版播报（失败）"
		detail += " err=" + cause.Error()
	}
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := app.Store.InsertAudit(actx, adminID, nil, announceAuditAction, note, detail); err != nil {
		// 只记动作名与管理员，不记 detail：detail 里目前只有版本号，但
		// 「日志里永远不带推送内容」这条线不值得为省一行日志去试。
		slog.Warn("发版播报审计写入失败",
			"action", announceAuditAction, "admin_id", adminID, "err", err)
	}
}
