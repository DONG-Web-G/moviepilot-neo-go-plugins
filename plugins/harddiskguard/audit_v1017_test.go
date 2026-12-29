package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestV1017ManifestActionRoutesAndUIWriteBudgets 固化手动动作与 UI 等待预算：
// 宿主默认动作超时 60s；/run、/scan、/cleanup_history 由宿主内置 10 分钟白名单覆盖；
// 原生声明式 UI（ui:esm 未授权回退）会直接调用的写状态动作通过 manifest.action_routes
// 显式声明 180s；iframe 侧对应写动作的客户端等待预算同步提升。
func TestV1017ManifestActionRoutesAndUIWriteBudgets(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	want := map[string]int{
		"/config":         180,
		"/clear":          180,
		"/clear_history":  180,
		"/force_cleanup":  180,
		"/cleanup_force":  180,
		"/restore_config": 180,
		"/meta":           240,
		"/browse_dirs":    120,
		"/local-folders":  120,
	}
	got := map[string]int{}
	for _, rt := range m.ActionRoutes {
		norm, perr := pluginsdk.ValidateActionRoutePrefix(rt.Prefix)
		if perr != nil {
			t.Fatalf("action_route prefix invalid: %+v: %v", rt, perr)
		}
		if rt.MinRole != "admin" {
			t.Fatalf("action_route must keep admin min_role: %+v", rt)
		}
		if rt.TimeoutSeconds < 1 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Fatalf("action_route timeout out of range: %+v", rt)
		}
		got[norm] = rt.TimeoutSeconds
	}
	for prefix, seconds := range want {
		if got[prefix] != seconds {
			t.Fatalf("action_route %s timeout=%d, want %d (all=%+v)", prefix, got[prefix], seconds, got)
		}
	}

	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(raw)
	for _, marker := range []string{
		"api('/run', 'POST', {}, 600000)",
		"api('/clear_history', 'POST', {}, 180000)",
		"api('/config', 'POST', payload, 180000)",
		"api('/meta', 'GET', undefined, 240000)",
		"api('/browse_dirs?path=' + encodeURIComponent(target), 'GET', undefined, 120000)",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("ui/index.html missing wait budget marker %q", marker)
		}
	}
}

// TestV1017MoveRequestPassesHostNativeCleanupContract 固化 v1.0.17 storage.move 新字段的接入：
// cleanup_empty_parents=true 与 preserve_dirs=[保种根, 任务保存目录] 随真实移动请求下发，
// 响应的 cleaned_empty_dirs 汇总到运行摘要；宿主已确认清理时不再走插件侧历史清理路径。
func TestV1017MoveRequestPassesHostNativeCleanupContract(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{fileSourceTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: true, Storage: "local", TargetPath: "/upload/tv", Total: 1, MovedCount: 1, CleanedEmptyDirs: 1,
		Items: []pluginsdk.StorageMoveItemResult{{
			SourcePath: "/seed/tv/Show/Show.mkv", TargetPath: "/upload/tv/tv/Show/Show.mkv",
			Status: pluginsdk.StorageMoveStatusMoved, CleanedEmptyDirs: 1,
		}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(h.moveCalls) != 1 {
		t.Fatalf("expected one storage.move call, got %d", len(h.moveCalls))
	}
	mv := h.moveCalls[0]
	if !mv.CleanupEmptyParents || mv.DryRun || mv.OnConflict != pluginsdk.StorageMoveConflictSkip {
		t.Fatalf("unexpected storage.move cleanup contract: %+v", mv)
	}
	if len(mv.PreserveDirs) != 2 || mv.PreserveDirs[0] != "/seed" || mv.PreserveDirs[1] != "/seed/tv" {
		t.Fatalf("preserve_dirs must protect seed root and task save path, got %+v", mv.PreserveDirs)
	}
	if sum.EmptyDirsRemoved != 1 || sum.ParentWarnings != 0 {
		t.Fatalf("host cleaned_empty_dirs must be counted, summary=%+v", sum)
	}
	if len(h.deleteDirs) != 0 {
		t.Fatalf("host-confirmed cleanup must not be duplicated by plugin-side delete: %+v", h.deleteDirs)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if !st.ParentChecked || !st.ParentRemoved || st.ParentWarning != "" {
		t.Fatalf("parent cleanup state not confirmed: %+v", st)
	}
}
