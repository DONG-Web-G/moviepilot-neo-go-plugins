package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// R3 回归：DownloadSiteTag 配置保存必须走宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）：
// 保留宿主已存未知键、412 冲突时重读合并重试、缺失修订版本拒绝保存、绝不回退无条件 ConfigSave。
func TestR3SaveConfigCASRetriesConflictAndPreservesLiveKeys(t *testing.T) {
	h := newFakeHost()
	h.cfg = map[string]any{
		"enabled":       true,
		"ext_live_key":  "keep-live",
		"ext_override":  "live-val",
		"tracker_map":   "ext-keep",
		"unknown_empty": "",
	}
	h.configConflicts = 1
	p := newTestPlugin(h, defaultConfig())

	if err := p.saveConfig(context.Background(), map[string]any{
		"enabled":      true,
		"ext_override": "body-val",
	}); err != nil {
		t.Fatalf("CAS 冲突后应重读合并并重试成功: %v", err)
	}
	if h.configGetCalls != 2 || len(h.configSaves) != 1 {
		t.Fatalf("应读取 2 次并成功写入 1 次，got gets=%d saves=%d", h.configGetCalls, len(h.configSaves))
	}
	saved := h.configSaves[0]
	if saved["ext_live_key"] != "keep-live" || saved["tracker_map"] != "ext-keep" {
		t.Fatalf("宿主未知扩展键被覆盖丢失: %+v", saved)
	}
	if saved["ext_override"] != "body-val" || saved["enabled"] != true {
		t.Fatalf("本次提交字段未生效: %+v", saved)
	}
	if saved["onlyonce"] != false {
		t.Fatalf("保存后 onlyonce 必须复位为 false: %+v", saved)
	}
	p.mu.RLock()
	raw := cloneConfigMap(p.rawCfg)
	p.mu.RUnlock()
	if raw["ext_live_key"] != "keep-live" {
		t.Fatalf("内存配置应保留未知扩展键: %#v", raw)
	}
}

func TestR3SaveConfigCASRejectsMissingRevisionAndNonConflictNoRetry(t *testing.T) {
	h := newFakeHost()
	h.configOmitRev = true
	p := newTestPlugin(h, defaultConfig())
	err := p.saveConfig(context.Background(), map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "修订版本") {
		t.Fatalf("缺失修订版本应拒绝保存: %v", err)
	}
	if len(h.configSaves) != 0 || p.cfg.Enabled {
		t.Fatalf("缺失修订版本不得落库或更新内存: saves=%d cfg=%#v", len(h.configSaves), func() map[string]any { p.mu.RLock(); defer p.mu.RUnlock(); return configToMap(p.cfg) }())
	}

	h2 := newFakeHost()
	h2.configSaveErr = errors.New("boom")
	p2 := newTestPlugin(h2, defaultConfig())
	if err := p2.saveConfig(context.Background(), map[string]any{"enabled": true}); err == nil {
		t.Fatal("非冲突写入错误应返回失败")
	}
	if h2.configGetCalls != 1 || len(h2.configSaves) != 0 || p2.cfg.Enabled {
		t.Fatalf("非冲突错误不应重试且不得更新内存: gets=%d saves=%d cfg=%#v", h2.configGetCalls, len(h2.configSaves), configToMap(p2.cfg))
	}
}
