package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/gin-gonic/gin"
)

func makeHandlerTestJWT(email string) string {
	payload, _ := json.Marshal(map[string]any{
		"https://api.openai.com/auth":    map[string]any{"chatgpt_plan_type": "free"},
		"https://api.openai.com/profile": map[string]any{"email": email},
	})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func setupChatHandlerTest(t *testing.T, runner service.ConversationRunner) (*gin.Engine, *repository.Repository) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })

	email := "user@example.com"
	if _, _, err := repo.SaveAccounts(context.Background(), []repository.Account{{
		AccessToken:  makeHandlerTestJWT(email),
		RefreshToken: "refresh-token",
		Email:        &email,
		AccountID:    "acc-1",
		Type:         "free",
		Status:       "正常",
		CreatedAt:    "2026-11-30T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		DefaultModel: "auto",
		SystemPrompt: "global system prompt that must be ignored",
	}
	accounts := service.NewAccountService(repo, cfg)
	catalog := service.NewCatalogService(accounts, cfg)
	ai := service.NewAIService(accounts, catalog, nil, cfg).WithConversationRunner(runner)

	engine := gin.New()
	v1 := engine.Group("/v1")
	NewAIHandler(ai).RegisterRoutes(v1)
	return engine, repo
}

func TestChatCompletionsRequiresHeadersAndContinuityAndStripsTools(t *testing.T) {
	var captured []chatgpt.ConversationRequest
	failNext := false
	engine, repo := setupChatHandlerTest(t, func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		if failNext {
			failNext = false
			return chatgpt.ConversationResult{}, errors.New("upstream error")
		}
		captured = append(captured, req)
		reply := "reply-" + string(rune('0'+len(captured)))
		if req.Delta != nil {
			if err := req.Delta(reply); err != nil {
				return chatgpt.ConversationResult{}, err
			}
		}
		return chatgpt.ConversationResult{
			ConversationID: "cgpt-conv-100",
			MessageID:      "assistant-id-" + string(rune('0'+len(captured))),
		}, nil
	})

	// 1. Missing X-Conversation-Id -> 400
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing X-Conversation-Id status = %d, body = %s", w.Code, w.Body.String())
	}

	// 2. Missing X-Assistant-Message-Id -> 400
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing X-Assistant-Message-Id status = %d, body = %s", w.Code, w.Body.String())
	}

	// 3. First turn with non-empty X-Previous-Assistant-Message-Id -> 409
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	req.Header.Set("X-Previous-Assistant-Message-Id", "other-provider-0")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), service.ErrConversationMismatch.Error()) {
		t.Fatalf("unexpected previous id on first turn status = %d, want 409 with message %q, body = %s", w.Code, service.ErrConversationMismatch.Error(), w.Body.String())
	}

	// 4. No user role message -> 400
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"system","content":"sys only"},{"role":"assistant","content":"prev"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing user message status = %d, body = %s", w.Code, w.Body.String())
	}

	// 5. Turn 1: multi-turn + system + tools -> strips tools, drops system & old turns, forwards only last user message
	payload, _ := json.Marshal(map[string]any{
		"model": "auto",
		"messages": []any{
			map[string]any{"role": "system", "content": "client system prompt"},
			map[string]any{"role": "user", "content": "old question"},
			map[string]any{"role": "assistant", "content": "old answer"},
			map[string]any{"role": "user", "content": "latest question"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "get_weather", "parameters": map[string]any{"type": "object"}}},
			map[string]any{"type": "web_search"},
		},
		"tool_choice": "required",
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("turn 1 status = %d, body = %s", w.Code, w.Body.String())
	}
	if len(captured) != 1 {
		t.Fatalf("captured = %d, want 1", len(captured))
	}
	if captured[0].Search {
		t.Fatal("search should not be enabled from stripped tools")
	}
	if len(captured[0].Messages) != 1 || captured[0].Messages[0]["role"] != "user" || captured[0].Messages[0]["content"] != "latest question" {
		t.Fatalf("unexpected forwarded messages: %#v", captured[0].Messages)
	}
	var resp1 map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	choice1 := resp1["choices"].([]any)[0].(map[string]any)
	if choice1["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %v, want stop", choice1["finish_reason"])
	}
	if choice1["message"].(map[string]any)["tool_calls"] != nil {
		t.Fatalf("tool_calls should not be emitted: %#v", choice1)
	}

	// 6. Turn 2 with mismatched or missing X-Previous-Assistant-Message-Id (stream=true & stream=false) -> 409
	for _, streamFlag := range []string{"false", "true"} {
		for _, prev := range []string{"", "switched-provider-msg"} {
			req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","stream":`+streamFlag+`,"messages":[{"role":"user","content":"second turn"}]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Conversation-Id", "client-conv-1")
			req.Header.Set("X-Assistant-Message-Id", "msg-2")
			if prev != "" {
				req.Header.Set("X-Previous-Assistant-Message-Id", prev)
			}
			w = httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), service.ErrConversationMismatch.Error()) {
				t.Fatalf("stream=%s prev=%q status = %d, want 409 with message %q, body = %s", streamFlag, prev, w.Code, service.ErrConversationMismatch.Error(), w.Body.String())
			}
		}
	}

	// 7. Failed Turn 2 leaves stored assistant ID at msg-1
	failNext = true
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"second turn fail"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-2-failed")
	req.Header.Set("X-Previous-Assistant-Message-Id", "msg-1")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("failed turn status = %d, want 502, body = %s", w.Code, w.Body.String())
	}

	// 8. Streaming Turn 2 retry with previous=msg-1 succeeds and updates stored assistant ID to msg-2
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","stream":true,"messages":[{"role":"system","content":"ignored"},{"role":"user","content":"second turn"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-2")
	req.Header.Set("X-Previous-Assistant-Message-Id", "msg-1")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("turn 2 status = %d, body = %s", w.Code, w.Body.String())
	}
	if len(captured) != 2 {
		t.Fatalf("captured = %d, want 2", len(captured))
	}
	if captured[1].ConversationID != "cgpt-conv-100" || captured[1].ParentMessageID != "assistant-id-1" {
		t.Fatalf("turn 2 did not reuse conversation: %#v", captured[1])
	}
	if !strings.Contains(w.Body.String(), "reply-2") || !strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("unexpected SSE body: %s", w.Body.String())
	}

	// 9. Disabling the bound account causes HTTP 409 Conflict even when stream=true
	if _, err := repo.UpdateAccount(context.Background(), "user@example.com", map[string]any{"status": "禁用"}); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"third turn"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "client-conv-1")
	req.Header.Set("X-Assistant-Message-Id", "msg-3")
	req.Header.Set("X-Previous-Assistant-Message-Id", "msg-2")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("disabled pinned account status = %d, want 409, body = %s", w.Code, w.Body.String())
	}
}

