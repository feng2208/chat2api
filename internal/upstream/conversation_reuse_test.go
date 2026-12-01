package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestRunConversationContinuationPayloads(t *testing.T) {
	bootstrapAt = time.Now()
	bootstrapCompleted = true
	bootstrapBuild = "test-build"
	bootstrapVersion = "test-version"

	var prepareBodies []map[string]any
	var convBodies []map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/sentinel/chat-requirements/prepare", "/backend-api/sentinel/chat-requirements/finalize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"req-token","turnstile":{"required":false},"proofofwork":{"required":false}}`))
		case "/backend-api/f/conversation/prepare":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prepareBodies = append(prepareBodies, body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"conduit_token":"conduit-1"}`))
		case "/backend-api/f/conversation":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			convBodies = append(convBodies, body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"data: {\"conversation_id\":\"cgpt-conv-99\",\"message\":{\"id\":\"assistant-msg-2\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]}}}\n\n" +
					"data: [DONE]\n\n",
			))
		case "/backend-api/conversations/cgpt-conv-99":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"messages":[{"id":"user-msg-1","author":{"role":"user"}},{"id":"assistant-msg-1","author":{"role":"assistant"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewOpenAIBackendAPI("token", &config.Config{})
	client.baseURL = server.URL

	// Turn 1: new conversation
	res1, err := client.RunConversation(context.Background(), ConversationRequest{
		Messages:    []map[string]any{{"role": "user", "content": "hello"}},
		Model:       "auto",
		RequireText: true,
	})
	if err != nil {
		t.Fatalf("RunConversation(new): %v", err)
	}
	if res1.ConversationID != "cgpt-conv-99" || res1.MessageID != "assistant-msg-2" {
		t.Fatalf("unexpected res1: %#v", res1)
	}
	if _, exists := convBodies[0]["conversation_id"]; exists {
		t.Fatalf("new conversation should not include conversation_id: %#v", convBodies[0])
	}
	if convBodies[0]["parent_message_id"] != "client-created-root" {
		t.Fatalf("new conversation parent_message_id = %v", convBodies[0]["parent_message_id"])
	}
	if hints, _ := prepareBodies[0]["system_hints"].([]any); len(hints) != 1 || hints[0] != "reason" {
		t.Fatalf("prepare system_hints = %#v, want [reason]", prepareBodies[0]["system_hints"])
	}
	if hints, _ := convBodies[0]["system_hints"].([]any); len(hints) != 1 || hints[0] != "reason" {
		t.Fatalf("conversation system_hints = %#v, want [reason]", convBodies[0]["system_hints"])
	}

	// Turn 2: explicit conversation_id and parent_message_id
	res2, err := client.RunConversation(context.Background(), ConversationRequest{
		Messages:        []map[string]any{{"role": "user", "content": "follow up"}},
		Model:           "auto",
		RequireText:     true,
		ConversationID:  "cgpt-conv-99",
		ParentMessageID: "assistant-msg-2",
	})
	if err != nil {
		t.Fatalf("RunConversation(continue): %v", err)
	}
	if res2.ConversationID != "cgpt-conv-99" || res2.MessageID != "assistant-msg-2" {
		t.Fatalf("unexpected res2: %#v", res2)
	}
	if prepareBodies[1]["conversation_id"] != "cgpt-conv-99" || prepareBodies[1]["parent_message_id"] != "assistant-msg-2" {
		t.Fatalf("unexpected prepare body on continuation: %#v", prepareBodies[1])
	}
	if convBodies[1]["conversation_id"] != "cgpt-conv-99" || convBodies[1]["parent_message_id"] != "assistant-msg-2" {
		t.Fatalf("unexpected conversation body on continuation: %#v", convBodies[1])
	}

	// Turn 3: conversation_id without parent_message_id falls back to Conversation()
	_, err = client.RunConversation(context.Background(), ConversationRequest{
		Messages:       []map[string]any{{"role": "user", "content": "fallback"}},
		Model:          "auto",
		RequireText:    true,
		ConversationID: "cgpt-conv-99",
	})
	if err != nil {
		t.Fatalf("RunConversation(fallback parent): %v", err)
	}
	if convBodies[2]["parent_message_id"] != "assistant-msg-1" {
		t.Fatalf("expected fallback parent_message_id assistant-msg-1, got %v", convBodies[2]["parent_message_id"])
	}
	if !strings.Contains(strings.Join([]string{prepareBodies[2]["parent_message_id"].(string)}, ","), "assistant-msg-1") {
		t.Fatalf("expected prepare parent_message_id assistant-msg-1, got %#v", prepareBodies[2])
	}
}
