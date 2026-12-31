package main

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestR2StorageDeleteErrorClassification(t *testing.T) {
	policyCases := []error{
		pluginsdk.ErrPolicyBlocked,
		errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 禁止通过符号链接执行删除操作"),
		errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 禁止删除已授权根目录本身 \"/seed\""),
		errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 目标路径 \"/other/a\" 不在已授权下载/媒体/转移根目录的严格子路径范围内"),
		errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 宿主未配置允许删除的本地下载/媒体/转移根目录"),
	}
	for _, err := range policyCases {
		if !isStoragePolicyBlocked(err) {
			t.Fatalf("expected deterministic host policy block: %v", err)
		}
		if isStoragePathGone(err) {
			t.Fatalf("policy block must not be classified as path gone: %v", err)
		}
	}

	// 普通 permission denied（非 policy 拒绝头）仍保留可重试告警语义，不收敛为永久跳过。
	permErr := errors.New("HTTP 403 Forbidden: 目标路径不存在或不可访问: lstat /seed/tv/LegacyShow: permission denied")
	if isStoragePolicyBlocked(permErr) || isStoragePathGone(permErr) {
		t.Fatalf("ordinary permission denied must remain retryable, not policy-blocked or gone")
	}

	nonEmpty := errors.New("宿主返回错误 (400): 目标目录非空，删除非空目录必须显式设置 recursive=true 并提供匹配的 confirm_token")
	if !isStorageDirNonEmpty(nonEmpty) {
		t.Fatalf("host 400 non-empty response not recognized: %v", nonEmpty)
	}
	if isStorageDirNonEmpty(policyCases[0]) || isStorageDirNonEmpty(errors.New("宿主返回错误 (400): 目录递归删除必须提供匹配的 confirm_token")) {
		t.Fatal("non-nonempty 400 or policy error misclassified as non-empty directory")
	}
	if !isStoragePathGone(errors.New("宿主返回错误 (404): storage not found: no such file or directory")) {
		t.Fatal("HTTP 404 missing target must be recognized by isStoragePathGone")
	}
}

func r2LegacyCleanupCaps() CapabilitySet {
	return CapabilitySet{LegacyEmptyParents: CapabilityStatus{Supported: true}}
}

func r2LegacyDirs() []DirPair {
	return []DirPair{{Name: "剧集", MediaType: "tv", SeedRoot: "/seed", UploadRoot: "/up"}}
}

