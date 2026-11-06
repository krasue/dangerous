package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func newTestApp(version string, db DBStateFunc) *App {
	return &App{Version: version, DBState: db}
}

func TestHealthzWithoutDatabase(t *testing.T) {
	rec := get(t, NewRouter(newTestApp("v0.2.0", nil)), "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	var body healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if body.Status != "ok" || body.Version != "v0.2.0" || body.Database != "disabled" {
		t.Fatalf("unexpected body: %+v", body)
	}
	if body.Time == "" || body.GoVersion == "" {
		t.Fatalf("missing time/go_version: %+v", body)
	}
	if ct := rec.Header().Get("Cache-Control"); ct != "no-store" {
		t.Fatalf("want no-store, got %q", ct)
	}
}

func TestHealthzWithDatabaseUp(t *testing.T) {
	h := NewRouter(newTestApp("v0.2.0", func(context.Context) string { return "up" }))
	var body healthResponse
	if err := json.Unmarshal(get(t, h, "/api/healthz").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Database != "up" || body.Status != "ok" {
		t.Fatalf("unexpected body: %+v", body)
	}
}

func TestReadyzDegradesOnlyWhenDatabaseDown(t *testing.T) {
	down := NewRouter(newTestApp("v0.2.0", func(context.Context) string { return "down" }))
	if rec := get(t, down, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("down: want 503, got %d", rec.Code)
	}
	// 存活探针仍应 200，只是标记 degraded。
	rec := get(t, down, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz: want 200, got %d", rec.Code)
	}
	var body healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "degraded" || body.Database != "down" {
		t.Fatalf("unexpected body: %+v", body)
	}

	disabled := NewRouter(newTestApp("v0.2.0", nil))
	if rec := get(t, disabled, "/api/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("disabled: want 200, got %d", rec.Code)
	}
}
