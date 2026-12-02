package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

func makeTestJWT(email string, plan string) string {
	payload, _ := json.Marshal(map[string]any{
		"https://api.openai.com/auth":    map[string]any{"chatgpt_plan_type": plan},
		"https://api.openai.com/profile": map[string]any{"email": email},
	})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestTextWithConversationLifecycleAndAccountPinning(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	ctx := context.Background()
	emailA := "a@example.com"
	emailB := "b@example.com"
	tokenA := makeTestJWT(emailA, "free")
	tokenB := makeTestJWT(emailB, "free")

	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{
		{AccessToken: tokenA, RefreshToken: "ref-a", Email: &emailA, AccountID: "acc-a", Type: "free", Status: "正常", CreatedAt: "2026-11-30T00:00:00Z"},
		{AccessToken: tokenB, RefreshToken: "ref-b", Email: &emailB, AccountID: "acc-b", Type: "free", Status: "正常", CreatedAt: "2026-11-30T00:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{DefaultModel: "auto"}
	cfg.Account.RemoveConversation = true
	accounts := NewAccountService(repo, cfg)
	catalog := NewCatalogService(accounts, cfg)
	ai := NewAIService(accounts, catalog, nil, cfg)

	type recordedCall struct {
		token    string
		convID   string
		parentID string
	}
	var calls []recordedCall
	turn := 0
	ai.runConv = func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		turn++
		calls = append(calls, recordedCall{token: token, convID: req.ConversationID, parentID: req.ParentMessageID})
		if req.Delta != nil {
			if err := req.Delta("reply-" + string(rune('0'+turn))); err != nil {
				return chatgpt.ConversationResult{}, err
			}
		}
		return chatgpt.ConversationResult{
			ConversationID: "cgpt-thread-1",
			MessageID:      "assistant-msg-" + string(rune('0'+turn)),
		}, nil
	}

	if _, err := ai.TextWithConversation(ctx, ConversationTurn{ExternalID: "  ", AssistantMessageID: "a1", Model: "auto", Messages: []map[string]any{{"role": "user", "content": "hi"}}}, nil); err == nil {
		t.Fatal("expected error for blank X-Conversation-Id")
	}
	if _, err := ai.TextWithConversation(ctx, ConversationTurn{ExternalID: "session-1", AssistantMessageID: "  ", Model: "auto", Messages: []map[string]any{{"role": "user", "content": "hi"}}}, nil); err == nil {
		t.Fatal("expected error for blank X-Assistant-Message-Id")
	}
	if _, err := ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:                 "session-1",
		AssistantMessageID:         "a1",
		PreviousAssistantMessageID: "other-provider-msg",
		Model:                      "auto",
		Messages:                   []map[string]any{{"role": "user", "content": "hi"}},
	}, nil); !errors.Is(err, ErrConversationMismatch) {
		t.Fatalf("expected ErrConversationMismatch on first turn with non-empty previous id, got %v", err)
	}

	// Turn 1: picks account A (lowest id) and creates binding with a1
	out1, err := ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:         "session-1",
		AssistantMessageID: "a1",
		Model:              "auto",
		Messages:           []map[string]any{{"role": "user", "content": "first"}},
	}, nil)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if out1 != "reply-1" {
		t.Fatalf("turn 1 output = %q", out1)
	}
	if len(calls) != 1 || calls[0].token != tokenA || calls[0].convID != "" || calls[0].parentID != "" {
		t.Fatalf("unexpected turn 1 call: %#v", calls)
	}

	// Turn 2 with mismatched or empty X-Previous-Assistant-Message-Id MUST reject with ErrConversationMismatch
	for _, prev := range []string{"", "wrong-id"} {
		_, err := ai.TextWithConversation(ctx, ConversationTurn{
			ExternalID:                 "session-1",
			AssistantMessageID:         "a2",
			PreviousAssistantMessageID: prev,
			Model:                      "auto",
			Messages:                   []map[string]any{{"role": "user", "content": "bad"}},
		}, nil)
		if !errors.Is(err, ErrConversationMismatch) {
			t.Fatalf("prev=%q: expected ErrConversationMismatch, got %v", prev, err)
		}
	}
	if len(calls) != 1 {
		t.Fatalf("mismatch should not hit upstream, got %d calls", len(calls))
	}

	// Turn 2 with matching previous id a1 stays pinned to account A and saves a2
	out2, err := ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:                 "session-1",
		AssistantMessageID:         "a2",
		PreviousAssistantMessageID: "a1",
		Model:                      "auto",
		Messages:                   []map[string]any{{"role": "user", "content": "second"}},
	}, nil)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if out2 != "reply-2" {
		t.Fatalf("turn 2 output = %q", out2)
	}
	if len(calls) != 2 || calls[1].token != tokenA || calls[1].convID != "cgpt-thread-1" || calls[1].parentID != "assistant-msg-1" {
		t.Fatalf("unexpected turn 2 call: %#v", calls[1])
	}

	// Failed turn 3 MUST NOT overwrite LastAssistantMessageID (remains a2)
	ai.runConv = func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		return chatgpt.ConversationResult{}, errors.New("temporary upstream failure")
	}
	if _, err := ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:                 "session-1",
		AssistantMessageID:         "a3-failed",
		PreviousAssistantMessageID: "a2",
		Model:                      "auto",
		Messages:                   []map[string]any{{"role": "user", "content": "retryable"}},
	}, nil); err == nil {
		t.Fatal("expected upstream failure")
	}
	saved, err := repo.ConversationByExternalID(ctx, "session-1")
	if err != nil || saved.LastAssistantMessageID != "a2" || saved.ParentMessageID != "assistant-msg-2" {
		t.Fatalf("failed turn mutated binding: %#v, err=%v", saved, err)
	}

	// Disable pinned account A -> Turn 3 MUST error with ErrPinnedAccountUnavailable instead of failing over to B
	if _, err := repo.UpdateAccount(ctx, emailA, map[string]any{"status": "禁用"}); err != nil {
		t.Fatal(err)
	}
	_, err = ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:                 "session-1",
		AssistantMessageID:         "a3",
		PreviousAssistantMessageID: "a2",
		Model:                      "auto",
		Messages:                   []map[string]any{{"role": "user", "content": "third"}},
	}, nil)
	if !errors.Is(err, ErrPinnedAccountUnavailable) {
		t.Fatalf("expected ErrPinnedAccountUnavailable when bound account is disabled, got %v", err)
	}

	// Re-enable A with missing refresh capability and simulate 401 -> must fail pinned, not switch to B
	if _, err := repo.UpdateAccount(ctx, emailA, map[string]any{"status": "正常", "refresh_token": ""}); err != nil {
		t.Fatal(err)
	}
	ai.runConv = func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
		calls = append(calls, recordedCall{token: token, convID: req.ConversationID, parentID: req.ParentMessageID})
		return chatgpt.ConversationResult{}, &chatgpt.UpstreamHTTPError{StatusCode: http.StatusUnauthorized, Context: "/backend-api/f/conversation"}
	}
	_, err = ai.TextWithConversation(ctx, ConversationTurn{
		ExternalID:                 "session-1",
		AssistantMessageID:         "a4",
		PreviousAssistantMessageID: "a2",
		Model:                      "auto",
		Messages:                   []map[string]any{{"role": "user", "content": "fourth"}},
	}, nil)
	if !errors.Is(err, ErrPinnedAccountUnavailable) {
		t.Fatalf("expected ErrPinnedAccountUnavailable after unrefreshable 401, got %v", err)
	}
	if len(calls) != 3 || calls[2].token != tokenA {
		t.Fatalf("expected single attempt on pinned account A, got %#v", calls)
	}
}