func TestChatCompletionsReturnsSearchCitationsInSyncAndStreamResponses(t *testing.T) {
	citations := []protocol.SearchCitation{
		{
			URL:         "https://developer.android.com/latest-updates/",
			Title:       "Android latest updates \u00a0|\u00a0 Latest updates \u00a0|\u00a0 Android Developers",
			SourceName:  "Android Developers",
			Attribution: "developer.android.com",
		},
		{
			URL:         "https://developer.android.com/about/versions/18/release-notes",
			Title:       "Release notes \u00a0|\u00a0 Android Developers",
			SourceName:  "Android Developers",
			Attribution: "developer.android.com",
		},
		{
			URL:         "https://mobile-vitals.com/platform/android/latest-version",
			Title:       "Latest Android Version: 17 (Dec 2026) | Mobile Vitals",
			SourceName:  "Mobile Vitals",
			Attribution: "mobile-vitals.com",
		},
	}
	turn := 0
	engine, _ := setupChatHandlerTest(t, func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		turn++
		if req.Delta != nil {
			if err := req.Delta("Android 17 is out."); err != nil {
				return chatgpt.ConversationResult{}, err
			}
		}
		return chatgpt.ConversationResult{
			ConversationID: "cgpt-search-1",
			MessageID:      "asst-" + string(rune('0'+turn)),
			Citations:      citations,
		}, nil
	})

	// 1. Non-streaming response includes choices[0].message.annotations
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"latest android"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "conv-sync-citations")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("sync status = %d, body = %s", w.Code, w.Body.String())
	}
	var syncResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &syncResp); err != nil {
		t.Fatal(err)
	}
	msg := syncResp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	annotations, ok := msg["annotations"].([]any)
	if !ok || len(annotations) != 3 {
		t.Fatalf("sync annotations = %#v, want 3 items", msg["annotations"])
	}
	first := annotations[0].(map[string]any)
	if first["type"] != "url_citation" {
		t.Fatalf("annotation type = %v, want url_citation", first["type"])
	}
	firstCitation := first["url_citation"].(map[string]any)
	if firstCitation["url"] != "https://developer.android.com/latest-updates/" ||
		firstCitation["title"] != "Android latest updates  |  Latest updates  |  Android Developers" {
		t.Fatalf("unexpected sync citation: %#v", firstCitation)
	}

	// 2. Streaming response emits delta.annotations chunk before finish_reason=stop
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"latest android"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "conv-stream-citations")
	req.Header.Set("X-Assistant-Message-Id", "msg-2")
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", w.Code, w.Body.String())
	}
	var streamAnnotations []any
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("invalid SSE JSON %q: %v", payload, err)
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		delta, _ := choices[0].(map[string]any)["delta"].(map[string]any)
		if anns, ok := delta["annotations"].([]any); ok {
			streamAnnotations = anns
		}
	}
	if len(streamAnnotations) != 3 {
		t.Fatalf("stream annotations = %#v, want 3 items; body:\n%s", streamAnnotations, w.Body.String())
	}
}

