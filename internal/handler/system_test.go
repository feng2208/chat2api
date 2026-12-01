package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type stubHealthChecker struct {
	pingErr    error
	summary    map[string]int64
	summaryErr error
}

func (s stubHealthChecker) Ping(context.Context) error { return s.pingErr }

func (s stubHealthChecker) AccountSummary(context.Context) (map[string]int64, error) {
	return s.summary, s.summaryErr
}

func TestSystemEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Version: "2.1.0", MaxUploadMB: 50}
	auth := service.NewAuthService("secret")

	t.Run("public healthz ok and version", func(t *testing.T) {
		engine := gin.New()
		h := NewSystemHandler(cfg, stubHealthChecker{})
		h.RegisterPublic(engine)

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["status"] != "ok" || body["version"] != "2.1.0" {
			t.Fatalf("unexpected body: %#v", body)
		}

		req = httptest.NewRequest(http.MethodGet, "/version", nil)
		rec = httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("version status = %d", rec.Code)
		}
	})

	t.Run("public healthz db error returns 503", func(t *testing.T) {
		engine := gin.New()
		h := NewSystemHandler(cfg, stubHealthChecker{pingErr: errors.New("db down")})
		h.RegisterPublic(engine)

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("authenticated api health", func(t *testing.T) {
		engine := gin.New()
		h := NewSystemHandler(cfg, stubHealthChecker{summary: map[string]int64{"total": 2, "active": 2}})
		api := engine.Group("/api", Identity(auth))
		h.RegisterRoutes(api)

		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec = httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("authenticated status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})
}
