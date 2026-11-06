// Package httpapi 挂载 HTTP 路由。
package httpapi

import (
	"encoding/json"
	"net/http"
	"runtime"
)

// healthResponse 与 proto/api/v1/common.proto 中的 HealthResponse 字段保持一致。
// v0.1.0 先手写结构体，后续接入 Protobuf 生成代码后替换。
type healthResponse struct {
	Status    string `json:"status"`
	Version   string `json:"version"`
	GoVersion string `json:"go_version"`
}

// NewRouter 返回骨架路由。
// /healthz 供本机与容器探针使用；/api/healthz 供 Vite 开发代理使用。
func NewRouter(version string) http.Handler {
	mux := http.NewServeMux()

	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(healthResponse{
			Status:    "ok",
			Version:   version,
			GoVersion: runtime.Version(),
		})
	}

	mux.HandleFunc("GET /healthz", h)
	mux.HandleFunc("GET /api/healthz", h)
	return mux
}
