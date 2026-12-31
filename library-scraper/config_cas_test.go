package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 确保最新宿主 *pluginsdk.HostClient 实现插件使用的全部最小桥接口（含配置 CAS）。
var _ hostAPI = (*pluginsdk.HostClient)(nil)

func (f *fakeHost) persisted() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneConfigMap(f.cfg)
}

func (f *fakeHost) casWriteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.casWrites
}

func TestSaveConfigCASPreservesUnknownKeysAndDropsRetired(t *testing.T) {
	host := &fakeHost{
		rev: "7",
		cfg: map[string]any{
			"enabled":      false,
			"unknown_key":  "keep-me",
			"api_url":      "http://legacy",
			"api_token":    "legacy-secret",
			"future_field": float64(42),
		},
	}
	known := Config{Enabled: true, Cron: "*/5 * * * *", Mode: "force_all", ScraperPaths: "/media/tv"}.toMap()
	merged, err := saveConfigCAS(context.Background(), host, known)
	if err != nil {
		t.Fatalf("CAS 保存失败: %v", err)
	}
	got := host.persisted()
	if got["unknown_key"] != "keep-me" || got["future_field"] != float64(42) {
		t.Fatalf("CAS 保存应保留宿主未知键: %#v", got)
	}
	if _, ok := got["api_url"]; ok {
		t.Fatalf("CAS 保存应清理退役键 api_url: %#v", got)
	}
	if _, ok := got["api_token"]; ok {
		t.Fatalf("CAS 保存应清理退役键 api_token（避免旧凭据残留）: %#v", got)
	}
	if got["enabled"] != true || got["cron"] != "*/5 * * * *" || got["mode"] != "force_all" {
		t.Fatalf("已知字段未按本次保存写入: %#v", got)
	}
	if merged["unknown_key"] != "keep-me" {
		t.Fatalf("返回的合并配置缺少未知键: %#v", merged)
	}
	if host.casWriteCount() != 1 || host.saveCount() != 1 {
		t.Fatalf("应仅执行 1 次条件写入: writes=%d saved=%d", host.casWriteCount(), host.saveCount())
	}
}

func TestSaveConfigCASRetriesOnConflict(t *testing.T) {
	host := &fakeHost{rev: "3", conflicts: 2, cfg: map[string]any{"unknown_key": "v"}}
	known := defaults().toMap()
	if _, err := saveConfigCAS(context.Background(), host, known); err != nil {
		t.Fatalf("412 冲突应在重试后成功: %v", err)
	}
	if host.casWriteCount() != 3 || host.saveCount() != 1 {
		t.Fatalf("期望 3 次尝试后 1 次成功: writes=%d saved=%d", host.casWriteCount(), host.saveCount())
	}
	if host.persisted()["unknown_key"] != "v" {
		t.Fatalf("重试合并应保留宿主未知键: %#v", host.persisted())
	}
}

func TestSaveConfigCASConflictExhaustedFails(t *testing.T) {
	host := &fakeHost{rev: "1", conflicts: 10}
	if _, err := saveConfigCAS(context.Background(), host, defaults().toMap()); err == nil {
		t.Fatal("持续 412 冲突应返回错误而不是盲写")
	}
	if host.casWriteCount() != configCASMaxAttempts || host.saveCount() != 0 {
		t.Fatalf("冲突重试未按上限终止: writes=%d saved=%d", host.casWriteCount(), host.saveCount())
	}
}

func TestSaveConfigCASRejectsMissingRevision(t *testing.T) {
	host := &fakeHost{} // rev 为空：ConfigGetWithRevision 会补 "1"；用单独夹具覆盖缺失 revision 分支
	host.rev = "1"
	// 直接构造返回空 revision 的宿主
	noRev := &noRevisionHost{fakeHost: host}
	if _, err := saveConfigCAS(context.Background(), noRev, defaults().toMap()); err == nil || !strings.Contains(err.Error(), "修订版本") {
		t.Fatalf("宿主缺少 revision 应拒绝无条件写入，实际 err=%v", err)
	}
	if host.saveCount() != 0 {
		t.Fatalf("缺少 revision 不应发起写入: saved=%d", host.saveCount())
	}
}

