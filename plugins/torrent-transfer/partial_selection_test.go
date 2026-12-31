package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/bencode"
)

func writeFastResumeForTest(t *testing.T, dir, hash string, fields map[string]any) {
	t.Helper()
	raw, err := bencode.Encode(fields)
	if err != nil {
		t.Fatalf("encode fastresume: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, hash+".fastresume"), raw, 0o644); err != nil {
		t.Fatalf("write fastresume: %v", err)
	}
}

func TestUnselectedFromFilePriority(t *testing.T) {
	if _, _, ok := unselectedFromFilePriority(nil); ok {
		t.Fatal("nil file_priority must not be flagged as partial selection")
	}
	if _, _, ok := unselectedFromFilePriority([]any{}); ok {
		t.Fatal("empty file_priority must not be flagged")
	}
	if _, _, ok := unselectedFromFilePriority([]any{int64(1), int64(2)}); ok {
		t.Fatal("all positive priorities must not be flagged")
	}
	zero, total, ok := unselectedFromFilePriority([]any{int64(0), int64(1)})
	if !ok || zero != 1 || total != 2 {
		t.Fatalf("expected 1/2 unselected, got %d/%d ok=%v", zero, total, ok)
	}
}

func TestSourceUnselectedFileCountReadsResume(t *testing.T) {
	dir := t.TempDir()
	h := ttHash(701)
	if _, _, ok := sourceUnselectedFileCount(dir, h); ok {
		t.Fatal("missing fastresume must fail-open")
	}
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})
	zero, total, ok := sourceUnselectedFileCount(dir, h)
	if !ok || zero != 1 || total != 2 {
		t.Fatalf("expected 1/2 from resume, got %d/%d ok=%v", zero, total, ok)
	}
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(1), int64(1)}})
	if _, _, ok := sourceUnselectedFileCount(dir, h); ok {
		t.Fatal("all selected files must not be flagged")
	}
	if err := os.WriteFile(filepath.Join(dir, h+".fastresume"), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := sourceUnselectedFileCount(dir, h); ok {
		t.Fatal("corrupt fastresume must fail-open")
	}
}

func TestRunTransferSkipsPartialSelectionPackAndDeduplicatesHistory(t *testing.T) {
	dir := t.TempDir()
	host, mock := newTTMockHost(t)
	h := ttHash(702)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})

	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "tr",
		FromTorrentPath: dir, TransferEmptyLabel: true, DeleteSource: true, AddTorrentTags: "转移做种",
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "部分勾选跳过 1 个") || !strings.Contains(msg, "成功 0 个") {
		t.Fatalf("partial-selection pack must be skipped, got %q", msg)
	}
	// 跑第二轮：既不重复转种，也不重复刷历史记录。
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("second runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if transfers != 0 || deletes != 0 {
		t.Fatalf("partial-selection pack must not transfer or delete source: transfers=%d deletes=%d", transfers, deletes)
	}
	p.mu.RLock()
	notedRows := 0
	for _, item := range p.history {
		if item.Status == "部分勾选跳过" {
			notedRows++
		}
	}
	p.mu.RUnlock()
	if notedRows != 1 {
		t.Fatalf("partial-selection skip history should be recorded once per fingerprint, got %d rows", notedRows)
	}
}

func TestRunTransferFullSelectionOrMissingResumeStillTransfers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prios []any
	}{
		{name: "full selection", prios: []any{int64(1), int64(1)}},
		{name: "missing resume fail-open", prios: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			host, mock := newTTMockHost(t)
			h := ttHash(703)
			src := ttSeedState(h, "stalledUP", 100, true)
			src["save_path"] = "/data"
			mock.snaps = []pluginsdk.DownloaderSnapshot{
				{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
				{Name: "tr", Type: "transmission"},
			}
			if tc.prios != nil {
				writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": tc.prios})
			}
			p := NewPlugin()
			p.host = host
			p.cfg = Config{
				Enabled: true, FromDownloader: "src", ToDownloader: "tr",
				FromTorrentPath: dir, TransferEmptyLabel: true, AddTorrentTags: "转移做种",
			}
			if _, err := p.runTransfer(context.Background()); err != nil {
				t.Fatalf("runTransfer failed: %v", err)
			}
			mock.mu.Lock()
			transfers := len(mock.transferReqs)
			mock.mu.Unlock()
			if transfers != 1 {
				t.Fatalf("expected one transfer, got %d", transfers)
			}
		})
	}
}

func TestRunTransferPartialSelectionDoesNotBlockExistingTargetDedup(t *testing.T) {
	dir := t.TempDir()
	host, mock := newTTMockHost(t)
	h := ttHash(704)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	dstSeed := ttSeedState(h, "seeding", 100, true)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{dstSeed}},
	}
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "tr", FromTorrentPath: dir,
		TransferEmptyLabel: true, DeleteDuplicate: true,
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "去重删源 1 个") {
		t.Fatalf("ready existing target must still dedup partial-selection source, got %q", msg)
	}
	mock.mu.Lock()
	deletes := len(mock.deleteReqs)
	transfers := len(mock.transferReqs)
	mock.mu.Unlock()
	if deletes != 1 || transfers != 0 {
		t.Fatalf("expected dedup delete without re-transfer, deletes=%d transfers=%d", deletes, transfers)
	}
	if deletes == 1 {
		mock.mu.Lock()
		df := mock.deleteReqs[0].DeleteFiles
		mock.mu.Unlock()
		if df {
			t.Fatal("dedup delete must never delete data files")
		}
	}
}

func TestRunTransferInheritsPartialSelectionWhenHostSupportsFileSelection(t *testing.T) {
	dir := t.TempDir()
	host, mock := newTTMockHost(t)
	mock.extraFeatures = []string{pluginsdk.HostFeatureDownloaderFileSelection}
	h := ttHash(705)
	src := ttSeedState(h, "stalledUP", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "tr", Type: "transmission"},
	}
	// 即使本地 .fastresume 标记存在未勾选文件，支持 downloader.file_selection.v1 的宿主也会原子透传文件勾选。
	writeFastResumeForTest(t, dir, h, map[string]any{"file_priority": []any{int64(0), int64(1)}})

	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "tr",
		FromTorrentPath: dir, TransferEmptyLabel: true, DeleteSource: true, AddTorrentTags: "转移做种",
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || strings.Contains(msg, "部分勾选跳过") {
		t.Fatalf("file_selection.v1 host must inherit unwanted files and transfer partial pack, got %q", msg)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if transfers != 1 {
		t.Fatalf("expected one TransferTorrent request, got %d", transfers)
	}
	if deletes != 0 {
		t.Fatalf("source must not be deleted before target verified seeding on inherited partial pack, got %d deletes", deletes)
	}
	p.mu.RLock()
	pending := len(p.pendingRemovals)
	notedRows := 0
	for _, item := range p.history {
		if item.Status == "部分勾选跳过" {
			notedRows++
		}
	}
	p.mu.RUnlock()
	if pending != 1 || notedRows != 0 {
		t.Fatalf("expected pending-removal tracking entry and no skip history: pending=%d skipRows=%d", pending, notedRows)
	}
}
