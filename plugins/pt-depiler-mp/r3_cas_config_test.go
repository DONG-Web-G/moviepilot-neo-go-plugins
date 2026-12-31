package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// R3 回归：PTDepilerMp 配置写入必须走宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch），
// 412 冲突时重新读取合并重试，缺失修订版本或无 CAS 条件写入失败时直接报错且不改内存配置。
func TestR3SaveConfigCASRetriesConflictAndPreservesLiveKeys(t *testing.T) {
	host := newFakeHost()
	host.configLive = map[string]any{
		"onlyonce":  false,
		"cron":      "0 1 * * *",
		"ext_live":  "keep-live",
		"donor_key": "keep-donor",
	}
	host.configConflicts = 1
	p := newTestPlugin(host)

	if err := p.saveConfig(context.Background(), map[string]any{
		"cron": "0 4 * * *", "donor_sites": []string{"SiteA"}, "onlyonce": true,
	}); err != nil {
		t.Fatalf("saveConfig 应重试冲突后成功: %v", err)
	}
	if host.configGetCalls != 2 || len(host.configSaves) != 1 {
		t.Fatalf("应读取 2 次并成功写入 1 次，got gets=%d saves=%d", host.configGetCalls, len(host.configSaves))
	}
	saved := host.configSaves[0]
	if saved["ext_live"] != "keep-live" || saved["donor_key"] != "keep-donor" {
		t.Fatalf("宿主未知扩展键被覆盖丢失: %+v", saved)
	}
	if saved["cron"] != "0 4 * * *" || saved["onlyonce"] != false {
		t.Fatalf("应写入本次提交并按一次性开关复位 onlyonce=false: %+v", saved)
	}
	if cfg := p.currentConfig(); cfg.Cron != "0 4 * * *" || cfg.OnlyOnce || len(cfg.DonorSites) != 1 {
		t.Fatalf("内存配置异常: %+v", cfg)
	}
}

func TestR3InitOnlyOnceWritebackUsesCASAndKeepsLiveConfig(t *testing.T) {
	host := newFakeHost()
	host.configLive = map[string]any{
		"onlyonce": true, "cron": "0 3 * * *", "ext_init": "keep-init", "donor_sites": []any{"HDU"},
	}
	host.configConflicts = 1
	p := newTestPlugin(host)

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: map[string]any{"onlyonce": true, "cron": "0 3 * * *", "ext_init": "keep-init", "donor_sites": []any{"HDU"}},
	}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if host.configGetCalls != 2 || len(host.configSaves) != 1 {
		t.Fatalf("onlyonce 回写应先读后条件写并重试一次冲突，got gets=%d saves=%d", host.configGetCalls, len(host.configSaves))
	}
	saved := host.configSaves[0]
	if saved["onlyonce"] != false || saved["ext_init"] != "keep-init" || saved["cron"] != "0 3 * * *" {
		t.Fatalf("onlyonce 回写异常: %+v", saved)
	}
	if p.currentConfig().OnlyOnce {
		t.Fatal("消费后内存 onlyonce 应为 false")
	}
}

func TestR3SaveConfigCASRejectsMissingRevisionAndExhaustedConflict(t *testing.T) {
	host := newFakeHost()
	host.configOmitRev = true
	p := newTestPlugin(host)
	err := p.saveConfig(context.Background(), map[string]any{"cron": "0 4 * * *"})
	if err == nil || !strings.Contains(err.Error(), "修订版本") {
		t.Fatalf("缺失修订版本应拒绝保存，err=%v", err)
	}
	if len(host.configSaves) != 0 || p.currentConfig().Cron != "" {
		t.Fatalf("缺失修订版本不得落库或改内存: saves=%d cfg=%+v", len(host.configSaves), p.currentConfig())
	}

	host2 := newFakeHost()
	host2.configConflicts = 10
	p2 := newTestPlugin(host2)
	err = p2.saveConfig(context.Background(), map[string]any{"cron": "0 4 * * *"})
	if err == nil || host2.configGetCalls != 4 || len(host2.configSaves) != 0 {
		t.Fatalf("冲突耗尽应失败且最多重试 4 次: err=%v gets=%d saves=%d", err, host2.configGetCalls, len(host2.configSaves))
	}
	if p2.currentConfig().Cron != "" {
		t.Fatalf("保存失败不得修改内存配置: %+v", p2.currentConfig())
	}
}
