package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func widgetResolvePath(t *testing.T, value any, dotPath string) (any, bool) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var current any
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	for _, segment := range strings.Split(dotPath, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[segment]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func TestManifestDashboardWidgetBindsStateAndConfigSwitch(t *testing.T) {
	manifest, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	widgets := manifest.EffectiveDashboardWidgets()
	if len(widgets) != 1 {
		t.Fatalf("dashboard widgets=%d want 1", len(widgets))
	}
	w := widgets[0]
	if w.Title != "硬盘守卫" || w.EnabledConfigKey != "dashboard_widget" || w.DataAction != "/state" {
		t.Fatalf("widget binding mismatch: %+v", w)
	}
	if w.RefreshIntervalSec != 60 || w.Mode != pluginsdk.DashboardWidgetModeDeclarative {
		t.Fatalf("widget refresh/mode mismatch: %+v", w)
	}
	if len(w.Cards) < 5 {
		t.Fatalf("dashboard cards=%d want >=5", len(w.Cards))
	}
	if _, err := pluginsdk.ValidateDashboardActionPath(w.DataAction); err != nil {
		t.Fatalf("widget data_action rejected: %v", err)
	}

	h := newFakeHost()
	h.caps = futureCaps()
	p := NewPlugin()
	p.host = h
	installManifest(p, *manifest)
	p.cfg = scanConfig(true)
	snapshot := p.buildState(context.Background())
	for _, card := range w.Cards {
		if card.DataPath == "" {
			continue
		}
		if !pluginsdk.IsSafeDataPath(card.DataPath) {
			t.Fatalf("unsafe widget data_path %q", card.DataPath)
		}
		if _, ok := widgetResolvePath(t, snapshot, card.DataPath); !ok {
			t.Fatalf("widget data_path %q missing from /state snapshot", card.DataPath)
		}
	}
}

func TestDashboardWidgetCapabilityDetectedFromHostFeature(t *testing.T) {
	h := newFakeHost()
	h.caps.Features = nil
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	if caps := p.capabilities(context.Background()); caps.DashboardWidgets.Supported {
		t.Fatalf("dashboard widgets must be unsupported without host feature: %+v", caps.DashboardWidgets)
	}
	h.caps = futureCaps()
	if caps := p.capabilities(context.Background()); !caps.DashboardWidgets.Supported {
		t.Fatalf("dashboard widgets should be detected: %+v", caps.DashboardWidgets)
	}
}

func TestCleanupEmptyParentsDefaultsTrueButDoesNotMakeDefaultConfigMeaningful(t *testing.T) {
	defaults := defaultConfig()
	if !defaults.CleanupEmptyParents {
		t.Fatal("cleanup_empty_parents should default true to match upstream")
	}
	if defaults.Meaningful() {
		t.Fatal("default config must not be treated as user data")
	}
	parsed, err := parseConfigMap(map[string]any{})
	if err != nil || !parsed.CleanupEmptyParents || parsed.Meaningful() {
		t.Fatalf("parsed defaults mismatch: cfg=%+v err=%v", parsed, err)
	}
	disabled, err := parseConfigMap(map[string]any{"cleanup_empty_parents": false})
	if err != nil || disabled.CleanupEmptyParents || !disabled.Meaningful() {
		t.Fatalf("explicit false cleanup mismatch: cfg=%+v err=%v", disabled, err)
	}
}

func legacyMovedState() TaskState {
	return TaskState{
		Key:        "qb|legacy",
		Stage:      stageMoved,
		Name:       "LegacyShow",
		Downloader: "qb",
		Hash:       "legacy",
		SavePath:   "/seed/tv",
		SourcePath: "/seed/tv/LegacyShow/LegacyShow.mkv",
		SourceRoot: "/seed",
		Cleanup:    "done",
	}
}

func TestLegacyMovedEmptyParentCleanup(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.storageEntries = map[string][]pluginsdk.StorageEntry{}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	p.cfg.CleanupHistoryEnabled = false
	state := legacyMovedState()
	p.states = map[string]TaskState{state.Key: state}

	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.EmptyDirsRemoved != 1 || len(h.deleteDirs) != 1 {
		t.Fatalf("empty dirs removed=%d deleteDirs=%+v", sum.EmptyDirsRemoved, h.deleteDirs)
	}
	if h.deleteDirs[0].Path != "/seed/tv/LegacyShow" || h.deleteDirs[0].Recursive {
		t.Fatalf("unsafe legacy cleanup request: %+v", h.deleteDirs[0])
	}
	st := p.states[state.Key]
	if !st.ParentChecked || !st.ParentRemoved || st.ParentWarning != "" {
		t.Fatalf("legacy state after cleanup=%+v", st)
	}

	// A non-empty task folder is preserved.
	state.ParentChecked = false
	state.ParentRemoved = false
	p.states = map[string]TaskState{state.Key: state}
	h.storageEntries["local|/seed/tv/LegacyShow"] = []pluginsdk.StorageEntry{{Name: "remaining.mkv"}}
	h.deleteDirs = nil
	sum, err = p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if sum.EmptyDirsRemoved != 0 || len(h.deleteDirs) != 0 {
		t.Fatalf("non-empty parent deleted: sum=%+v calls=%+v", sum, h.deleteDirs)
	}
	if st = p.states[state.Key]; st.ParentChecked || st.ParentRemoved {
		t.Fatalf("non-empty parent must stay retryable: %+v", st)
	}

	// Once the folder becomes empty again on a later scan, cleanup is retried.
	delete(h.storageEntries, "local|/seed/tv/LegacyShow")
	sum, err = p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("third run: %v", err)
	}
	if sum.EmptyDirsRemoved != 1 || len(h.deleteDirs) != 1 || h.deleteDirs[0].Path != "/seed/tv/LegacyShow" {
		t.Fatalf("retry after folder became empty failed: sum=%+v calls=%+v", sum, h.deleteDirs)
	}
	if st = p.states[state.Key]; !st.ParentChecked || !st.ParentRemoved {
		t.Fatalf("state after retry=%+v", st)
	}
}

