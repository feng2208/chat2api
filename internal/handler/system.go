package handler

import (
	"context"
	"net/http"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/gin-gonic/gin"
)

type HealthChecker interface {
	Ping(ctx context.Context) error
	AccountSummary(ctx context.Context) (map[string]int64, error)
}

type SystemHandler struct {
	config *config.Config
	health HealthChecker
}

func NewSystemHandler(config *config.Config, health HealthChecker) *SystemHandler {
	return &SystemHandler{config: config, health: health}
}

func (h *SystemHandler) RegisterPublic(router *gin.Engine) {
	router.GET("/version", h.version)
	router.GET("/healthz", h.healthz)
}

func (h *SystemHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/health", h.apiHealth)
}

func (h *SystemHandler) version(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"version": h.config.Version})
}

func (h *SystemHandler) healthz(c *gin.Context) {
	if err := h.health.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "version": h.config.Version})
}

func (h *SystemHandler) apiHealth(c *gin.Context) {
	if err := h.health.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": err.Error()})
		return
	}
	summary, err := h.health.AccountSummary(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "version": h.config.Version, "accounts": summary})
}
