package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestGenerationEndToEndSkipUnchangedAndUpdate(t *testing.T) {
	host, p := setupGenerationFixture(t, nil)
	ctx := context.Background()

	summary, err := p.runGeneration(ctx, "manual", nil)
	if err != nil {
		t.Fatalf("first generation: %v (summary=%+v)", err, summary)
	}
	if summary.LibraryCount != 1 || summary.GeneratedCount != 1 || summary.UpdatedCount != 1 || summary.ErrorCount != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(host.uploads()) != 1 {
		t.Fatalf("expected 1 upload, got %d", len(host.uploads()))
	}
	upload := host.uploads()[0]
	if upload.server != "s1" || upload.library != "s1-movies" || upload.contentType != "image/jpeg" || upload.size <= 0 {
		t.Fatalf("unexpected upload: %+v", upload)
	}
	if calls := host.calls(); len(calls) != 2 {
		t.Fatalf("expected 2 image calls, got %v", calls)
	}
	rec, ok := p.state.Get("s1", "s1-movies")
	if !ok || rec.Status != "updated" || rec.OutputPath == "" || rec.SourceSignature == "" || rec.SHA256 == "" {
		t.Fatalf("unexpected state record: %+v ok=%v", rec, ok)
	}
	if _, err := os.Stat(rec.OutputPath); err != nil {
		t.Fatalf("output file missing: %v", err)
	}
	hist, err := p.openHistory()
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	listing, err := hist.Listing(50, 10)
	if err != nil || len(listing.Items) != 1 {
		t.Fatalf("history after generation: err=%v listing=%+v", err, listing)
	}
	if listing.Items[0].Status != "updated" || listing.Items[0].LibraryID != "s1-movies" {
		t.Fatalf("unexpected history row: %+v", listing.Items[0])
	}
	if listing.Counts.Generated != 1 || listing.Counts.Uploaded != 1 || listing.Counts.Failed != 0 {
		t.Fatalf("unexpected history counts: %+v", listing.Counts)
	}

	// 第二次：源签名 + 输出完整 → 快速跳过，不读图、不渲染、不上传。
	summary, err = p.runGeneration(ctx, "manual", nil)
	if err != nil {
		t.Fatalf("second generation: %v", err)
	}
	if summary.UnchangedCount != 1 || summary.GeneratedCount != 0 || summary.UpdatedCount != 0 {
		t.Fatalf("unexpected second summary: %+v", summary)
	}
	if len(host.uploads()) != 1 {
		t.Fatalf("second run must not upload, got %d", len(host.uploads()))
	}
	if calls := host.calls(); len(calls) != 2 {
		t.Fatalf("second run must not fetch images, got %v", calls)
	}

	// 第三次：改变 tag 与图片字节 → 源签名与内容都变化 → 重新上传并新增历史。
	items := host.items["s1|s1-movies"].Items
	items[0].PrimaryTag = "ptag-item-1-v2"
	host.images[imageKey("s1", "item-1", "Primary")] = testJPEG(t, testColorYellow, 64, 64)
	summary, err = p.runGeneration(ctx, "manual", nil)
	if err != nil {
		t.Fatalf("third generation: %v", err)
	}
	if summary.UpdatedCount != 1 || summary.UnchangedCount != 0 || len(host.uploads()) != 2 {
		t.Fatalf("third run did not regenerate: summary=%+v uploads=%d", summary, len(host.uploads()))
	}
	listing, err = hist.Listing(50, 10)
	if err != nil || len(listing.Items) != 2 {
		t.Fatalf("history after third run: err=%v listing=%+v", err, listing)
	}
	if listing.Counts.Generated != 2 || listing.Counts.Uploaded != 2 {
		t.Fatalf("unexpected history counts after third run: %+v", listing.Counts)
	}
}

func TestGenerationDryRunAndHistoryApply(t *testing.T) {
	host, p := setupGenerationFixture(t, map[string]any{"dry_run": true})
	ctx := context.Background()
	summary, err := p.runGeneration(ctx, "manual", nil)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if summary.PreviewCount != 1 || summary.UpdatedCount != 0 || summary.GeneratedCount != 1 {
		t.Fatalf("unexpected dry-run summary: %+v", summary)
	}
	if len(host.uploads()) != 0 {
		t.Fatalf("dry run must not upload, got %+v", host.uploads())
	}
	hist, err := p.openHistory()
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	listing, err := hist.Listing(50, 10)
	if err != nil || len(listing.Items) != 1 {
		t.Fatalf("history: err=%v listing=%+v", err, listing)
	}
	row := listing.Items[0]
	if row.Status != "preview" || listing.Counts.Preview != 1 || listing.Counts.Uploaded != 0 {
		t.Fatalf("unexpected preview history: row=%+v counts=%+v", row, listing.Counts)
	}
	if err := p.applyHistory(ctx, row.ID); err != nil {
		t.Fatalf("apply history: %v", err)
	}
	if len(host.uploads()) != 1 {
		t.Fatalf("apply history should upload once, got %d", len(host.uploads()))
	}
	listing, err = hist.Listing(50, 10)
	if err != nil || len(listing.Items) != 1 {
		t.Fatalf("history after apply: err=%v listing=%+v", err, listing)
	}
	if listing.Items[0].Status != "updated" || listing.Counts.Uploaded != 1 || listing.Counts.Preview != 0 {
		t.Fatalf("apply should migrate preview to updated: row=%+v counts=%+v", listing.Items[0], listing.Counts)
	}
}