func TestChatCompletionsStripsConfiguredTagsAndConvertsLinks(t *testing.T) {
	chunks := []string{
		"MCP 是开放协议 ",
		"<Ci",
		`te id="1"/>`,
		"。\n详情见 <Li",
		`nk url="https://modelcontextprotocol.io/" `,
		`title="Model Context Protocol（MCP）"/>`,
		" <my",
		"tag>需要隐藏</my",
		"tag>",
		"<Cite>也要删除</Cite>。",
	}
	wantText := "MCP 是开放协议。\n详情见 [Model Context Protocol（MCP）](https://modelcontextprotocol.io/)。"

	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	email := "user@example.com"
	token := makeHandlerTestJWT(email)
	if _, _, err := repo.SaveAccounts(context.Background(), []repository.Account{
		{AccessToken: token, RefreshToken: "refresh-1", Email: &email, AccountID: "acc-1", Type: "plus", Status: "正常", CreatedAt: "2026-11-30T00:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		APIKey:       "test-key",
		DefaultModel: "auto",
		MaxUploadMB:  50,
		StripTags:    []string{"Cite", "mytag"},
		Cache:        config.CacheSettings{NormalizeMessages: true, DropAdjacentDuplicates: true},
	}
	accounts := service.NewAccountService(repo, cfg)
	catalog := service.NewCatalogService(accounts, cfg)
	ai := service.NewAIService(accounts, catalog, nil, cfg).WithConversationRunner(func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		if req.Delta != nil {
			for _, chunk := range chunks {
				if err := req.Delta(chunk); err != nil {
					return chatgpt.ConversationResult{}, err
				}
			}
		}
		return chatgpt.ConversationResult{
			ConversationID: "cgpt-clean-1",
			MessageID:      "asst-clean-1",
		}, nil
	})
	gin.SetMode(gin.TestMode)
	customEngine := gin.New()
	customEngine.POST("/v1/chat/completions", NewAIHandler(ai).chat)

	// 1. Non-streaming
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"mcp"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "conv-clean-sync")
	req.Header.Set("X-Assistant-Message-Id", "msg-1")
	w := httptest.NewRecorder()
	customEngine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("sync status = %d, body = %s", w.Code, w.Body.String())
	}
	var syncResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &syncResp); err != nil {
		t.Fatal(err)
	}
	gotSync := syncResp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if gotSync != wantText {
		t.Fatalf("sync content = %q, want %q", gotSync, wantText)
	}

	// 2. Streaming
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"mcp"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Conversation-Id", "conv-clean-stream")
	req.Header.Set("X-Assistant-Message-Id", "msg-2")
	w = httptest.NewRecorder()
	customEngine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", w.Code, w.Body.String())
	}
	var streamed strings.Builder
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("invalid SSE JSON %q: %v", payload, err)
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		delta, _ := choices[0].(map[string]any)["delta"].(map[string]any)
		if content, ok := delta["content"].(string); ok {
			streamed.WriteString(content)
		}
	}
	if streamed.String() != wantText {
		t.Fatalf("streamed content = %q, want %q\nbody:\n%s", streamed.String(), wantText, w.Body.String())
	}
}
