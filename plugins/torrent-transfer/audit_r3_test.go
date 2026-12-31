package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

// R3（宿主 #632 / downloader.file_selection.v1）回归：
// 部分勾选包在目标端只下载已勾选文件，宿主快照为 completed=true / progress=100 / state=seeding，
// 同时 has_unwanted_files=true、all_files_complete=false；插件不得因 all_files_complete=false 误判未就绪。

func r3PartialTargetRow(hash, rawState string, progress float64) map[string]any {
	return map[string]any{
		"hash": hash, "name": "pack-" + hash[:6], "progress": progress,
		"state": "seeding", "raw_state": rawState, "completed": true,
		"total_size": 3000, "selected_size": 2000,
		"has_unwanted_files": true, "all_files_complete": false,
		"added_on": 1700000000,
	}
}

func TestR3PartialSelectionSnapshotReadyToSeed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rawState  string
		progress  float64
		completed bool
		want      bool
	}{
		{name: "TR seeding", rawState: "seeding", progress: 100, completed: true, want: true},
		{name: "qB pausedUP awaiting autostart", rawState: "pausedUP", progress: 100, completed: true, want: true},
		{name: "qB stalledUP", rawState: "stalledUP", progress: 100, completed: true, want: true},
		{name: "still downloading unwanted files (wrong selection)", rawState: "downloading", progress: 60, completed: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := r3PartialTargetRow(ttHash(801), tc.rawState, tc.progress)
			row["completed"] = tc.completed
			list := torrentsFromSnapshot(pluginsdk.DownloaderSnapshot{Name: "tr", Type: "transmission", Torrents: []map[string]any{row}})
			if len(list) != 1 {
				t.Fatalf("expected 1 torrent, got %d", len(list))
			}
			tr := list[0]
			if !tr.HasUnwantedFilesKnown || !tr.HasUnwantedFiles {
				t.Fatalf("has_unwanted_files snapshot field must be parsed, got known=%v value=%v", tr.HasUnwantedFilesKnown, tr.HasUnwantedFiles)
			}
			st := torrentState{progress: tr.Progress, state: tr.State, amountLeft: tr.AmountLeft, errored: tr.Errored}
			if got := st.readyToSeed(); got != tc.want {
				t.Fatalf("readyToSeed=%v want %v (state=%+v)", got, tc.want, st)
			}
		})
	}
}

func TestR3ReconcilePartialSelectionSeedingTargetStartsAndDeletesSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(802)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent"},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{r3PartialTargetRow(h, "seeding", 100)}},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr"}
	pr := pendingRemoval{
		Schema: 3, Hash: h, SourceAddedOn: 1700000000, TargetHash: h, Name: "pack",
		SourceDownloader: "src", TargetDownloader: "tr", AutoStart: true, DeleteSource: true,
	}
	p.pendingRemovals[pendingRemovalKey(pr)] = pr

	msg, err := p.checkPendingQueue(context.Background())
	if err != nil {
		t.Fatalf("checkPendingQueue failed: %v", err)
	}
	if !strings.Contains(msg, "校验完成删源 1 个") {
		t.Fatalf("partial-selection target already seeding must finalize queue, got %q", msg)
	}
	mock.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	dels := append([]pluginsdk.DeleteTorrentRequest(nil), mock.deleteReqs...)
	mock.mu.Unlock()
	if len(ctrls) != 1 || ctrls[0].Action != "start" || ctrls[0].Downloader != "tr" || len(ctrls[0].Hashes) != 1 || ctrls[0].Hashes[0] != h {
		t.Fatalf("expected one start on target for partial-selection seeding pack, got %#v", ctrls)
	}
	if len(dels) != 1 || dels[0].Downloader != "src" || dels[0].Hash != h || dels[0].DeleteFiles {
		t.Fatalf("expected one generation-guarded source delete without files, got %#v", dels)
	}
	if dels[0].AddedOn == nil || *dels[0].AddedOn != 1700000000 {
		t.Fatalf("source delete must carry added_on generation guard, got %#v", dels[0].AddedOn)
	}
	p.mu.RLock()
	left := len(p.pendingRemovals)
	p.mu.RUnlock()
	if left != 0 {
		t.Fatalf("pending queue should be drained after finalize, left=%d", left)
	}
}

// DeleteDuplicate 路径：目标端为部分勾选已做种包（has_unwanted_files=true / all_files_complete=false）
// 仍属就绪，应正常去重删源（不删数据文件）且不重复转种。
func TestR3DedupDeletesSourceWhenPartialSelectionTargetSeeding(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(811)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	src["has_unwanted_files"] = true
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{r3PartialTargetRow(h, "seeding", 100)}},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true, DeleteDuplicate: true}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "去重删源 1 个") || !strings.Contains(msg, "成功 0 个") {
		t.Fatalf("partial-selection target already seeding must dedup-delete source, got %q", msg)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	dels := append([]pluginsdk.DeleteTorrentRequest(nil), mock.deleteReqs...)
	mock.mu.Unlock()
	if transfers != 0 || len(dels) != 1 || dels[0].DeleteFiles {
		t.Fatalf("expected dedup delete only without re-transfer, transfers=%d dels=%#v", transfers, dels)
	}
}

