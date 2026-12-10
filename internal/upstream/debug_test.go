package upstream

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestDebugLogsRawSSEAndNonStreamingBodies(t *testing.T) {
	bootstrapAt = time.Now()
	bootstrapCompleted = true
	bootstrapBuild = "test-build"
	bootstrapVersion = "test-version"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/sentinel/chat-requirements/prepare", "/backend-api/sentinel/chat-requirements/finalize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"req-token","turnstile":{"required":false},"proofofwork":{"required":false}}`))
		case "/backend-api/f/conversation/prepare":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"conduit_token":"conduit-1"}`))
		case "/backend-api/f/conversation":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"event: delta\n" +
					`data: {"conversation_id":"cgpt-debug-1","message":{"id":"assistant-debug-1","author":{"role":"assistant"},"content":{"parts":["hello"]}}}` + "\n" +
					"\n" +
					"data: [DONE]\n\n",
			))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	client := NewOpenAIBackendAPI("token", &config.Config{Debug: true}).WithDebugWriter(&logs)
	client.baseURL = server.URL

	var out strings.Builder
	res, err := client.RunConversation(context.Background(), ConversationRequest{
		Messages:    []map[string]any{{"role": "user", "content": "hi"}},
		Model:       "auto",
		RequireText: true,
		Delta:       func(s string) error { out.WriteString(s); return nil },
	})
	if err != nil {
		t.Fatalf("RunConversation: %v", err)
	}
	if res.ConversationID != "cgpt-debug-1" || out.String() != "hello" {
		t.Fatalf("unexpected result: %+v out=%q", res, out.String())
	}

	logged := logs.String()
	for _, want := range []string{
		`[UPSTREAM BODY] POST /backend-api/f/conversation/prepare (HTTP 200, application/json):`,
		`{"conduit_token":"conduit-1"}`,
		`[UPSTREAM SSE START] POST /backend-api/f/conversation (HTTP 200)`,
		`[UPSTREAM SSE] event: delta`,
		`[UPSTREAM SSE] data: {"conversation_id":"cgpt-debug-1","message":{"id":"assistant-debug-1","author":{"role":"assistant"},"content":{"parts":["hello"]}}}`,
		`[UPSTREAM SSE] data: [DONE]`,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("debug output missing %q\nfull log:\n%s", want, logged)
		}
	}
}

func TestDebugLogsUpstreamErrorsAndOmitsBinaryMedia(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/models":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":"bad upstream request"}`))
		case "/backend-api/synthesize":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte{0xff, 0xfb, 0x90, 0x00})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	client := NewOpenAIBackendAPI("token", &config.Config{Debug: true}).WithDebugWriter(&logs)
	client.baseURL = server.URL

	_, err := client.request(context.Background(), http.MethodGet, "/backend-api/models", nil, nil)
	var httpErr *UpstreamHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected error: %v", err)
	}

	audio, contentType, err := client.Synthesize(context.Background(), "conv-1", "msg-1", "cove", "mp3")
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if contentType != "audio/mpeg" || !bytes.Equal(audio, []byte{0xff, 0xfb, 0x90, 0x00}) {
		t.Fatalf("unexpected audio output: %x %q", audio, contentType)
	}

	logged := logs.String()
	for _, want := range []string{
		`[UPSTREAM BODY] GET /backend-api/models (HTTP 400, application/json):`,
		`{"detail":"bad upstream request"}`,
		`[UPSTREAM BODY] GET /backend-api/synthesize?conversation_id=conv-1&format=mp3&message_id=msg-1&voice=cove (HTTP 200, audio/mpeg): <non-text body omitted>`,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("debug output missing %q\nfull log:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "\xff\xfb") || bytes.Contains(logs.Bytes(), []byte{0xff, 0xfb, 0x90, 0x00}) {
		t.Fatalf("binary audio bytes should not be written to debug output")
	}
}

func TestDebugDisabledProducesNoOutput(t *testing.T) {
	bootstrapAt = time.Now()
	bootstrapCompleted = true
	bootstrapBuild = "test-build"
	bootstrapVersion = "test-version"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/sentinel/chat-requirements/prepare", "/backend-api/sentinel/chat-requirements/finalize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"req-token","turnstile":{"required":false},"proofofwork":{"required":false}}`))
		case "/backend-api/f/conversation/prepare":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"conduit_token":"conduit-1"}`))
		case "/backend-api/f/conversation":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"conversation_id\":\"c1\",\"message\":{\"id\":\"m1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]}}}\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	client := NewOpenAIBackendAPI("token", &config.Config{Debug: false}).WithDebugWriter(&logs)
	client.baseURL = server.URL

	if _, err := client.RunConversation(context.Background(), ConversationRequest{
		Messages:    []map[string]any{{"role": "user", "content": "hi"}},
		Model:       "auto",
		RequireText: true,
	}); err != nil {
		t.Fatalf("RunConversation: %v", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("expected zero debug output when disabled, got:\n%s", logs.String())
	}
}
