package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// R3 回归：MeowMsg 配置保存必须走宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch），
// 保留宿主侧未知扩展键，412 冲突时重新读取合并后重试，且绝不回退非 CAS 整表覆盖。
func TestSaveConfigCASPreservesLiveUnknownKeysAndRetriesConflict(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	host.configLive = map[string]any{
		"legacy_extra_key": "keep-live",
		"nickname":         "tester",
		"enabled":          true,
		"server":           "https://api.chuckfang.com",
		"card_width":       float64(300),
	}
	host.configConflicts = 1 // 首次写入被宿主以 412 拒绝一次

	out := okJSON(t, p.HandleAction(context.Background(), actionReq("/config", "POST", map[string]any{"nickname": "newbie"})))
	if out["success"] != true {
		t.Fatalf("CAS 保存应成功: %v", out)
	}
	if host.saveCount != 1 || host.configGetCalls != 2 {
		t.Fatalf("应读取 2 次（含一次冲突重试）并成功写入 1 次，got gets=%d saves=%d", host.configGetCalls, host.saveCount)
	}
	if host.savedConfig["legacy_extra_key"] != "keep-live" {
		t.Fatalf("宿主未知扩展键被覆盖丢失: %v", host.savedConfig)
	}
	if host.savedConfig["nickname"] != "newbie" || hI64(host.savedConfig["card_width"]) != 300 {
		t.Fatalf("应合并最新宿主配置并应用本次提交: %v", host.savedConfig)
	}
	if p.config().Nickname != "newbie" || p.config().CardWidth != 300 {
		t.Fatalf("内存配置未按 CAS 结果更新: %+v", p.config())
	}
}

func TestSaveConfigCASRejectsMissingRevision(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	host.configOmitRev = true
	out := okJSON(t, p.HandleAction(context.Background(), actionReq("/config", "POST", map[string]any{"nickname": "newbie"})))
	if out["success"] != false || !strings.Contains(out["message"].(string), "修订版本") {
		t.Fatalf("缺失修订版本应拒绝保存: %v", out)
	}
	if host.saveCount != 0 || p.config().Nickname != "tester" {
		t.Fatalf("缺失修订版本不得落库或改内存: saves=%d cfg=%+v", host.saveCount, p.config())
	}
}

func TestSaveConfigCASConflictExhaustedAndNonConflictNoRetry(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	host.configConflicts = 10
	out := okJSON(t, p.HandleAction(context.Background(), actionReq("/config", "POST", map[string]any{"nickname": "newbie"})))
	if out["success"] != false || host.saveCount != 0 || host.configGetCalls != 4 {
		t.Fatalf("冲突耗尽应失败且最多重试 4 次: out=%v gets=%d saves=%d", out, host.configGetCalls, host.saveCount)
	}

	p2, host2 := newReadyPlugin(t, nil, now)
	host2.saveErr = errors.New("boom")
	out = okJSON(t, p2.HandleAction(context.Background(), actionReq("/config", "POST", map[string]any{"nickname": "newbie"})))
	if out["success"] != false || host2.configGetCalls != 1 || host2.saveCount != 0 {
		t.Fatalf("非冲突写入错误不应重试: out=%v gets=%d", out, host2.configGetCalls)
	}
	if p2.config().Nickname != "tester" {
		t.Fatalf("保存失败不得修改内存配置: %+v", p2.config())
	}
}