// 宿主 #632 在读取源端文件列表失败时 Fail-Closed 中止 TransferTorrent：插件必须按失败记录，
// 不删源、不建待跟踪队列、不补发任何控制动作；下一轮重试仍由宿主 Fail-Closed 拦截，不会重复入种。
func TestR3TransferSourceFilesFailClosedKeepsSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(803)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "读取源下载器 src 文件列表失败: 文件清单不可用"}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true, DeleteSource: true, AutoStart: true}

	for round := 1; round <= 2; round++ {
		msg, err := p.runTransfer(context.Background())
		if err != nil {
			t.Fatalf("round %d runTransfer failed: %v", round, err)
		}
		if !strings.Contains(msg, "失败 1 个") || !strings.Contains(msg, "成功 0 个") {
			t.Fatalf("round %d fail-closed transfer must be counted as failure, got %q", round, msg)
		}
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	adds := len(mock.addReqs)
	dels := len(mock.deleteReqs)
	ctrls := len(mock.controlReqs)
	mock.mu.Unlock()
	if transfers != 2 || adds != 0 || dels != 0 || ctrls != 0 {
		t.Fatalf("fail-closed must never delete source or enqueue control actions, transfers=%d adds=%d dels=%d ctrls=%d", transfers, adds, dels, ctrls)
	}
	p.mu.RLock()
	pending := len(p.pendingRemovals)
	foundFail := false
	for _, item := range p.history {
		if item.Status == "转移失败" && strings.Contains(item.Detail, "文件列表失败") {
			foundFail = true
		}
	}
	p.mu.RUnlock()
	if pending != 0 || !foundFail {
		t.Fatalf("fail-closed must not enqueue pending removal and must record redacted failure, pending=%d foundFail=%v", pending, foundFail)
	}
}

// 宿主 #632 非原子排除路径（qB/rTorrent/含 .pad Hybrid 目标）文件勾选对齐失败时：
// 返回 Success:true + Hash + Rechecked:false + "保持暂停、未自动启动" 告警。
// 插件不得补发 recheck，也不得把目标纳入自动开始/删源队列（skipverify 下尤其危险），并保留源任务。
func TestR3HostSelectionGuardWarningSkipsRecheckAndQueue(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(804)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	src["has_unwanted_files"] = true
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "qb", Type: "qbittorrent"},
	}
	warnMsg := "种子已添加至目标下载器 qb，但对齐源端未勾选文件失败（目标文件清单不匹配），目标种子已保持暂停、未自动启动"
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, Hash: h, Rechecked: false, Message: warnMsg}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "qb", TransferEmptyLabel: true, DeleteSource: true, AutoStart: true}

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 0 个") {
		t.Fatalf("selection guard warning must be partial success without queue entry, got %q", msg)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	ctrls := len(mock.controlReqs)
	dels := len(mock.deleteReqs)
	mock.mu.Unlock()
	if transfers != 1 || ctrls != 0 || dels != 0 {
		t.Fatalf("must not compensate recheck or delete source when host kept target paused, transfers=%d ctrls=%d dels=%d", transfers, ctrls, dels)
	}
	p.mu.RLock()
	pending := len(p.pendingRemovals)
	detail := ""
	for _, item := range p.history {
		if item.Status == "转移成功" {
			detail = item.Detail
			break
		}
	}
	p.mu.RUnlock()
	if pending != 0 {
		t.Fatalf("selection guard warning must not enqueue auto-start/delete, pending=%d", pending)
	}
	for _, needle := range []string{"勾选继承失败", "保持暂停", "已保留源任务"} {
		if !strings.Contains(detail, needle) {
			t.Fatalf("history detail must surface host selection warning %q, got %q", needle, detail)
		}
	}
}

// 宿主导出失败回退本地 .torrent + AddTorrent 时无法继承源端未勾选文件：
// 源为部分勾选包（本地 .fastresume 标记或 #632 快照 has_unwanted_files）必须放弃回退并保留源任务。
func TestR3ExportFailureFallbackRefusesPartialSelection(t *testing.T) {
	for _, tc := range []struct {
		name            string
		fastresumeMark  bool
		snapshotUnwante bool
	}{
		{name: "fastresume marks unwanted", fastresumeMark: true},
		{name: "snapshot has_unwanted_files only", snapshotUnwante: true},
		{name: "both signals", fastresumeMark: true, snapshotUnwante: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			host, mock := newTTMockHost(t)
			mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
			h := ttHash(805)
			src := ttSeedState(h, "stalledUP", 100, true)
			src["save_path"] = "/data"
			if tc.snapshotUnwante {
				src["has_unwanted_files"] = true
				src["all_files_complete"] = false
			}
			mock.snaps = []pluginsdk.DownloaderSnapshot{
				{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
				{Name: "tr", Type: "transmission"},
			}
			if tc.fastresumeMark {
				writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})
			}
			mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
				return 500, map[string]any{"success": false, "message": "从源下载器 src 导出种子失败: 旧版 qB 未实现 /api/v2/torrents/export"}
			}
			p := NewPlugin()
			p.host = host
			p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", FromTorrentPath: dir, TransferEmptyLabel: true, DeleteSource: true, AutoStart: true}

			msg, err := p.runTransfer(context.Background())
			if err != nil {
				t.Fatalf("runTransfer failed: %v", err)
			}
			if !strings.Contains(msg, "失败 1 个") {
				t.Fatalf("partial-selection fallback must fail closed, got %q", msg)
			}
			mock.mu.Lock()
			adds := len(mock.addReqs)
			dels := len(mock.deleteReqs)
			mock.mu.Unlock()
			if adds != 0 || dels != 0 {
				t.Fatalf("local AddTorrent fallback must be refused for partial-selection pack, adds=%d dels=%d", adds, dels)
			}
			p.mu.RLock()
			pending := len(p.pendingRemovals)
			detail := ""
			for _, item := range p.history {
				if item.Status == "转移失败" {
					detail = item.Detail
					break
				}
			}
			p.mu.RUnlock()
			if pending != 0 || !strings.Contains(detail, "未勾选") {
				t.Fatalf("expected fail-closed history without pending, pending=%d detail=%q", pending, detail)
			}
		})
	}
}