func TestR2LegacyCleanupConvergesOnHost403Policy(t *testing.T) {
	// 删除阶段命中符号链接 403 policy：非递归、不带 confirm_token，状态一次收敛且后续轮次不再访问宿主。
	h := newFakeHost()
	h.storageDeleteErr = errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 禁止通过符号链接执行删除操作")
	p := NewPlugin()
	p.host = h
	st := legacyMovedState()
	p.states = map[string]TaskState{st.Key: st}

	removed, warnings := p.cleanupLegacyEmptyParents(context.Background(), h, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	if removed != 0 || warnings != 0 || len(h.deleteDirs) != 1 {
		t.Fatalf("first pass removed=%d warnings=%d calls=%d", removed, warnings, len(h.deleteDirs))
	}
	if h.deleteDirs[0].Recursive || h.deleteDirs[0].ConfirmToken != "" {
		t.Fatalf("empty-parent cleanup must use non-recursive delete without confirm_token: %+v", h.deleteDirs[0])
	}
	got := p.states[st.Key]
	if !got.ParentChecked || got.ParentWarning == "" || got.ParentRemoved {
		t.Fatalf("symlink policy state must converge with fixed note: %+v", got)
	}
	firstNote := got.ParentWarning

	removed, warnings = p.cleanupLegacyEmptyParents(context.Background(), h, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	if removed != 0 || warnings != 0 || len(h.deleteDirs) != 1 {
		t.Fatalf("converged state retried host calls: removed=%d warnings=%d calls=%d", removed, warnings, len(h.deleteDirs))
	}
	if p.states[st.Key].ParentWarning != firstNote {
		t.Fatalf("fixed policy note changed on later rounds: %q", p.states[st.Key].ParentWarning)
	}

	// 读取阶段命中白名单/根边界 403 policy：不调用删除接口，直接收敛 ParentChecked。
	h2 := newFakeHost()
	h2.storageListErr = errors.New("宿主返回错误 (403): ErrStoragePolicyDenied: 目标路径不在已授权下载/媒体/转移根目录的严格子路径范围内")
	p2 := NewPlugin()
	p2.states = map[string]TaskState{st.Key: st}
	removed, warnings = p2.cleanupLegacyEmptyParents(context.Background(), h2, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	if removed != 0 || warnings != 0 || len(h2.deleteDirs) != 0 || !p2.states[st.Key].ParentChecked {
		t.Fatalf("list 403 policy did not converge cleanly: removed=%d warn=%d del=%d st=%+v", removed, warnings, len(h2.deleteDirs), p2.states[st.Key])
	}
}

func TestR2LegacyCleanupNonEmptyAndGoneStates(t *testing.T) {
	// storage/list 过滤符号链接导致假空，宿主 os.ReadDir 复核返回 400 非空：不刷告警且保留后续重试。
	h := newFakeHost()
	h.storageDeleteErr = errors.New("宿主返回错误 (400): 目标目录非空，删除非空目录必须显式设置 recursive=true 并提供匹配的 confirm_token")
	p := NewPlugin()
	st := legacyMovedState()
	p.states = map[string]TaskState{st.Key: st}

	removed, warnings := p.cleanupLegacyEmptyParents(context.Background(), h, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	got := p.states[st.Key]
	if removed != 0 || warnings != 0 || got.ParentChecked || got.ParentWarning != "" {
		t.Fatalf("400 non-empty must stay retryable without warning spam: removed=%d warn=%d st=%+v", removed, warnings, got)
	}
	// 目录后来真正清空后下一轮应能成功删除。
	h.storageDeleteErr = nil
	removed, warnings = p.cleanupLegacyEmptyParents(context.Background(), h, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	got = p.states[st.Key]
	if removed != 1 || warnings != 0 || !got.ParentChecked || !got.ParentRemoved || got.ParentWarning != "" {
		t.Fatalf("later retry after directory emptied failed: removed=%d st=%+v", removed, got)
	}

	// 目标已被并发/原生清理删除（404 不存在）：幂等收敛，不告警。
	h3 := newFakeHost()
	h3.storageListErr = errors.New("宿主返回错误 (404): storage not found: no such file or directory")
	p3 := NewPlugin()
	p3.states = map[string]TaskState{st.Key: st}
	removed, warnings = p3.cleanupLegacyEmptyParents(context.Background(), h3, Config{CleanupEmptyParents: true}, r2LegacyDirs(), r2LegacyCleanupCaps())
	if removed != 0 || warnings != 0 || !p3.states[st.Key].ParentChecked || len(h3.deleteDirs) != 0 {
		t.Fatalf("404 gone parent must converge idempotently without delete: removed=%d warn=%d st=%+v", removed, warnings, p3.states[st.Key])
	}
}

func TestR2LegacyCleanupNeverTouchesOtherPairSeedRoot(t *testing.T) {
	h := newFakeHost()
	st := legacyMovedState()
	st.SourcePath = "/seed/tv/file.mkv"
	st.SavePath = "/seed"
	st.SourceRoot = "/seed"
	p := NewPlugin()
	p.states = map[string]TaskState{st.Key: st}
	dirs := []DirPair{
		{SeedRoot: "/seed", UploadRoot: "/up"},
		{SeedRoot: "/seed/tv", UploadRoot: "/up/tv"}, // 嵌套保种根：parent=/seed/tv 恰为另一映射的 SeedRoot
	}
	removed, warnings := p.cleanupLegacyEmptyParents(context.Background(), h, Config{CleanupEmptyParents: true}, dirs, r2LegacyCleanupCaps())
	if removed != 0 || warnings != 0 || len(h.deleteDirs) != 0 || !p.states[st.Key].ParentChecked {
		t.Fatalf("other mapping SeedRoot must never be deleted: removed=%d del=%+v st=%+v", removed, h.deleteDirs, p.states[st.Key])
	}
}

func TestR2CapabilitiesProbeFailureFailsClosedWithoutHandshakeFallback(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())

	if caps := p.capabilities(context.Background()); !caps.StorageMove.Supported {
		t.Fatalf("expected storage move supported with full capabilities and grants: %+v", caps.StorageMove)
	}
	// capabilities 端点探测失败（含不支持或网络错误）不得回退握手快照或 manifest 声明。
	h.capsErr = pluginsdk.ErrUnsupportedCapability
	if caps := p.capabilities(context.Background()); caps.StorageMove.Supported || caps.CleanupHistory.Supported {
		t.Fatalf("failed capability probe must fail closed: %+v", caps.StorageMove)
	}
	h.capsErr = errors.New("ud bridge timeout")
	if caps := p.capabilities(context.Background()); caps.StorageMove.Supported {
		t.Fatalf("transient capability probe timeout must fail closed: %+v", caps.StorageMove)
	}
	// 探测成功但权限被宿主收回时，即使 manifest 声明了 storage:move 也不可执行移动。
	h.capsErr = nil
	h.caps.GrantedPermissions = []string{pluginsdk.PermStorageRead}
	if caps := p.capabilities(context.Background()); caps.StorageMove.Supported {
		t.Fatalf("revoked storage:move grant must fail closed despite manifest permission: %+v", caps.StorageMove)
	}
}

// r2ConfigHost 包装 fakeHost 提供最新宿主配置 CAS 接口（ConfigGetWithRevision +
// ConfigSaveIfMatch）与可控失败/延迟，用于测试配置互斥、CAS 合并与回滚。
type r2ConfigHost struct {
	hostAPI
	mu          sync.Mutex
	live        map[string]any
	rev         int
	saves       []map[string]any
	saveErr     error
	saveStarted chan struct{}
	saveRelease chan struct{}
}

func (h *r2ConfigHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]any, len(h.live))
	for k, v := range h.live {
		out[k] = v
	}
	rev := h.rev
	if rev <= 0 {
		rev = 1
	}
	return out, "rev-" + strconv.Itoa(rev), nil
}

func (h *r2ConfigHost) ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error) {
	if strings.TrimSpace(ifMatch) == "" {
		return "", errors.New("ifMatch 不能为空")
	}
	h.mu.Lock()
	started := h.saveStarted
	release := h.saveRelease
	err := h.saveErr
	h.saveStarted = nil // 仅第一次保存阻塞/注入错误
	h.saveErr = nil
	h.mu.Unlock()
	if started != nil {
		close(started)
		if release != nil {
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := make(map[string]any, len(cfg))
	for k, v := range cfg {
		cp[k] = v
	}
	h.saves = append(h.saves, cp)
	h.live = cp
	h.rev++
	return "rev-" + strconv.Itoa(h.rev), nil
}

func TestR2SaveConfigPartialOverlayAndLiveExtraKeys(t *testing.T) {
	base := newFakeHost()
	ch := &r2ConfigHost{hostAPI: base, live: map[string]any{"host_ext_key": "keep-live"}}
	p := NewPlugin()
	p.host = ch
	p.cfg = Config{
		MinSeedHours: 120, RequiredTags: "keepTag",
		DirPairs: "剧集 | tv | /seed/tv => /up/tv", CheckIntervalMin: 30,
	}
	if err := p.saveConfig(context.Background(), map[string]any{"min_seed_hours": 200}); err != nil {
		t.Fatalf("partial saveConfig failed: %v", err)
	}
	if p.cfg.MinSeedHours != 200 || p.cfg.RequiredTags != "keepTag" || p.cfg.DirPairs != "剧集 | tv | /seed/tv => /up/tv" || p.cfg.CheckIntervalMin != 30 {
		t.Fatalf("partial save reset unsubmitted fields: %+v", p.cfg)
	}
	ch.mu.Lock()
	saved := ch.saves[len(ch.saves)-1]
	ch.mu.Unlock()
	if saved["host_ext_key"] != "keep-live" || saved["required_tags"] != "keepTag" {
		t.Fatalf("ConfigSave must preserve live host extra keys and typed fields: %+v", saved)
	}
}

func TestR2ConcurrentSaveConfigRollbackDoesNotClobberNewerConfig(t *testing.T) {
	base := newFakeHost()
	ch := &r2ConfigHost{
		hostAPI:     base,
		live:        map[string]any{},
		saveErr:     errors.New("injected host ConfigSave failure"),
		saveStarted: make(chan struct{}),
		saveRelease: make(chan struct{}),
	}
	p := NewPlugin()
	p.host = ch
	p.cfg = Config{MinSeedHours: 50, RequiredTags: "initial", DirPairs: "剧集 | tv | /seed/tv => /up/tv", CheckIntervalMin: 30}

	firstErr := make(chan error, 1)
	go func() {
		// 阻塞期间携带 RequiredTags="badRollback"，随后注入失败回滚。
		firstErr <- p.saveConfig(context.Background(), map[string]any{"required_tags": "badRollback"})
	}()
	select {
	case <-ch.saveStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first save did not reach host ConfigSave")
	}

	secondDone := make(chan error, 1)
	go func() {
		secondDone <- p.saveConfig(context.Background(), map[string]any{"min_seed_hours": 88})
	}()
	// 第二个 save 在第一个持锁阻塞期间不得并发进入 ConfigSave 或提前改完状态。
	select {
	case err := <-secondDone:
		t.Fatalf("second save bypassed configMu serialization: err=%v", err)
	case <-time.After(40 * time.Millisecond):
	}

	close(ch.saveRelease)
	if err := <-firstErr; err == nil {
		t.Fatal("expected injected first save failure")
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second save failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second save did not finish after first released lock")
	}

	if p.cfg.MinSeedHours != 88 || p.cfg.RequiredTags != "initial" {
		t.Fatalf("failed save rollback overwrote newer config or leaked failed value: %+v", p.cfg)
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	last := ch.saves[len(ch.saves)-1]
	if !strings.Contains(last["required_tags"].(string), "initial") || last["min_seed_hours"] != 88 {
		t.Fatalf("persisted host config diverged from effective memory config: %+v", last)
	}
}