type noRevisionHost struct {
	*fakeHost
}

func (n *noRevisionHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	return map[string]any{}, "", nil
}

func TestHandleActionConfigUsesCASAndPreservesUnknownKeys(t *testing.T) {
	host := &fakeHost{
		rev: "5",
		cfg: map[string]any{"unknown_key": "keep", "api_token": "legacy-secret"},
	}
	p := &Plugin{host: host, cfg: defaults()}
	body, _ := json.Marshal(map[string]any{"enabled": true, "cron": "*/5 * * * *", "scraper_paths": "/media/tv"})
	ok, msg, _ := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body}))
	if !ok {
		t.Fatalf("/config 保存失败: %s", msg)
	}
	got := host.persisted()
	if got["unknown_key"] != "keep" {
		t.Fatalf("/config 保存应保留宿主未知键: %#v", got)
	}
	if _, exists := got["api_token"]; exists {
		t.Fatalf("/config 保存应清理旧版残留 api_token: %#v", got)
	}
	if got["enabled"] != true || got["cron"] != "*/5 * * * *" {
		t.Fatalf("/config 保存字段错误: %#v", got)
	}
	if host.casWriteCount() == 0 {
		t.Fatal("/config 保存必须走 If-Match CAS 写入")
	}
}

func TestLookupTMDBConvertedRetriesAfterTransientError(t *testing.T) {
	calls := 0
	host := &fakeHost{
		convert: func(_ context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			calls++
			switch calls {
			case 1:
				return nil, errTransientMetadata
			case 2:
				return &pluginsdk.MediaCandidate{TMDBID: 603}, nil
			case 3:
				return &pluginsdk.MediaCandidate{TMDBID: 999}, nil
			}
			return nil, nil
		},
	}
	p := &Plugin{host: host}

	// 第一次瞬时失败：返回 0 且不写入负缓存。
	if got := p.lookupTMDBConverted(context.Background(), "imdb", "tt0133093", "电影", nil); got != 0 {
		t.Fatalf("瞬时失败应返回 0，实际 %d", got)
	}
	// 第二次应重试成功。
	if got := p.lookupTMDBConverted(context.Background(), "imdb", "tt0133093", "电影", nil); got != 603 {
		t.Fatalf("瞬时失败后应可重试成功，实际 %d", got)
	}
	// 第三次命中成功缓存，不再调用宿主（也不应被桩返回的 999 覆盖）。
	if got := p.lookupTMDBConverted(context.Background(), "imdb", "tt0133093", "电影", nil); got != 603 {
		t.Fatalf("成功结果应命中缓存，实际 %d", got)
	}
	if calls != 2 {
		t.Fatalf("期望 2 次宿主转换调用，实际 %d", calls)
	}

	// 确认未命中（cand=nil, err=nil）仍缓存 0，避免重复请求；nil ctx 不应 panic。
	missCalls := 0
	missHost := &fakeHost{convert: func(context.Context, pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
		missCalls++
		return nil, nil
	}}
	p2 := &Plugin{host: missHost}
	var nilCtx context.Context
	if got := p2.lookupTMDBConverted(nilCtx, "tvdb", "81189", "电视剧", nil); got != 0 {
		t.Fatalf("未命中应返回 0，实际 %d", got)
	}
	if got := p2.lookupTMDBConverted(context.Background(), "tvdb", "81189", "电视剧", nil); got != 0 {
		t.Fatalf("未命中应返回 0，实际 %d", got)
	}
	if missCalls != 1 {
		t.Fatalf("确认未命中应缓存 0，实际调用 %d 次", missCalls)
	}
}

var errTransientMetadata = &transientErr{}

type transientErr struct{}

func (*transientErr) Error() string { return "metadata temporarily unavailable" }
