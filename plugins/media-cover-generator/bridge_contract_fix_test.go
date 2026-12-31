package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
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

// TestSaveConfigCASMergesOverHostLatest 验证配置保存走 ConfigGetWithRevision + ConfigSaveIfMatch（CAS）：
// 基线必须是宿主最新配置而不是插件内存旧快照，避免宿主配置页/其它会话刚保存的字段被部分提交覆盖；
// 保存请求必须携带与读取一致的 If-Match 修订版本。
func TestSaveConfigCASMergesOverHostLatest(t *testing.T) {
	host := newFakeHost()
	p := initTestPlugin(t, host, map[string]any{
		"enabled":          false,
		"title_config":     "旧标题=旧|OLD",
		"selected_servers": []any{"s1"},
		"library_targets":  []any{`["s1","s1-movies"]`},
	})
	// 模拟宿主侧（配置页/其它会话）已推进配置：插件内存仍是旧快照。
	host.mu.Lock()
	host.config = map[string]any{
		"enabled":          false,
		"title_config":     "宿主新标题=新|NEW",
		"selected_servers": []any{"s1"},
		"library_targets":  []any{`["s1","s1-movies"]`},
	}
	host.configRev = "7"
	host.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	host.mu.Lock()
	saved, ifMatches, calls := cloneMap(host.configSaved), append([]string(nil), host.configIfMatches...), host.configSaveCalls
	host.mu.Unlock()
	if calls != 1 || len(ifMatches) != 1 || ifMatches[0] != "7" {
		t.Fatalf("必须以读取到的宿主修订版本做 If-Match CAS: calls=%d ifMatches=%v", calls, ifMatches)
	}
	if saved["enabled"] != true || saved["title_config"] != "宿主新标题=新|NEW" {
		t.Fatalf("保存结果应叠加在宿主最新配置上: %#v", saved)
	}
	if got := p.currentConfigForTest(); !got.Enabled || got.TitleConfig != "宿主新标题=新|NEW" {
		t.Fatalf("内存配置应反映合并后的结果: enabled=%v title_config=%q", got.Enabled, got.TitleConfig)
	}
}

// TestSaveConfigCASRetriesOnConflict 验证 412 版本冲突时重新读取最新配置并重放本次提交（有界重试），
// 且最终保存不丢失并发写入的字段。
func TestSaveConfigCASRetriesOnConflict(t *testing.T) {
	host := newFakeHost()
	p := initTestPlugin(t, host, map[string]any{
		"enabled":          false,
		"title_config":     "初始=初始|INIT",
		"selected_servers": []any{"s1"},
		"library_targets":  []any{`["s1","s1-movies"]`},
	})
	host.mu.Lock()
	host.configRev = "3"
	host.configConflictsLeft = 1
	host.configConflictHook = func() {
		// 第一次保存时被并发写入抢先：宿主已推进到修订版本 4 并写入了新标题。
		host.config["title_config"] = "并发=并发|CONCURRENT"
		host.configRev = "4"
	}
	host.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("冲突后应重新读取并重试成功: %v", err)
	}
	host.mu.Lock()
	saved, ifMatches, calls := cloneMap(host.configSaved), append([]string(nil), host.configIfMatches...), host.configSaveCalls
	host.mu.Unlock()
	if calls != 2 || len(ifMatches) != 2 || ifMatches[0] != "3" || ifMatches[1] != "4" {
		t.Fatalf("冲突后应以最新修订版本重试: calls=%d ifMatches=%v", calls, ifMatches)
	}
	if saved["enabled"] != true || saved["title_config"] != "并发=并发|CONCURRENT" {
		t.Fatalf("重试保存必须保留并发写入的字段: %#v", saved)
	}
}

// TestSaveConfigCASConflictExhaustedAndMissingRevision 验证持续冲突有界失败、缺失修订版本时拒绝非 CAS 覆盖保存。
func TestSaveConfigCASConflictExhaustedAndMissingRevision(t *testing.T) {
	host := newFakeHost()
	p := initTestPlugin(t, host, map[string]any{
		"enabled":          false,
		"selected_servers": []any{"s1"},
		"library_targets":  []any{`["s1","s1-movies"]`},
	})
	host.configConflict = true
	err := p.saveConfig(context.Background(), map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "其他会话") {
		t.Fatalf("持续 412 应返回明确的冲突提示: %v", err)
	}
	if host.configSaveCalls != configSaveCASAttempts {
		t.Fatalf("冲突重试次数应有界 (%d)，实际 %d", configSaveCASAttempts, host.configSaveCalls)
	}
	if host.configSaved != nil || p.currentConfigForTest().Enabled {
		t.Fatal("冲突失败不得写入宿主或更新内存配置")
	}

	host2 := newFakeHost()
	p2 := initTestPlugin(t, host2, map[string]any{
		"enabled":          false,
		"selected_servers": []any{"s1"},
		"library_targets":  []any{`["s1","s1-movies"]`},
	})
	host2.mu.Lock()
	host2.configRevMissing = true
	host2.mu.Unlock()
	if err := p2.saveConfig(context.Background(), map[string]any{"enabled": true}); err == nil || !strings.Contains(err.Error(), "修订版本号") {
		t.Fatalf("缺失修订版本应拒绝保存: %v", err)
	}
	if host2.configSaveCalls != 0 {
		t.Fatalf("缺失修订版本时绝不应发出无条件保存: calls=%d", host2.configSaveCalls)
	}
}

// TestLegacyIncludeLibrariesSaveKeepsLibraryTargetsAbsent 验证旧版 include_libraries 配置保存后
// 不会把 library_targets 键写入持久化配置（否则重启后会被误判为新选择器模式而改为刷新全部媒体库）。
func TestLegacyIncludeLibrariesSaveKeepsLibraryTargetsAbsent(t *testing.T) {
	host := newFakeHost()
	legacyRaw := map[string]any{"selected_servers": []any{"s1"}, "include_libraries": []any{"s1-movies"}}
	legacyCfg, _ := parseConfig(legacyRaw)
	p := initTestPlugin(t, host, legacyRaw)
	p.mu.Lock()
	p.cfg = legacyCfg
	p.rawCfg = cloneMap(legacyRaw)
	p.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	host.mu.Lock()
	saved := cloneMap(host.configSaved)
	host.mu.Unlock()
	if _, has := saved["library_targets"]; has {
		t.Fatalf("旧版配置保存后不应写入 library_targets 键: %#v", saved)
	}
	if libs, ok := saved["include_libraries"].([]string); !ok || len(libs) != 1 || libs[0] != "s1-movies" {
		t.Fatalf("include_libraries 应保留: %#v", saved["include_libraries"])
	}
	// 以持久化结果重新 Init：必须仍处于旧版选择器模式且保留 include_libraries。
	reCfg, _ := parseConfig(saved)
	if reCfg.libraryTargetsPresent || !reflect.DeepEqual(reCfg.IncludeLibraries, []string{"s1-movies"}) {
		t.Fatalf("重新加载后旧版配置语义被破坏: present=%v include=%v", reCfg.libraryTargetsPresent, reCfg.IncludeLibraries)
	}
}
