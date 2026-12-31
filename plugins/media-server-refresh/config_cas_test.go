package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestMSRSaveConfigCASConflictRetriesWithLatestBaseline 验证配置保存走宿主 CAS 契约：
//   - 首次保存携带读取到的 X-Config-Revision 作为 If-Match；
//   - 收到 412 冲突后重新读取宿主最新配置作为基线并重放本次提交（不丢失并发写入的字段）；
//   - 成功后以新修订版本完成保存并更新内存配置。
func TestMSRSaveConfigCASConflictRetriesWithLatestBaseline(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := newTestPlugin(host, Config{Enabled: true, Delay: 7, MediaServers: []string{"Emby-A"}})
	host.mu.Lock()
	host.configRev = "5"
	host.configConflictsLeft = 1
	host.configConflictHook = func() {
		// 模拟宿主配置页并发保存：修订版本推进到 6，并写入新的媒体服务器选择。
		host.config["mediaservers"] = []any{"Plex-C"}
		host.config["delay"] = float64(9)
		host.configRev = "6"
	}
	host.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
		t.Fatalf("冲突后应重读最新配置并重试成功: %v", err)
	}
	host.mu.Lock()
	ifMatches := append([]string(nil), host.ifMatches...)
	calls := host.saveCalls
	host.mu.Unlock()
	saved := host.savedSnapshot()
	if calls != 2 || len(ifMatches) != 2 || ifMatches[0] != "5" || ifMatches[1] != "6" {
		t.Fatalf("应以读取到的修订版本做 If-Match 并在冲突后以新版本重试: calls=%d ifMatches=%v", calls, ifMatches)
	}
	if len(saved) != 1 {
		t.Fatalf("仅在重试成功时保存一次: %d", len(saved))
	}
	rawList, ok := saved[0]["mediaservers"].([]string)
	if !ok || len(rawList) != 1 || rawList[0] != "Plex-C" {
		t.Fatalf("重试基线必须是宿主最新配置（保留并发写入的 mediaservers）: %#v", saved[0]["mediaservers"])
	}
	if saved[0]["delay"] != float64(9) || saved[0]["enabled"] != true {
		t.Fatalf("本次提交字段与并发字段应同时生效: %#v", saved[0])
	}
	cfg := p.currentCfgForTest()
	if !cfg.Enabled || cfg.Delay != 9 || len(cfg.MediaServers) != 1 || cfg.MediaServers[0] != "Plex-C" {
		t.Fatalf("内存配置应反映 CAS 合并结果: %+v", cfg)
	}
}

// TestMSRSaveConfigRejectsMissingRevisionAndExhaustedConflict 验证缺失修订版本时拒绝保存（绝不回退无 If-Match 的整表覆盖），
// 以及持续 412 冲突时有界失败且不更新内存配置。
func TestMSRSaveConfigRejectsMissingRevisionAndExhaustedConflict(t *testing.T) {
	host := newFakeRefreshHost()
	p := newTestPlugin(host, Config{Enabled: false, Delay: 3, MediaServers: []string{"Emby-A"}})
	host.mu.Lock()
	host.configRevMissing = true
	host.mu.Unlock()
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err == nil || !strings.Contains(err.Error(), "修订版本号") {
		t.Fatalf("缺失修订版本应拒绝保存: %v", err)
	}
	host.mu.Lock()
	calls := host.saveCalls
	host.mu.Unlock()
	if calls != 0 {
		t.Fatalf("缺失修订版本时绝不应发出保存请求: %d", calls)
	}
	if p.currentCfgForTest().Enabled {
		t.Fatal("保存失败不应更新内存配置")
	}

	host2 := newFakeRefreshHost()
	p2 := newTestPlugin(host2, Config{Enabled: false, Delay: 3, MediaServers: []string{"Emby-A"}})
	host2.mu.Lock()
	host2.configConflictsLeft = 100
	host2.mu.Unlock()
	err := p2.saveConfig(context.Background(), map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "其他会话") {
		t.Fatalf("持续 412 应返回明确的冲突提示: %v", err)
	}
	host2.mu.Lock()
	calls2 := host2.saveCalls
	host2.mu.Unlock()
	saved2 := host2.savedSnapshot()
	if calls2 != configSaveCASAttempts {
		t.Fatalf("冲突重试次数应有界 (%d)，实际 %d", configSaveCASAttempts, calls2)
	}
	if len(saved2) != 0 || p2.currentCfgForTest().Enabled {
		t.Fatal("冲突耗尽不得写入宿主或更新内存配置")
	}
}
