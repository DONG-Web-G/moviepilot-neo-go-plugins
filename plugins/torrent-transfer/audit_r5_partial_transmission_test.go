package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 部分勾选包从 qB 转到 Transmission 等非 qB 目标时，未勾选文件与已勾选文件共享的边界分片
// 在目标端无法凑齐（源数据目录不含未勾选文件字节）→ 目标停在 99.x% 且保持暂停，
// 「校验完成后自动开始/删源」永不触发。必须跳过转移并保留源任务；qB→qB 仍允许继承未勾选文件。
func TestR5PartialSelectionToTransmissionSkipsToAvoidPausedDeadlock(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(901)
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

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "部分勾选跳过 1 个") || !strings.Contains(msg, "成功 0 个") {
		t.Fatalf("partial qb→transmission must be skipped, msg=%q", msg)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if transfers != 0 || deletes != 0 {
		t.Fatalf("must not transfer or delete source: transfers=%d deletes=%d", transfers, deletes)
	}
	p.mu.RLock()
	pending := len(p.pendingRemovals)
	detail := ""
	rows := 0
	for _, item := range p.history {
		if item.Status == "部分勾选跳过" {
			rows++
			detail = item.Detail
		}
	}
	p.mu.RUnlock()
	if pending != 0 {
		t.Fatalf("skipped partial must not enqueue pending removals, pending=%d", pending)
	}
	if rows != 1 || !strings.Contains(detail, "不支持跨文件边界分片的部分做种") || !strings.Contains(detail, "transmission") {
		t.Fatalf("expected one skip history with boundary-piece reason, rows=%d detail=%q", rows, detail)
	}

	// 第二轮：仍跳过且不重复写历史。
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("second runTransfer failed: %v", err)
	}
	p.mu.RLock()
	rows2 := 0
	for _, item := range p.history {
		if item.Status == "部分勾选跳过" {
			rows2++
		}
	}
	p.mu.RUnlock()
	if rows2 != 1 {
		t.Fatalf("skip history must be deduplicated per fingerprint, got %d rows", rows2)
	}
}
