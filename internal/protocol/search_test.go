package protocol

import "testing"

func TestCleanSearchText(t *testing.T) {
	input := "答案 \ue200url\ue202来源\ue202https://example.com\ue201 。"
	got := CleanSearchText(input)
	if got != "答案 来源 (https://example.com)。" {
		t.Fatalf("clean text = %q", got)
	}
	annotations := SearchAnnotations(got)
	if len(annotations) != 1 || annotations[0]["url"] != "https://example.com" || annotations[0]["start_index"] != 7 {
		t.Fatalf("annotations = %#v", annotations)
	}
}

func TestSearchAnnotationsFromCitations(t *testing.T) {
	citations := []SearchCitation{
		{
			URL:         "https://developer.android.com/latest-updates/",
			Title:       "Android latest updates \u00a0|\u00a0 Latest updates \u00a0|\u00a0 Android Developers",
			SourceName:  "Android Developers",
			Attribution: "developer.android.com",
		},
		{
			URL:   "https://developer.android.com/latest-updates/",
			Title: "duplicate",
		},
		{
			URL:        "https://mobile-vitals.com/platform/android/latest-version",
			SourceName: "Mobile Vitals",
		},
	}
	got := SearchAnnotationsFromCitations("参考 https://mobile-vitals.com/platform/android/latest-version。", citations)
	if len(got) != 2 {
		t.Fatalf("len(annotations) = %d, want 2: %#v", len(got), got)
	}
	first := got[0]["url_citation"].(map[string]any)
	if first["url"] != "https://developer.android.com/latest-updates/" ||
		first["title"] != "Android latest updates  |  Latest updates  |  Android Developers" ||
		first["start_index"] != 0 || first["end_index"] != 0 {
		t.Fatalf("unexpected first citation: %#v", first)
	}
	second := got[1]["url_citation"].(map[string]any)
	if second["title"] != "Mobile Vitals" || second["start_index"] != 3 || second["end_index"] != 60 {
		t.Fatalf("unexpected second citation: %#v", second)
	}
}