func TestGenerationResetOnReusedHash(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	task := scanTask()
	task["added_on"] = 1700000100.0
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{task}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	old := TaskState{
		Key: taskKey("qb", "abcdef"), Stage: stageMoved, Name: "OldGeneration", Downloader: "qb", Hash: "abcdef",
		SavePath: "/seed/tv", SourcePath: "/seed/tv/Old", SourceRoot: "/seed", AddedOn: 1700000000, Cleanup: "done",
	}
	p.states = map[string]TaskState{old.Key: old}
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.GenerationResets != 1 || sum.Moved != 1 || len(h.moveCalls) != 1 {
		t.Fatalf("generation reset summary=%+v moveCalls=%d", sum, len(h.moveCalls))
	}
	st := p.states[old.Key]
	if st.AddedOn != 1700000100 || st.Stage != stageMoved || st.SourcePath != "/seed/tv/Show.S01" {
		t.Fatalf("new generation state=%+v", st)
	}
}

func TestGenerationResetDropsStaleStateForIncompleteNewTask(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	task := scanTask()
	task["added_on"] = 1700000200.0
	task["completed"] = false
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{task}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	old := TaskState{
		Key: taskKey("qb", "abcdef"), Stage: stageMoved, Name: "OldGeneration", Downloader: "qb", Hash: "abcdef",
		SavePath: "/seed/tv", SourcePath: "/seed/tv/Old", SourceRoot: "/seed", AddedOn: 1700000000, Cleanup: "done",
	}
	p.states = map[string]TaskState{old.Key: old}
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.GenerationResets != 1 || len(h.moveCalls) != 0 {
		t.Fatalf("summary=%+v moveCalls=%d", sum, len(h.moveCalls))
	}
	if _, ok := p.states[old.Key]; ok {
		t.Fatalf("stale moved state survived for incomplete new generation: %+v", p.states[old.Key])
	}
}

func TestMoveMissingSourceClassifiedSkipped(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h.moveErr = errors.New("本地源文件不存在")
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Moved != 0 || sum.Skipped != 1 || sum.Failed != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.Stage != stageSkipped || !strings.Contains(st.Detail, "本地源文件不存在") {
		t.Fatalf("state=%+v", st)
	}
}

func TestHostCleanedEmptyDirsAndWarningsAreSurfaced(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: true, Storage: "local", TargetPath: "/upload/tv", Total: 1, MovedCount: 1, CleanedEmptyDirs: 2,
		Items: []pluginsdk.StorageMoveItemResult{{
			SourcePath: "/seed/tv/Show.S01", TargetPath: "/upload/tv/Show.S01",
			Status: pluginsdk.StorageMoveStatusMoved, CleanedEmptyDirs: 2,
			CleanupWarnings: []string{"父目录清理失败一次"},
		}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.EmptyDirsRemoved != 2 || sum.ParentWarnings != 1 {
		t.Fatalf("summary=%+v", sum)
	}
	if len(h.moveCalls) != 1 || !h.moveCalls[0].CleanupEmptyParents || len(h.moveCalls[0].PreserveDirs) != 2 {
		t.Fatalf("move cleanup request=%+v", h.moveCalls)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.ParentChecked || !st.ParentRemoved || !strings.Contains(st.ParentWarning, "父目录清理失败一次") {
		t.Fatalf("state=%+v", st)
	}
}

func fileSourceTask() map[string]any {
	task := scanTask()
	task["content_path"] = "/seed/tv/Show/Show.mkv"
	return task
}

func TestHostCleanedWithoutWarningsSkipsLegacyDelete(t *testing.T) {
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
		t.Fatalf("run: %v", err)
	}
	if sum.EmptyDirsRemoved != 1 || sum.ParentWarnings != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	if len(h.deleteDirs) != 0 {
		t.Fatalf("legacy cleanup duplicated a host-confirmed cleanup: %+v", h.deleteDirs)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if !st.ParentChecked || !st.ParentRemoved || st.ParentWarning != "" {
		t.Fatalf("state=%+v", st)
	}
}

func TestHostZeroCleanedFallsBackToLegacyEmptyParentCleanup(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{fileSourceTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: true, Storage: "local", TargetPath: "/upload/tv", Total: 1, MovedCount: 1,
		Items: []pluginsdk.StorageMoveItemResult{{
			SourcePath: "/seed/tv/Show/Show.mkv", TargetPath: "/upload/tv/tv/Show/Show.mkv",
			Status: pluginsdk.StorageMoveStatusMoved,
		}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.EmptyDirsRemoved != 1 || sum.ParentWarnings != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	if len(h.deleteDirs) != 1 || h.deleteDirs[0].Path != "/seed/tv/Show" {
		t.Fatalf("legacy fallback cleanup=%+v", h.deleteDirs)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if !st.ParentChecked || !st.ParentRemoved {
		t.Fatalf("state=%+v", st)
	}
}
