package main

import (
	"context"
	"testing"

	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

func TestStaleGenerationResetScopedToSourceDownloader(t *testing.T) {
	p := NewPlugin()
	ctx := context.Background()
	h := ttHash(71)

	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "srcA-old", SourceDownloader: "srcA", TargetDownloader: "dst", SourceAddedOn: 100, DeleteSource: true})
	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "srcB-same", SourceDownloader: "srcB", TargetDownloader: "dst", SourceAddedOn: 100, DeleteSource: true})
	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "auto-only", SourceDownloader: "srcA", TargetDownloader: "dst2", SourceAddedOn: 100, AutoStart: true})

	cfg := Config{FromDownloader: "srcA", ToDownloader: "dst"}
	removed := p.supersedeStalePendingGenerations(ctx, cfg, []downloader.Torrent{{Hash: h, AddedOn: 200}})
	if removed != 1 {
		t.Fatalf("only the old-generation delete entry of srcA should be removed, removed=%d", removed)
	}

	p.mu.RLock()
	_, srcAOld := p.pendingRemovals[pendingRemovalKey(pendingRemoval{Hash: h, SourceDownloader: "srcA", TargetDownloader: "dst"})]
	_, srcB := p.pendingRemovals[pendingRemovalKey(pendingRemoval{Hash: h, SourceDownloader: "srcB", TargetDownloader: "dst"})]
	_, autoOnly := p.pendingRemovals[pendingRemovalKey(pendingRemoval{Hash: h, SourceDownloader: "srcA", TargetDownloader: "dst2", DeleteSource: false})]
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if srcAOld {
		t.Fatal("old generation srcA delete entry should be superseded")
	}
	if !srcB {
		t.Fatal("same hash entry of another source downloader must be preserved")
	}
	if !autoOnly {
		t.Fatal("auto-start-only entry must not be dropped by generation reset")
	}
	if len(hist) != 1 || hist[0].Status != "旧代际待跟踪已失效" {
		t.Fatalf("expected one supersede history record, got %+v", hist)
	}
}

func TestPendingHashSetScopedToSourceAndGeneration(t *testing.T) {
	p := NewPlugin()
	ctx := context.Background()
	h := ttHash(72)

	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "srcA", SourceDownloader: "srcA", TargetDownloader: "dst", SourceAddedOn: 100, DeleteSource: true})
	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "srcB", SourceDownloader: "srcB", TargetDownloader: "dst", SourceAddedOn: 100, DeleteSource: true})

	// 当前源为 srcA、同一代际：应视为已托管，跳过重复转种。
	if set := p.pendingSourceHashSet(Config{FromDownloader: "srcA"}, []downloader.Torrent{{Hash: h, AddedOn: 100}}); !set[h] {
		t.Fatal("current source downloader with same generation should block duplicate transfer")
	}
	// 当前源为 srcA、新代际：旧代际记录不能再阻塞新任务。
	if set := p.pendingSourceHashSet(Config{FromDownloader: "srcA"}, []downloader.Torrent{{Hash: h, AddedOn: 200}}); set[h] {
		t.Fatal("stale generation must not block the new source task")
	}
	// 当前源为 srcB：不能因为 srcA 的记录而跳过 srcB 的转移。
	if set := p.pendingSourceHashSet(Config{FromDownloader: "srcB"}, []downloader.Torrent{{Hash: h, AddedOn: 100}}); !set[h] {
		t.Fatal("srcB pending entry must be matched for srcB")
	}
	// srcB 的源任务代际变化后同样不应阻塞。
	if set := p.pendingSourceHashSet(Config{FromDownloader: "srcB"}, []downloader.Torrent{{Hash: h, AddedOn: 300}}); set[h] {
		t.Fatal("stale srcB generation must not block the new task")
	}
}
