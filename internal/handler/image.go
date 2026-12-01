package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type ImageHandler struct {
	service *service.ImageService
	slots   chan struct{}
}

func NewImageHandler(service *service.ImageService) *ImageHandler {
	return &ImageHandler{service: service, slots: make(chan struct{}, 4)}
}

func (h *ImageHandler) RegisterPublic(router *gin.Engine) {
	router.GET("/images/*path", h.image)
	router.GET("/image-thumbnails/*path", h.thumbnail)
}

func (h *ImageHandler) image(c *gin.Context) {
	rel := strings.TrimPrefix(c.Param("path"), "/")
	if path, err := h.service.LocalPath(rel); err == nil {
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
		c.File(path)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-c.Request.Context().Done():
		return
	}
	data, err := h.service.Bytes(c.Request.Context(), rel)
	if err != nil {
		writeError(c, http.StatusNotFound, errors.New("image not found"))
		return
	}
	c.Data(http.StatusOK, service.ContentType(rel), data)
}

func (h *ImageHandler) thumbnail(c *gin.Context) {
	rel := strings.TrimPrefix(c.Param("path"), "/")
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-c.Request.Context().Done():
		return
	}
	path, err := h.service.Thumbnail(c.Request.Context(), rel)
	if err != nil {
		writeError(c, http.StatusNotFound, errors.New("image not found"))
		return
	}
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.File(path)
}

func requestBaseURL(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if value := c.GetHeader("X-Forwarded-Proto"); value != "" {
		scheme = value
	}
	return scheme + "://" + c.Request.Host
}
