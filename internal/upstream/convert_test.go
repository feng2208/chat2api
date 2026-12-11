package upstream

import (
	"strings"
	"testing"
)

func TestReadConversationSSEIgnoresCompletedAssistantHistory(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"v":{"message":{"id":"old","author":{"role":"assistant"},"status":"finished_successfully","end_turn":true,"content":{"parts":["old answer"]}}}}` + "\n\n",
		`data: {"v":{"message":{"id":"new","author":{"role":"assistant"},"status":"in_progress","content":{"parts":[""]}}}}` + "\n\n",
		`data: {"p":"/message/content/parts/0","o":"append","v":"new answer"}` + "\n\n",
		"data: [DONE]\n\n",
	}, "")
	var output strings.Builder
	if _, err := readConversationSSE(strings.NewReader(stream), func(value string) error { output.WriteString(value); return nil }); err != nil {
		t.Fatal(err)
	}
	if output.String() != "new answer" {
		t.Fatalf("got %q", output.String())
	}
}

func TestReadConversationSSEIgnoresHiddenFragmentChannelAndTracksMergedChannel(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"v":{"message":{"id":"hidden-context","author":{"role":"assistant"},"status":"finished_successfully","metadata":{"is_visually_hidden_from_conversation":true}},"conversation_id":"conv-ac1"},"c":0}` + "\n\n",
		`data: {"v":{"message":{"id":"e311efc3-010c-4595-ad0c-f60c30314499","author":{"role":"assistant","metadata":{"real_author":"tool:web"}},"content":{"content_type":"text","parts":["华"]},"status":"in_progress","metadata":{"is_message_fragment":true,"merged_message_id":"656dbfcb-9496-4d47-981f-c188b3efba23","is_visually_hidden_from_conversation":true},"recipient":"all","channel":"final"},"conversation_id":"conv-ac1"},"c":6}` + "\n\n",
		`data: {"o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"提前片段"}],"c":6}` + "\n\n",
		`data: {"v":{"message":{"id":"5f918bcc-adb3-47d9-b814-97e08cfde989","author":{"role":"system"},"content":{"parts":[""]},"status":"finished_successfully","metadata":{"is_visually_hidden_from_conversation":true},"recipient":"all"},"conversation_id":"conv-ac1"},"c":7}` + "\n\n",
		`data: {"v":{"message":{"id":"656dbfcb-9496-4d47-981f-c188b3efba23","author":{"role":"assistant"},"content":{"content_type":"text","parts":["华"]},"status":"in_progress","metadata":{"is_merged_message":true,"source_message_ids":["e311efc3-010c-4595-ad0c-f60c30314499"]},"recipient":"all","channel":"final"},"conversation_id":"conv-ac1"},"c":8}` + "\n\n",
		`data: {"o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"硕 **ProArt（创艺国度"}],"c":6}` + "\n\n",
		`data: {"v":[{"p":"/message/content/parts/0","o":"append","v":"硕 **ProArt（创艺国度"}],"c":8}` + "\n\n",
		`data: {"p":"/message/content/parts/0","o":"append","v":"）系列**。","c":6}` + "\n\n",
		`data: {"p":"","o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"）系列**。"}],"c":8}` + "\n\n",
		`data: {"p":"/message/content/parts/0","o":"append","v":"不相关通道","c":9}` + "\n\n",
		"data: [DONE]\n\n",
	}, "")

	var output strings.Builder
	convID, msgID, err := readConversationSSEWithMessage(strings.NewReader(stream), func(value string) error {
		output.WriteString(value)
		return nil
	}, true)
	if err != nil {
		t.Fatalf("readConversationSSEWithMessage: %v", err)
	}
	if convID != "conv-ac1" {
		t.Fatalf("conversationID = %q, want conv-ac1", convID)
	}
	if msgID != "656dbfcb-9496-4d47-981f-c188b3efba23" {
		t.Fatalf("messageID = %q, want merged channel 8 message id", msgID)
	}
	if got, want := output.String(), "华硕 **ProArt（创艺国度）系列**。"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestReadConversationSSEStickyChannelWhenPatchesOmitC(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"v":{"message":{"id":"8f463a30-7c5a-4808-8b8c-332647d49517","author":{"role":"assistant"},"content":{"content_type":"text","parts":["华"]},"status":"in_progress","metadata":{},"recipient":"all","channel":"final"},"conversation_id":"conv-ac2"},"c":3}` + "\n\n",
		`data: {"o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"硕（ASUS）的显示器产品线非常"}]}` + "\n\n",
		`data: {"v":[{"p":"/message/content/parts/0","o":"append","v":"丰富，主要覆盖入"}]}` + "\n\n",
		"data: [DONE]\n\n",
	}, "")

	var output strings.Builder
	convID, msgID, err := readConversationSSEWithMessage(strings.NewReader(stream), func(value string) error {
		output.WriteString(value)
		return nil
	}, true)
	if err != nil {
		t.Fatalf("readConversationSSEWithMessage: %v", err)
	}
	if convID != "conv-ac2" {
		t.Fatalf("conversationID = %q, want conv-ac2", convID)
	}
	if msgID != "8f463a30-7c5a-4808-8b8c-332647d49517" {
		t.Fatalf("messageID = %q, want channel 3 message id", msgID)
	}
	if got, want := output.String(), "华硕（ASUS）的显示器产品线非常丰富，主要覆盖入"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestReadConversationSSEResultExtractsAC3SearchResultGroups(t *testing.T) {
	ac3Patch := `{"p":"","o":"patch","v":[{"p":"/message/metadata","o":"append","v":{"can_save":true,"is_complete":true,"finish_details":{"type":"stop","stop_tokens":[200002]},"search_result_groups":[{"type":"search_result_group","domain":"developer.android.com","entries":[{"type":"search_result","url":"https://developer.android.com/latest-updates/","title":"Android latest updates \u00a0|\u00a0 Latest updates \u00a0|\u00a0 Android Developers","snippet":"","ref_id":{"turn_index":977707,"ref_type":"search","ref_index":0},"pub_date":null,"result_type":"web","source_name":"Android Developers","attribution":"developer.android.com"},{"type":"search_result","url":"https://developer.android.com/about/versions/18/release-notes","title":"Release notes \u00a0|\u00a0 Android Developers","snippet":"","ref_id":{"turn_index":977707,"ref_type":"search","ref_index":13},"pub_date":1796256000.0,"result_type":"web","source_name":"Android Developers","attribution":"developer.android.com"}]},{"type":"search_result_group","domain":"mobile-vitals.com","entries":[{"type":"search_result","url":"https://mobile-vitals.com/platform/android/latest-version","title":"Latest Android Version: 17 (Dec 2026) | Mobile Vitals","snippet":"","ref_id":{"turn_index":977707,"ref_type":"search","ref_index":10},"pub_date":null,"result_type":"web","source_name":"Mobile Vitals","attribution":"mobile-vitals.com"}]}]}}]}`
	stream := strings.Join([]string{
		`data: {"v":{"message":{"id":"tool-web","author":{"role":"tool","name":"web.run"},"metadata":{"search_result_groups":[{"domain":"unused.example","entries":[{"url":"https://unused.example/raw","title":"Unused Raw Result"}]}]},"recipient":"all"},"conversation_id":"conv-ac3"},"c":5}` + "\n\n",
		`data: {"v":{"message":{"id":"assistant-ac3","author":{"role":"assistant"},"content":{"content_type":"text","parts":["Android 17 "]},"status":"in_progress","metadata":{},"recipient":"all","channel":"final"},"conversation_id":"conv-ac3"},"c":8}` + "\n\n",
		`data: {"o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"is the latest version."}]}` + "\n\n",
		"data: " + ac3Patch + "\n\n",
		"data: [DONE]\n\n",
	}, "")

	var text strings.Builder
	convID, msgID, citations, err := readConversationSSEResult(strings.NewReader(stream), func(value string) error {
		text.WriteString(value)
		return nil
	}, true, nil)
	if err != nil {
		t.Fatalf("readConversationSSEResult: %v", err)
	}
	if convID != "conv-ac3" || msgID != "assistant-ac3" || text.String() != "Android 17 is the latest version." {
		t.Fatalf("unexpected result: conv=%q msg=%q text=%q", convID, msgID, text.String())
	}
	if len(citations) != 3 {
		t.Fatalf("len(citations) = %d, want 3: %#v", len(citations), citations)
	}
	if citations[0].URL != "https://developer.android.com/latest-updates/" ||
		citations[1].URL != "https://developer.android.com/about/versions/18/release-notes" ||
		citations[2].URL != "https://mobile-vitals.com/platform/android/latest-version" {
		t.Fatalf("unexpected citations: %#v", citations)
	}
}
