// Package httpapi 挂载 HTTP 路由。
package httpapi

import (
	"context"
	"encoding/json"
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

// DBStateFunc 返回 "up" / "down"；nil 表示未配置数据库。
type DBStateFunc func(context.Context) string

// NewRouter 挂载存活探针 /healthz 与就绪探针 /readyz。
// /healthz 只反映进程存活，数据库故障降级为 degraded 但仍返回 200；
// /readyz 在数据库 down 时返回 503，供流量摘挂使用。
func NewRouter(version string, dbState DBStateFunc) http.Handler {
	mux := http.NewServeMux()

	stateOf := func(r *http.Request) string {
		if dbState == nil {
			return "disabled"
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		return dbState(ctx)
	}

	health := func(w http.ResponseWriter, r *http.Request) {
		db := stateOf(r)
		status := "ok"
		if db == "down" {
			status = "degraded"
		}
		writeJSON(w, http.StatusOK, healthResponse{
			Status:    status,
			Version:   version,
			GoVersion: runtime.Version(),
			Database:  db,
			Time:      time.Now().UTC().Format(time.RFC3339),
		})
	}

	ready := func(w http.ResponseWriter, r *http.Request) {
		db := stateOf(r)
		code, status := http.StatusOK, "ready"
		if db == "down" {
			code, status = http.StatusServiceUnavailable, "not_ready"
		}
		writeJSON(w, code, readyResponse{Status: status, Version: version, Database: db})
	}

	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /api/healthz", health)
	mux.HandleFunc("GET /readyz", ready)
	mux.HandleFunc("GET /api/readyz", ready)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
