package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// R4（宿主 #635 / downloader.transfer.warning_code.v1）回归：
// 宿主以结构化 warning_code 表达 TransferTorrent 部分成功与护栏告警，插件优先按 code 分支，
// 缺失 code 时仍回退原有中文 Message 文本匹配。

// selection_guard_failed：即使 Message 不含旧文案标记，也必须按 code 判定为目标保持暂停、
// 跳过 recheck 补偿、不进入自动开始/删源队列并保留源任务。
func TestR4WarningCodeSelectionGuardFailedWithoutLegacyText(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection, pluginsdk.HostFeatureDownloaderTransferWarningCode}
	h := ttHash(901)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "qb", Type: "qbittorrent"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success:     true,
			Hash:        h,
			Rechecked:   false,
			WarningCode: pluginsdk.TransferWarningSelectionGuardFailed,
			Message:     "文件勾选对齐失败", // 不含历史中文兜底标记
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "qb", TransferEmptyLabel: true, DeleteSource: true, AutoStart: true}

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 0 个") {
		t.Fatalf("selection_guard_failed must be partial success without queue entry, got %q", msg)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	ctrls := len(mock.controlReqs)
	dels := len(mock.deleteReqs)
	mock.mu.Unlock()
	if transfers != 1 || ctrls != 0 || dels != 0 {
		t.Fatalf("warning_code must skip recheck compensation and source delete: transfers=%d ctrls=%d dels=%d", transfers, ctrls, dels)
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
		t.Fatalf("selection_guard_failed must not enqueue auto-start/delete, pending=%d", pending)
	}
	for _, needle := range []string{"勾选继承失败", "保持暂停", "对齐失败"} {
		if !strings.Contains(detail, needle) {
			t.Fatalf("history detail must surface warning code fallback %q, got %q", needle, detail)
		}
	}
}

// recheck_failed：显式 recheck 失败且 Message 为空时，仍应按 warning_code 进入有界补发重检，
// 补发成功按干净成功闭环（不丢弃补偿路径）。
func TestR4WarningCodeRecheckFailedTriggersCompensation(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderTransferWarningCode}
	h := ttHash(902)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "qb", Type: "qbittorrent"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success:     true,
			Hash:        h,
			Rechecked:   false,
			WarningCode: pluginsdk.TransferWarningRecheckFailed,
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "qb", TransferEmptyLabel: true}

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 0 个") {
		t.Fatalf("compensated recheck failure must end as clean success, got %q", msg)
	}
	mock.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	dels := len(mock.deleteReqs)
	mock.mu.Unlock()
	if len(ctrls) != 1 || ctrls[0].Action != "recheck" || ctrls[0].Downloader != "qb" {
		t.Fatalf("expected one compensating recheck control, got %#v", ctrls)
	}
	if dels != 0 {
		t.Fatalf("no source delete configured, dels=%d", dels)
	}
}

// already_exists_selection_kept：Message 省略时由 warning_code 映射兜底告警文案，
// 目标已存在跳过并携带“未覆盖其现有文件勾选状态”说明。
func TestR4WarningCodeAlreadyExistsSelectionKeptFallbackText(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderTransferWarningCode}
	h := ttHash(903)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		// 宿主按安全优先级收敛仅返回单个 warning_code；测试 Message 为空以验证插件内置兜底文案。
		return 200, pluginsdk.TransferTorrentResponse{
			Success:       true,
			Hash:          h,
			AlreadyExists: true,
			WarningCode:   pluginsdk.TransferWarningAlreadyExistsSelectionKept,
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true}

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "已存在跳过 1 个") {
		t.Fatalf("already exists should be skipped, got %q", msg)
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
		t.Fatalf("already_exists_selection_kept warning_code fallback must be recorded, got %q", detail)
	}
}

// start_failed：目标完成入种与文件勾选继承但恢复启动失败，按成功处理并透传警告，
// 仍需纳入待跟踪队列以由插件 Autostart 后续补启动/删源（不误当作 selection guard 失败跳过队列）。
func TestR4WarningCodeStartFailedKeepsPendingQueue(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderTransferWarningCode}
	h := ttHash(904)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success:     true,
			Hash:        h,
			Rechecked:   true,
			WarningCode: pluginsdk.TransferWarningStartFailed,
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", TransferEmptyLabel: true, AutoStart: true}

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 1 个") {
		t.Fatalf("start_failed must keep pending tracking for autostart retry, got %q", msg)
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
	if pending != 1 {
		t.Fatalf("start_failed must enqueue pending auto-start, pending=%d", pending)
	}
	if !strings.Contains(detail, "恢复启动失败") {
		t.Fatalf("start_failed warning_code fallback must be recorded, got %q", detail)
	}
}
