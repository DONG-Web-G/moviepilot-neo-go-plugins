package main

import (
	"context"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestInvalidStyleBaseDoesNotUseVariant(t *testing.T) {
	cfg, _ := parseConfig(map[string]any{"cover_style_base": "unknown", "cover_style_variant": "3"})
	if st, anim := cfg.StyleInfo(); st != "mosaic" || anim {
		t.Fatalf("非法 base 应回退 mosaic（不套 variant），got=%s/%v", st, anim)
	}
	cfg2 := Config{CoverStyleBase: "unknown", CoverStyleVariant: "4"}
	if st, anim := cfg2.StyleInfo(); st != "mosaic" || anim {
		t.Fatalf("直接构造非法 base 应回退 mosaic，got=%s/%v", st, anim)
	}
}

func TestMultiServerLibraryCountIsLibraryTotal(t *testing.T) {
	host := newFakeHost()
	host.servers = []pluginsdk.MediaServerSummary{
		{ID: "s1", Name: "Emby", Type: "emby", Enabled: true},
		{ID: "s2", Name: "Jellyfin", Type: "jellyfin", Enabled: true},
	}
	// s1 两个库、s2 一个库；上游 library_count 应为 3，而非服务器计划数 2。
	libSets := map[string][]string{"s1": {"l1", "l2"}, "s2": {"l3"}}
	for srv, lids := range libSets {
		for _, lid := range lids {
			host.libraries[srv] = append(host.libraries[srv], pluginsdk.MediaServerLibrary{ID: lid, Name: lid, CollectionType: "movies"})
			itemID := srv + "-" + lid + "-item"
			host.items[srv+"|"+lid] = &pluginsdk.MediaServerLibraryItemsResponse{
				LibraryID: lid, Total: 1,
				Items: []pluginsdk.MediaServerLibraryItem{{ID: itemID, HasPrimary: true, PrimaryTag: "tag-" + itemID}},
			}
			host.images[imageKey(srv, itemID, "Primary")] = testJPEG(t, colorRGBAForIndex(len(itemID)), 48, 48)
		}
	}
	p := initTestPlugin(t, host, map[string]any{
		"selected_servers": []any{"s1", "s2"},
		"cover_style_base": "single", "resolution": "custom", "custom_width": 320, "custom_height": 180,
		"source_limit": 1, "background_grain": 0, "blur_radius": 4,
	})
	summary, err := p.runGeneration(context.Background(), "manual", nil)
	if err != nil {
		t.Fatalf("runGeneration: %v", err)
	}
	if summary.LibraryCount != 3 || summary.UpdatedCount != 3 {
		t.Fatalf("LibraryCount/UpdatedCount = %d/%d, want 3/3", summary.LibraryCount, summary.UpdatedCount)
	}
}

func colorRGBAForIndex(seed int) color.RGBA {
	return color.RGBA{R: uint8(80 + seed%100), G: uint8(100 + seed%80), B: 160, A: 255}
}

func TestConfigAndEventUpstreamEdges(t *testing.T) {
	cfg, _ := parseConfig(map[string]any{"selected_servers": []any{"s1"}})
	cfg.LibraryTargets = []string{`["s1",""]`, `["s1"," l2 "]`}
	targets, err := cfg.SelectedTargets()
	if err != nil || !targets["s1"][""] || !targets["s1"][" l2 "] {
		t.Fatalf("上游允许空库字符串并保留首尾空格: %#v err=%v", targets, err)
	}
	cfg.LibraryTargets = []string{`["s1",null]`}
	if _, err := cfg.SelectedTargets(); err == nil {
		t.Fatal("null 库 ID 应拒绝（非字符串）")
	}

	title, sub := cfg.Titles(pluginsdk.MediaServerLibrary{ID: "1", Name: "  Movies  "})
	if title != "  Movies  " || sub != "" {
		t.Fatalf("默认库标题应保留原始空白: %q / %q", title, sub)
	}

	title2, year2 := identityFromEventPath("/a/Name [2022] (x264)/file.mp4")
	if title2 != "Name  (x264" || year2 != "2022" {
		t.Fatalf("路径标题不应折叠内部双空格: %q / %q", title2, year2)
	}

	targetsEv := eventTargetsFromPayload(map[string]any{
		"items": []any{map[string]any{
			"identity":            map[string]any{"title": "  ", "external_ids": map[string]any{"imdb": "tt123"}},
			"relative_media_path": "/tv/Show.Name/Season 1/Show.Name.S01E01.mkv",
		}},
	})
	if len(targetsEv) != 1 || targetsEv[0].Title != "Show Name" || targetsEv[0].IMDBID != "tt123" {
		t.Fatalf("嵌套 identity + 路径回退提取失败: %+v", targetsEv)
	}
	req := mediaExistsRequestForTarget(targetsEv[0])
	if req.IMDBID != "tt123" {
		t.Fatalf("IMDBID 应透传到宿主媒体定位查询: %+v", req)
	}
}

type rejectCoverUploadHost struct{ hostAPI }

func (rejectCoverUploadHost) SetMediaServerLibraryPrimaryImage(context.Context, string, string, []byte, string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error) {
	return &pluginsdk.SetMediaServerLibraryPrimaryImageResponse{Success: false, Message: "rejected"}, nil
}

func TestSourceCacheAndApplyHistoryGuards(t *testing.T) {
	_, p := setupGenerationFixture(t, nil)
	dataDir, _ := p.dataPaths()
	cache, err := newSourceCache(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	key := sourceCacheKey("s1", "i1", "Primary", "t1")
	if err := cache.write(key, []byte("image-bytes")); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.read(key); !ok {
		t.Fatal("正常缓存应可读")
	}
	emptyPath := filepath.Join(cache.root, key+".img")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.read(key); ok {
		t.Fatal("0 字节缓存应视为未命中")
	}
	unrelated := filepath.Join(cache.root, "unrelated.img")
	_ = os.WriteFile(unrelated, []byte("keep"), 0o644)
	_ = os.WriteFile(filepath.Join(cache.root, "notes.txt"), []byte("keep"), 0o644)
	if err := cache.clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatal("clear 不应删除非 64 位 hex 命名的文件")
	}

	if _, err := p.runGeneration(context.Background(), "manual", nil); err != nil {
		t.Fatalf("generation: %v", err)
	}
	hist, err := p.openHistory()
	if err != nil {
		t.Fatal(err)
	}
	listing, err := hist.Listing(50, 10)
	if err != nil || len(listing.Items) == 0 {
		t.Fatalf("history listing: %v", err)
	}
	row := listing.Items[0]
	// 制造旧状态 SHA 不一致，验证 applyHistory 覆盖为历史封面 SHA 且清空旧 OutputPath。
	_ = p.state.Set(row.ServerID, row.LibraryID, coverRecord{Status: "updated", SHA256: "stale-sha", OutputPath: "stale-path", Bytes: 1})
	if err := p.applyHistory(context.Background(), row.ID); err != nil {
		t.Fatalf("applyHistory: %v", err)
	}
	rec, ok := p.state.Get(row.ServerID, row.LibraryID)
	if !ok || rec.SHA256 != row.SHA256 || rec.Status != "updated" || rec.OutputPath != "" {
		t.Fatalf("applyHistory 后状态未按上游覆盖: %+v ok=%v", rec, ok)
	}

	// 宿主返回 Success=false 时不应继续标记 applied。
	apiBefore := p.hostAPI()
	p.mu.Lock()
	p.host = rejectCoverUploadHost{apiBefore}
	p.mu.Unlock()
	err = p.applyHistory(context.Background(), row.ID)
	p.mu.Lock()
	p.host = apiBefore
	p.mu.Unlock()
	if err == nil {
		t.Fatal("宿主 Success=false 应返回上传失败错误")
	}

	// Init 热更新应清理未完成的事件延迟窗口。
	p.eventMu.Lock()
	p.eventTimer = time.AfterFunc(time.Hour, func() {})
	p.eventKeys["stale-key"] = struct{}{}
	p.eventMu.Unlock()
	dir, _ := p.dataPaths()
	if _, err := p.initWithAPI(context.Background(), apiBefore, pluginsdk.InitRequest{DataDir: dir, Config: p.configMap()}); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	p.eventMu.Lock()
	timer, keyCount := p.eventTimer, len(p.eventKeys)
	p.eventMu.Unlock()
	if timer != nil || keyCount != 0 {
		t.Fatalf("重载 Init 应清理旧事件计时器与键: timer=%v keys=%d", timer, keyCount)
	}
}