// #632 能力位宿主继承未勾选文件成功转种：历史明确标注已继承，宿主普通告警（Rechecked:true 时）也不得被丢弃。
func TestR3InheritedPartialSelectionDetailAndHostWarning(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(806)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	src["has_unwanted_files"] = true
	src["all_files_complete"] = false
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true, DeleteSource: true, AddTorrentTags: "转移做种"}

	if msg, err := p.runTransfer(context.Background()); err != nil || !strings.Contains(msg, "成功 1 个") {
		t.Fatalf("inherit transfer failed: msg=%q err=%v", msg, err)
	}
	p.mu.RLock()
	pending := len(p.pendingRemovals)
	detail := ""
	for _, item := range p.history {
		if item.Status == "转移成功" {
			detail = item.Detail
			break
		}
	}
	p.mu.RUnlock()
	if pending != 1 || !strings.Contains(detail, "已继承源端未勾选文件") {
		t.Fatalf("inherited partial pack must enqueue and mark detail, pending=%d detail=%q", pending, detail)
	}

	// 宿主 Rechecked:true 但带普通告警（如加种告警）：必须透传到历史，而不是当作干净成功丢弃。
	host2, mock2 := newTTMockHost(t)
	mock2.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h2 := ttHash(807)
	src2 := ttSeedState(h2, "stalledUP", 100, true)
	src2["save_path"] = "/data"
	mock2.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src2}},
		{Name: "qb", Type: "qbittorrent"},
	}
	mock2.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, Rechecked: true, Hash: h2, Message: "种子已添加至目标下载器 qb，但目标标签写入告警"}
	}
	p2 := NewPlugin()
	p2.host = host2
	p2.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "qb", TransferEmptyLabel: true}
	if _, err := p2.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	p2.mu.RLock()
	detail2 := ""
	for _, item := range p2.history {
		if item.Status == "转移成功" {
			detail2 = item.Detail
			break
		}
	}
	p2.mu.RUnlock()
	if !strings.Contains(detail2, "目标标签写入告警") {
		t.Fatalf("host warning must be surfaced even when recheck succeeded, detail=%q", detail2)
	}
}

func TestR3AlreadyExistsWarningPassedThrough(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(808)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, AlreadyExists: true, Rechecked: true, Hash: h, Message: "目标种子已存在，未覆盖其现有文件勾选状态"}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	p.mu.RLock()
	detail := ""
	for _, item := range p.history {
		if item.Status == "目标已存在" {
			detail = item.Detail
			break
		}
	}
	p.mu.RUnlock()
	if !strings.Contains(detail, "未覆盖其现有文件勾选状态") {
		t.Fatalf("already-exists host warning must be recorded, detail=%q", detail)
	}
}

// 单元校验：sourcePartialSelection 优先使用快照字段（无需 .fastresume），快照缺失时回退 fastresume。
func TestR3SourcePartialSelectionPrefersSnapshot(t *testing.T) {
	dir := t.TempDir()
	h := ttHash(809)
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})
	cfg := Config{FromType: "qbittorrent", FromTorrentPath: dir}

	if _, _, partial := sourcePartialSelection(cfg, downloader.Torrent{HasUnwantedFilesKnown: true, HasUnwantedFiles: false}, h); partial {
		t.Fatal("snapshot has_unwanted_files=false must override stale fastresume")
	}
	if _, _, partial := sourcePartialSelection(cfg, downloader.Torrent{HasUnwantedFilesKnown: true, HasUnwantedFiles: true}, ttHash(810)); !partial {
		t.Fatal("snapshot has_unwanted_files=true must flag partial without fastresume")
	}
	zero, total, partial := sourcePartialSelection(cfg, downloader.Torrent{}, h)
	if !partial || zero != 1 || total != 2 {
		t.Fatalf("fallback to fastresume expected 1/2, got %d/%d partial=%v", zero, total, partial)
	}
}
