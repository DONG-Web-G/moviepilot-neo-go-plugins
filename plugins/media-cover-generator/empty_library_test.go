package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 空媒体库（ParentId 下无 Movie/Series 条目）与条目均无可用图片的媒体库属于可预期状态：
// 生成封面时应记为「skipped」而不是失败（不计失败次数/不写失败历史、不触发整体报错），
// 并保留其它正常媒体库的生成与上传。
func TestGenerationSkipsEmptyAndImagelessLibraries(t *testing.T) {
	host, p := setupGenerationFixture(t, map[string]any{
		"library_targets": []any{
			`["s1","s1-movies"]`,
			`["s1","s1-empty"]`,
			`["s1","s1-noimg"]`,
		},
	})
	host.libraries["s1"] = append(host.libraries["s1"],
		pluginsdk.MediaServerLibrary{ID: "s1-empty", Name: "空库", CollectionType: "movies", Type: "movies"},
		pluginsdk.MediaServerLibrary{ID: "s1-noimg", Name: "无图库", CollectionType: "movies", Type: "movies"},
	)
	host.items["s1|s1-empty"] = &pluginsdk.MediaServerLibraryItemsResponse{
		LibraryID: "s1-empty", Total: 0, Items: []pluginsdk.MediaServerLibraryItem{},
	}
	host.items["s1|s1-noimg"] = &pluginsdk.MediaServerLibraryItemsResponse{
		LibraryID: "s1-noimg", Total: 1,
		Items: []pluginsdk.MediaServerLibraryItem{{ID: "x1", Name: "x1"}},
	}

	summary, err := p.runGeneration(context.Background(), "manual", nil)
	if err != nil {
		t.Fatalf("runGeneration should not fail on empty/imageless libraries: %v", err)
	}
	if summary.ErrorCount != 0 || summary.GeneratedCount != 1 || summary.SkippedCount != 2 || summary.LibraryCount != 3 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if uploads := len(host.uploads()); uploads != 1 {
		t.Fatalf("expected 1 upload for non-empty library, got %d", uploads)
	}
	hist, err := p.openHistory()
	if err != nil {
		t.Fatalf("openHistory: %v", err)
	}
	listing, lerr := hist.Listing(50, 10)
	if lerr != nil {
		t.Fatalf("history Listing: %v", lerr)
	}
	if listing.Counts.Failed != 0 || listing.Counts.Generated != 1 || listing.Counts.Uploaded != 1 {
		t.Fatalf("skipped libraries must not increment history failure counters: %+v", listing.Counts)
	}
	if rec, ok := p.state.Get("s1", "s1-empty"); !ok || rec.Status != "skipped" || !strings.Contains(rec.Error, "空库") {
		t.Fatalf("empty library state should be skipped, got %+v ok=%v", rec, ok)
	}
	if rec, ok := p.state.Get("s1", "s1-noimg"); !ok || rec.Status != "skipped" || !strings.Contains(rec.Error, "无可用图片") {
		t.Fatalf("imageless library state should be skipped, got %+v ok=%v", rec, ok)
	}
	reasons := map[string]string{}
	for _, item := range summary.Items {
		reasons[item.LibraryID] = item.Reason
	}
	if reasons["s1-empty"] != "empty_library" || reasons["s1-noimg"] != "no_images" {
		t.Fatalf("unexpected skip reasons: %+v", reasons)
	}
	msg := summaryMessage(summary)
	if !strings.Contains(msg, "跳过 2") || !strings.Contains(msg, "失败 0") {
		t.Fatalf("summary message should surface skipped count: %q", msg)
	}
}
