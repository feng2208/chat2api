package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/google/uuid"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// ConvertThinkingEffort 保留上游支持的完整档位。不同套餐/模型开放的档位不同
// （免费号常见 standard / extended，Pro/Codex 还可能支持 low / medium / high /
// xhigh / max / ultra），这里只把别名归一化，其余非空值原样透传。
func ConvertThinkingEffort(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "", "auto", "default":
		return ""
	case "extra-high", "extra_high":
		return "xhigh"
	default:
		return value
	}
}

func (u *OpenAIBackendAPI) convertMessage(ctx context.Context, message map[string]any) (map[string]any, error) {
	role, _ := message["role"].(string)
	if role == "" {
		role = "user"
	}
	parts := []any{}
	attachments := []map[string]any{}
	switch content := message["content"].(type) {
	case string:
		parts = append(parts, content)
	case []any:
		text := strings.Builder{}
		for _, raw := range content {
			item, _ := raw.(map[string]any)
			if item["type"] == "text" || item["type"] == "input_text" {
				text.WriteString(fmt.Sprint(item["text"]))
			}
			if item["type"] == "image" {
				data, ok := item["data"].([]byte)
				if !ok {
					return nil, errors.New("image data must be bytes")
				}
				width, height, mimeType, err := imageMetadata(data)
				if err != nil {
					return nil, err
				}
				name, _ := item["name"].(string)
				if name == "" {
					name = "image.png"
				}
				uploaded, err := u.Upload(ctx, data, width, height, mimeType, name)
				if err != nil {
					return nil, err
				}
				fileID := fmt.Sprint(uploaded["file_id"])
				parts = append(parts, map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://" + fileID, "width": width, "height": height, "size_bytes": len(data)})
				attachment := map[string]any{"id": fileID, "name": name, "size": len(data), "width": width, "height": height, "mime_type": mimeType, "source": "local"}
				if libraryID, ok := uploaded["library_file_id"].(string); ok && libraryID != "" {
					attachment["library_file_id"] = libraryID
				}
				attachments = append(attachments, attachment)
			}
		}
		if text.Len() > 0 {
			parts = append(parts, text.String())
		}
	default:
		return nil, errors.New("only string or list message content is supported")
	}
	contentType := "text"
	if len(attachments) > 0 {
		contentType = "multimodal_text"
	}
	messageID := uuid.NewString()
	metadata := map[string]any{}
	if role == "user" {
		metadata["automation_creation_attribution"] = map[string]any{"origin": "conversation", "flow_id": messageID}
	}
	if len(attachments) > 0 {
		metadata["attachments"] = attachments
	}
	if settings, ok := message["image_generation_settings"]; ok && settings != nil {
		metadata["image_generation_settings"] = settings
	}
	return map[string]any{"id": messageID, "author": map[string]any{"role": role, "name": nil, "metadata": map[string]any{}}, "create_time": float64(time.Now().UnixNano()) / 1e9, "update_time": nil, "content": map[string]any{"content_type": contentType, "parts": parts}, "metadata": metadata, "channel": nil, "recipient": "all", "status": "finished_successfully", "end_turn": nil, "weight": 1}, nil
}

func readConversationSSE(reader io.Reader, delta func(string) error) (string, error) {
	return readConversationSSEWithTextRequirement(reader, delta, true)
}

func readConversationSSEWithTextRequirement(reader io.Reader, delta func(string) error, requireText bool, createdCallbacks ...func(string) error) (string, error) {
	conversationID, _, err := readConversationSSEWithMessage(reader, delta, requireText, createdCallbacks...)
	return conversationID, err
}

// readConversationSSEWithMessage also returns the assistant message id seen on
// the stream, so callers that need to address that message afterwards (speech
// synthesis) can skip a second round trip to fetch the conversation.
func readConversationSSEWithMessage(reader io.Reader, delta func(string) error, requireText bool, createdCallbacks ...func(string) error) (string, string, error) {
	return readConversationSSEWithDebug(reader, delta, requireText, nil, createdCallbacks...)
}

func readConversationSSEWithDebug(reader io.Reader, delta func(string) error, requireText bool, onLine func(string), createdCallbacks ...func(string) error) (string, string, error) {
	conversationID, messageID, _, err := readConversationSSEResult(reader, delta, requireText, onLine, createdCallbacks...)
	return conversationID, messageID, err
}

func readConversationSSEResult(reader io.Reader, delta func(string) error, requireText bool, onLine func(string), createdCallbacks ...func(string) error) (string, string, []protocol.SearchCitation, error) {
	var created func(string) error
	if len(createdCallbacks) > 0 {
		created = createdCallbacks[0]
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	conversationID, current, messageID := "", "", ""
	eventCounts := map[string]int{}
	channels := map[string]bool{}
	upstreamError := ""
	started, createdSent := false, false
	hasActiveChannel, activeChannel := false, 0
	hasTargetChannel, targetChannel := false, 0
	var targetCitations []protocol.SearchCitation
	var patchCitations []protocol.SearchCitation
	var toolCitations []protocol.SearchCitation
	for scanner.Scan() {
		line := scanner.Text()
		if onLine != nil {
			onLine(line)
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		value := strings.TrimPrefix(line, "data: ")
		if value == "[DONE]" {
			break
		}
		var event map[string]any
		if json.Unmarshal([]byte(value), &event) != nil {
			eventCounts["invalid_json"]++
			continue
		}
		if ch, ok := eventChannel(event); ok {
			hasActiveChannel = true
			activeChannel = ch
		}
		eventType, _ := event["type"].(string)
		if eventType == "" {
			eventType = "event"
			if event["v"] != nil {
				eventType = "delta"
			}
		}
		eventCounts[eventType]++
		if value := event["error"]; value != nil {
			upstreamError = fmt.Sprint(value)
		} else if value := event["error_code"]; value != nil {
			upstreamError = fmt.Sprint(value)
		}
		if id, ok := event["conversation_id"].(string); ok {
			conversationID = id
		}
		if nested, ok := event["v"].(map[string]any); ok {
			if id, ok := nested["conversation_id"].(string); ok {
				conversationID = id
			}
		}
		if !createdSent && conversationID != "" {
			createdSent = true
			if created != nil {
				if err := created(conversationID); err != nil {
					return conversationID, messageID, selectCitations(targetCitations, patchCitations, toolCitations), err
				}
			}
		}
		text := current
		message := assistantMessage(event)
		if message != nil {
			channels[fmt.Sprint(message["channel"])] = true
			id, _ := message["id"].(string)
			status, _ := message["status"].(string)
			if !started && (message["end_turn"] == true || strings.HasPrefix(status, "finished")) {
				continue
			}
			if messageID != "" && id != "" && id != messageID {
				continue
			}
			started = true
			if messageID == "" {
				messageID = id
			}
			if !hasTargetChannel && hasActiveChannel {
				hasTargetChannel = true
				targetChannel = activeChannel
			}
			targetCitations = mergeEventCitations(targetCitations, extractMessageCitations(message), false)
			if value := messageText(message); value != "" {
				text = value
			}
		} else if started {
			if hasTargetChannel && hasActiveChannel && activeChannel != targetChannel {
				if items, replace := extractPatchCitations(event); len(items) > 0 {
					patchCitations = mergeEventCitations(patchCitations, items, replace)
				} else if items := extractAnyMessageCitations(event); len(items) > 0 {
					toolCitations = mergeEventCitations(toolCitations, items, false)
				}
				continue
			}
			if items, replace := extractPatchCitations(event); len(items) > 0 {
				targetCitations = mergeEventCitations(targetCitations, items, replace)
			}
			text = applyConversationTextPatch(event, current)
		} else {
			if items, replace := extractPatchCitations(event); len(items) > 0 {
				patchCitations = mergeEventCitations(patchCitations, items, replace)
			} else if items := extractAnyMessageCitations(event); len(items) > 0 {
				toolCitations = mergeEventCitations(toolCitations, items, false)
			}
			continue
		}
		if text == current {
			continue
		}
		next := text
		if strings.HasPrefix(text, current) {
			next = strings.TrimPrefix(text, current)
		}
		current = text
		if next != "" && delta != nil {
			if err := delta(next); err != nil {
				return conversationID, messageID, selectCitations(targetCitations, patchCitations, toolCitations), err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return conversationID, messageID, selectCitations(targetCitations, patchCitations, toolCitations), err
	}
	if current == "" && requireText {
		return conversationID, messageID, selectCitations(targetCitations, patchCitations, toolCitations), fmt.Errorf("ChatGPT SSE completed without assistant text: conversation_id=%s, events=%v, assistant_channels=%v, upstream_error=%s", defaultConversationID(conversationID), eventCounts, channels, defaultUpstreamError(upstreamError))
	}
	return conversationID, messageID, selectCitations(targetCitations, patchCitations, toolCitations), nil
}

func imageMetadata(data []byte) (int, int, string, error) {
	metadata, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, "", err
	}
	if format == "jpg" {
		format = "jpeg"
	}
	return metadata.Width, metadata.Height, "image/" + format, nil
}

func defaultConversationID(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

func defaultUpstreamError(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

func eventChannel(event map[string]any) (int, bool) {
	raw, exists := event["c"]
	if !exists || raw == nil {
		return 0, false
	}
	switch value := raw.(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	case int64:
		return int(value), true
	default:
		return 0, false
	}
}

func assistantMessage(event map[string]any) map[string]any {
	candidates := []map[string]any{event}
	if value, ok := event["v"].(map[string]any); ok {
		candidates = append(candidates, value)
	}
	for _, candidate := range candidates {
		message, _ := candidate["message"].(map[string]any)
		author, _ := message["author"].(map[string]any)
		metadata, _ := message["metadata"].(map[string]any)
		recipient, _ := message["recipient"].(string)
		channel, _ := message["channel"].(string)
		mergedMessageID, _ := metadata["merged_message_id"].(string)
		if author["role"] == "assistant" &&
			metadata["is_visually_hidden_from_conversation"] != true &&
			metadata["is_message_fragment"] != true &&
			mergedMessageID == "" &&
			(recipient == "" || recipient == "all") &&
			(channel == "" || channel == "final") {
			return message
		}
	}
	return nil
}

func messageText(message map[string]any) string {
	content, _ := message["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	result := strings.Builder{}
	for _, part := range parts {
		if text, ok := part.(string); ok {
			result.WriteString(text)
		}
	}
	if result.Len() == 0 {
		if text, ok := content["text"].(string); ok {
			result.WriteString(text)
		}
	}
	return result.String()
}

func applyConversationTextPatch(event map[string]any, current string) string {
	if event["p"] == "/message/content/parts/0" {
		value, _ := event["v"].(string)
		if event["o"] == "replace" {
			return value
		}
		return current + value
	}
	if value, ok := event["v"].(string); ok && event["p"] == nil && event["o"] == nil {
		return current + value
	}
	if values, ok := event["v"].([]any); ok {
		for _, raw := range values {
			if operation, ok := raw.(map[string]any); ok {
				current = applyConversationTextPatch(operation, current)
			}
		}
	}
	return current
}

func selectCitations(target []protocol.SearchCitation, patch []protocol.SearchCitation, tool []protocol.SearchCitation) []protocol.SearchCitation {
	if len(target) > 0 {
		return target
	}
	if len(patch) > 0 {
		return patch
	}
	if len(tool) > 0 {
		return tool
	}
	return nil
}

func mergeEventCitations(existing []protocol.SearchCitation, incoming []protocol.SearchCitation, replace bool) []protocol.SearchCitation {
	if len(incoming) == 0 {
		return existing
	}
	var result []protocol.SearchCitation
	if !replace {
		result = append(result, existing...)
	}
	seen := make(map[string]bool, len(result)+len(incoming))
	for _, item := range result {
		if item.URL != "" {
			seen[item.URL] = true
		}
	}
	for _, item := range incoming {
		if item.URL == "" || seen[item.URL] {
			continue
		}
		seen[item.URL] = true
		result = append(result, item)
	}
	return result
}

func extractAnyMessageCitations(event map[string]any) []protocol.SearchCitation {
	candidates := []map[string]any{event}
	if value, ok := event["v"].(map[string]any); ok {
		candidates = append(candidates, value)
	}
	for _, candidate := range candidates {
		if message, ok := candidate["message"].(map[string]any); ok {
			if items := extractMessageCitations(message); len(items) > 0 {
				return items
			}
		}
	}
	return nil
}

func extractMessageCitations(message map[string]any) []protocol.SearchCitation {
	metadata, _ := message["metadata"].(map[string]any)
	if metadata == nil {
		return nil
	}
	return parseSearchResultGroups(metadata["search_result_groups"])
}

func extractPatchCitations(event map[string]any) ([]protocol.SearchCitation, bool) {
	patchPath, _ := event["p"].(string)
	op, _ := event["o"].(string)
	switch patchPath {
	case "/message/metadata":
		if metadata, ok := event["v"].(map[string]any); ok {
			items := parseSearchResultGroups(metadata["search_result_groups"])
			return items, op == "replace"
		}
	case "/message/metadata/search_result_groups":
		items := parseSearchResultGroups(event["v"])
		return items, op == "replace"
	}
	if values, ok := event["v"].([]any); ok {
		var collected []protocol.SearchCitation
		replace := false
		for _, raw := range values {
			operation, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			items, opReplace := extractPatchCitations(operation)
			if len(items) > 0 {
				if opReplace {
					collected = nil
					replace = true
				}
				collected = mergeEventCitations(collected, items, false)
			}
		}
		return collected, replace
	}
	return nil, false
}

func parseSearchResultGroups(raw any) []protocol.SearchCitation {
	groups, ok := raw.([]any)
	if !ok || len(groups) == 0 {
		return nil
	}
	var citations []protocol.SearchCitation
	seen := map[string]bool{}
	for _, rawGroup := range groups {
		group, ok := rawGroup.(map[string]any)
		if !ok {
			continue
		}
		entries, ok := group["entries"].([]any)
		if !ok {
			continue
		}
		for _, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			link, _ := entry["url"].(string)
			link = strings.TrimSpace(link)
			if link == "" || seen[link] {
				continue
			}
			seen[link] = true
			title, _ := entry["title"].(string)
			sourceName, _ := entry["source_name"].(string)
			attribution, _ := entry["attribution"].(string)
			snippet, _ := entry["snippet"].(string)
			citations = append(citations, protocol.SearchCitation{
				URL:         link,
				Title:       title,
				SourceName:  sourceName,
				Attribution: attribution,
				Snippet:     snippet,
			})
		}
	}
	return citations
}