func TestGenerationValidationAndFailure(t *testing.T) {
	t.Run("no servers selected", func(t *testing.T) {
		host := newFakeHost()
		host.servers = fixtureServers()
		p := initTestPlugin(t, host, map[string]any{"selected_servers": []any{}})
		summary, err := p.runGeneration(context.Background(), "manual", nil)
		if err != nil || summary.Status != "skipped" || summary.Reason != "no_servers_selected" {
			t.Fatalf("summary=%+v err=%v", summary, err)
		}
	})
	t.Run("disabled or unsupported server", func(t *testing.T) {
		host := newFakeHost()
		host.servers = fixtureServers()
		p := initTestPlugin(t, host, map[string]any{"selected_servers": []any{"off"}})
		if _, err := p.runGeneration(context.Background(), "manual", nil); err == nil || !strings.Contains(err.Error(), "所选服务器已关闭") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	t.Run("stale library target", func(t *testing.T) {
		host, p := setupGenerationFixture(t, map[string]any{"library_targets": []any{`["s1","missing"]`}})
		_ = host
		if _, err := p.runGeneration(context.Background(), "manual", nil); err == nil || !strings.Contains(err.Error(), "所选媒体库已失效") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	t.Run("upload failure records failed state and counter", func(t *testing.T) {
		host, p := setupGenerationFixture(t, nil)
		host.uploadErr = errors.New("upload boom")
		summary, err := p.runGeneration(context.Background(), "manual", nil)
		if err == nil {
			t.Fatalf("expected upload error, summary=%+v", summary)
		}
		if summary == nil || summary.ErrorCount != 1 || summary.GeneratedCount != 0 {
			t.Fatalf("unexpected failure summary: %+v", summary)
		}
		if rec, ok := p.state.Get("s1", "s1-movies"); !ok || rec.Status != "failed" || !strings.Contains(rec.Error, "upload boom") {
			t.Fatalf("unexpected failed state: %+v ok=%v", rec, ok)
		}
		hist, _ := p.openHistory()
		listing, listingErr := hist.Listing(50, 10)
		if listingErr != nil || listing.Counts.Failed != 1 || len(listing.Items) != 0 {
			t.Fatalf("unexpected history after failure: err=%v listing=%+v", listingErr, listing)
		}
	})
}

func TestGenerationNoImagesKeepsPreviousCover(t *testing.T) {
	host, p := setupGenerationFixture(t, nil)
	ctx := context.Background()
	if _, err := p.runGeneration(ctx, "manual", nil); err != nil {
		t.Fatalf("initial generation: %v", err)
	}
	// 后续没有可读素材且上次有素材：非 dry-run 应保留上次封面并报错。
	listing := host.items["s1|s1-movies"]
	listing.Items = []pluginsdk.MediaServerLibraryItem{{ID: "empty", Name: "empty"}}
	listing.Total = 1
	summary, err := p.runGeneration(ctx, "manual", nil)
	if err == nil || !strings.Contains(err.Error(), "未读取到封面素材") {
		t.Fatalf("expected keep-previous error, summary=%+v err=%v", summary, err)
	}
	if len(host.uploads()) != 1 {
		t.Fatalf("must not upload when no images, uploads=%d", len(host.uploads()))
	}
}

func TestGenerationAnimatedGIFWithFFmpeg(t *testing.T) {
	ff := os.Getenv("FFMPEG_TEST_BIN")
	if ff == "" {
		if _, err := os.Stat("/usr/bin/ffmpeg"); err == nil {
			ff = "/usr/bin/ffmpeg"
		}
	}
	if ff == "" {
		t.Skip("ffmpeg not available for animation integration test")
	}
	t.Setenv("MP_PLUGIN_BIN_FFMPEG", ff)
	host, p := setupGenerationFixture(t, map[string]any{
		"cover_style_base":     "animated",
		"animation_format":     "gif",
		"animation_resolution": "320x180",
		"animation_duration":   2,
		"animation_fps":        2,
	})
	summary, err := p.runGeneration(context.Background(), "manual", nil)
	if err != nil {
		t.Fatalf("animated generation: %v (summary=%+v)", err, summary)
	}
	if summary.UpdatedCount != 1 || summary.LibraryCount != 1 {
		t.Fatalf("unexpected animated summary: %+v", summary)
	}
	uploads := host.uploads()
	if len(uploads) != 1 || uploads[0].contentType != "image/gif" {
		t.Fatalf("unexpected animated uploads: %+v", uploads)
	}
	hist, err := p.openHistory()
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	listing, err := hist.Listing(50, 10)
	if err != nil || len(listing.Items) != 1 {
		t.Fatalf("history: err=%v listing=%+v", err, listing)
	}
	row := listing.Items[0]
	if row.Suffix != "gif" || row.Format != "gif" || !row.Animated || row.Style != "animated" {
		t.Fatalf("unexpected animated history row: %+v", row)
	}
	if row.Bytes <= 0 {
		t.Fatalf("animated gif empty")
	}
}
