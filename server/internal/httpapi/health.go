package httpapi

import (
	"context"
	"net/http"
	"runtime"
	"time"
)

// healthResponse 与 proto/api/v1/common.proto 中的 HealthResponse 保持字段同步。
type healthResponse struct {
	Status    string `json:"status"`
	Version   string `json:"version"`
	GoVersion string `json:"go_version"`
	Database  string `json:"database"`
	Time      string `json:"time"`
}

// readyResponse 是严格的就绪探针响应。
type readyResponse struct {
	Status   string `json:"status"`
	Version  string `json:"version"`
	Database string `json:"database"`
}

// stateOf 返回数据库状态："up" / "down" / "disabled"。
func (app *App) stateOf(ctx context.Context) string {
	if app.DBState == nil {
		return "disabled"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return app.DBState(probeCtx)
}

// handleHealth 只反映进程存活；数据库故障降级为 degraded 但仍返回 200。
func (app *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	db := app.stateOf(r.Context())
	status := "ok"
	if db == "down" {
		status = "degraded"
	}
	writeJSON(w, http.StatusOK, healthResponse{
		Status:    status,
		Version:   app.Version,
		GoVersion: runtime.Version(),
		Database:  db,
		Time:      time.Now().UTC().Format(time.RFC3339),
	})
}

// handleReady 是就绪探针：数据库 down 时返回 503，供流量摘挂。
func (app *App) handleReady(w http.ResponseWriter, r *http.Request) {
	db := app.stateOf(r.Context())
	code, status := http.StatusOK, "ready"
	if db == "down" {
		code, status = http.StatusServiceUnavailable, "not_ready"
	}
	writeJSON(w, code, readyResponse{Status: status, Version: app.Version, Database: db})
}
