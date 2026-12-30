package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func (p *Plugin) currentConfigForTest() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func TestSaveConfigPartialMergePreservesOmittedAndExtraKeys(t *testing.T) {
	host := newFakeHost()
	p := initTestPlugin(t, host, map[string]any{
		"enabled":          false,
		"selected_servers": []any{"s1"},
		"image_sources":    []any{"Primary"},
		"include_types":    []any{"Movie"},
		"title_map":        map[string]any{"电影": "MOVIES"},
		"show_count":       false,
		"style":            "poster",
		"library_targets":  []any{`["s1","s1-movies"]`},
		"library_names":    []any{"电影"},
	})

	// 模拟声明式 UISchema 表单提交（只含 configFormFields 中的字段，不含 image_sources/title_map/extra）。
	if err := p.saveConfig(context.Background(), map[string]any{
		"enabled":       true,
		"max_libraries": 7,
		"image_sources": nil, // 显式 nil 也不应冲掉现有配置
	}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}

	got := p.currentConfigForTest()
	if !got.Enabled || got.MaxLibraries != 7 {
		t.Fatalf("提交的字段未生效: enabled=%v max_libraries=%d", got.Enabled, got.MaxLibraries)
	}
	if !reflect.DeepEqual(got.ImageSources, []string{"Primary"}) {
		t.Fatalf("image_sources 被重置: %v", got.ImageSources)
	}
	if !reflect.DeepEqual(got.IncludeTypes, []string{"Movie"}) {
		t.Fatalf("include_types 被重置: %v", got.IncludeTypes)
	}
	if got.TitleMap["电影"] != "MOVIES" || got.ShowCount != false || got.Style != "poster" {
		t.Fatalf("title_map/show_count/style 被重置: %#v", got.ToMap())
	}
	saved := host.configSaved
	if saved == nil {
		t.Fatal("宿主 ConfigSave 未被调用")
	}
	if names, ok := saved["library_names"].([]any); !ok || len(names) != 1 || names[0] != "电影" {
		t.Fatalf("extra 键 library_names 丢失: %#v", saved["library_names"])
	}
	if !got.libraryTargetsPresent {
		t.Fatal("library_targets 存在性标记异常")
	}

	// 显式修改字段仍然生效。
	if err := p.saveConfig(context.Background(), map[string]any{"image_sources": []any{"Backdrop"}}); err != nil {
		t.Fatalf("saveConfig 修改 image_sources 失败: %v", err)
	}
	if !reflect.DeepEqual(p.currentConfigForTest().ImageSources, []string{"Backdrop"}) {
		t.Fatalf("显式修改 image_sources 未生效: %v", p.currentConfigForTest().ImageSources)
	}
}

func TestSaveConfigLegacyTargetsPresencePreserved(t *testing.T) {
	host := newFakeHost()
	legacyRaw := map[string]any{"include_libraries": []any{"老库A"}}
	legacyCfg, _ := parseConfig(legacyRaw)
	p := initTestPlugin(t, host, legacyRaw)
	p.mu.Lock()
	p.cfg = legacyCfg
	p.rawCfg = cloneMap(legacyRaw)
	p.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	got := p.currentConfigForTest()
	if got.libraryTargetsPresent {
		t.Fatal("旧版 include_libraries 配置在部分保存后不应被切换为 library_targets 模式")
	}
	if !reflect.DeepEqual(got.IncludeLibraries, []string{"老库A"}) {
		t.Fatalf("include_libraries 被覆盖: %v", got.IncludeLibraries)
	}
}

type oversizedImageHost struct {
	*fakeHost
	mu         sync.Mutex
	queries    []pluginsdk.MediaServerItemImageQuery
	payload    []byte
	alwaysFail bool
}

func (h *oversizedImageHost) GetMediaServerItemImage(_ context.Context, _, _ string, q pluginsdk.MediaServerItemImageQuery) (*pluginsdk.MediaServerItemImageResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queries = append(h.queries, q)
	if q.MaxWidth == 0 || h.alwaysFail {
		// 与宿主 mediaserver_library_bridge.go HTTP 502 + code=response_too_large 经 SDK formatHostStatusError 包装后一致。
		return nil, fmt.Errorf("宿主返回错误 (502): 媒体服务器图片响应体超过 8 MiB 上限: %w", pluginsdk.ErrResponseTooLarge)
	}
	return &pluginsdk.MediaServerItemImageResponse{Data: append([]byte(nil), h.payload...), ContentType: "image/jpeg"}, nil
}

func TestFetchImageRetriesWithMaxWidthOnResponseTooLarge(t *testing.T) {
	cache, err := newSourceCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	img := testJPEG(t, testColorYellow, 32, 18)
	h := &oversizedImageHost{fakeHost: newFakeHost(), payload: img}

	cfg := defaultConfig()
	cfg.Resolution = "1080p"
	cfg.CleanImages = true
	r := &generationRun{ctx: context.Background(), cfg: cfg, host: h, cache: cache, serverID: "s1"}

	data, err := r.fetchImage("item-1", "Primary", "tag-1")
	if err != nil {
		t.Fatalf("超限重试后应成功: %v", err)
	}
	if !bytes.Equal(data, img) {
		t.Fatal("返回图片字节与缩图数据不一致")
	}
	h.mu.Lock()
	qs := append([]pluginsdk.MediaServerItemImageQuery(nil), h.queries...)
	h.mu.Unlock()
	if len(qs) != 2 || qs[0].MaxWidth != 0 || qs[1].MaxWidth < 1920 || qs[1].MaxWidth > 4096 {
		t.Fatalf("重试查询参数不符合预期: %+v", qs)
	}

	// 若两次均超限，返回错误且不写缓存（不永久缓存“无素材”）。
	h2 := &oversizedImageHost{fakeHost: newFakeHost(), payload: img, alwaysFail: true}
	r2 := &generationRun{ctx: context.Background(), cfg: cfg, host: h2, cache: cache, serverID: "s1"}
	if _, err := r2.fetchImage("item-2", "Backdrop", "tag-2"); err == nil || !errors.Is(err, pluginsdk.ErrResponseTooLarge) {
		t.Fatalf("两次均超限时必须返回超限错误: %v", err)
	}
	if _, ok := cache.read(sourceCacheKey("s1", "item-2", "Backdrop", "tag-2")); ok {
		t.Fatal("超限失败不应写入图片缓存")
	}
	// 恢复成功后仍能重新拉取（未被负缓存挡住）。
	h2.mu.Lock()
	h2.alwaysFail = false
	h2.mu.Unlock()
	if _, err := r2.fetchImage("item-2", "Backdrop", "tag-2"); err != nil {
		t.Fatalf("后续恢复后应可成功拉取: %v", err)
	}
}
