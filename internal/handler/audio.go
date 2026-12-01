package handler

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

// AudioHandler 提供 OpenAI 兼容的语音接口：
//
//	POST /v1/audio/speech          文本转语音（ChatGPT 官网 voice 模型）
//	POST /v1/audio/transcriptions  语音转文本
type AudioHandler struct {
	service *service.AudioService
}

func NewAudioHandler(audio *service.AudioService) *AudioHandler {
	return &AudioHandler{service: audio}
}

func (h *AudioHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.POST("/audio/speech", h.speech)
	router.POST("/audio/transcriptions", h.transcriptions)
}

func (h *AudioHandler) speech(c *gin.Context) {
	var body struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		Voice          string `json:"voice"`
		ResponseFormat string `json:"response_format"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请求体不是合法的 JSON"))
		return
	}
	if strings.TrimSpace(body.Input) == "" {
		writeError(c, http.StatusBadRequest, errors.New("input is required"))
		return
	}
	if body.Model == "" {
		body.Model = "gpt-tts"
	}
	data, contentType, err := h.service.Speech(c.Request.Context(), service.SpeechRequest{Input: body.Input, Voice: body.Voice, Model: body.Model, Format: body.ResponseFormat})
	if err != nil {
		writeError(c, http.StatusBadGateway, err)
		return
	}
	c.Data(http.StatusOK, contentType, data)
}

func (h *AudioHandler) transcriptions(c *gin.Context) {
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		writeError(c, http.StatusBadRequest, errors.New("file is required"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	if len(data) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("上传的音频是空的"))
		return
	}
	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	text, err := h.service.Transcribe(c.Request.Context(), data, header.Filename, contentType)
	if err != nil {
		writeError(c, http.StatusBadGateway, err)
		return
	}
	if c.PostForm("response_format") == "text" {
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(text))
		return
	}
	c.JSON(http.StatusOK, gin.H{"text": text})
}
