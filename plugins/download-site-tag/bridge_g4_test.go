package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestDelUnusedTagsPreFiltersHostRejectedTags 验证宿主 DeleteDownloaderTags 整批拒绝规则
// （含逗号、>128 rune、控制字符）被插件预过滤，不会连坐同一批（≤500）中的合法未使用标签。
func TestDelUnusedTagsPreFiltersHostRejectedTags(t *testing.T) {
	host, p, svc := unusedTagFixture(3)
	tooLong := strings.Repeat("长", 130)
	host.tagLists["qb"] = append(host.tagLists["qb"],
		"bad,comma",
		tooLong,
		"has\x07bell",
		"valid-extra",
	)
	p.delUnusedTags(context.Background(), host, svc)

	if len(host.deleteTags) != 1 {
		t.Fatalf("合法标签应合并为 1 批删除，实际 calls=%d", len(host.deleteTags))
	}
	got := host.deleteTags[0].Tags
	want := []string{"unused-tag-0", "unused-tag-1", "unused-tag-2", "valid-extra"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("删除批次标签不符: got=%q want=%q", got, want)
	}
	for _, req := range host.deleteTags {
		for _, tag := range req.Tags {
			if tag == "" || strings.Contains(tag, ",") || utf8.RuneCountInString(tag) > maxDownloaderDeleteTagRunes ||
				strings.IndexFunc(tag, unicode.IsControl) >= 0 {
				t.Fatalf("批次中仍混入宿主会 400 拒绝的标签: %q", tag)
			}
		}
	}
	if !host.deleteTags[0].UnusedOnly || host.deleteTags[0].Downloader != "qb" {
		t.Fatalf("DeleteDownloaderTags 参数应保持 Downloader=qb 且 UnusedOnly=true: %+v", host.deleteTags[0])
	}
}

// TestDelUnusedTagsOnlyInvalidTagsSkipsRequest 当全部标签均会被宿主拒绝时不发送空请求。
func TestDelUnusedTagsOnlyInvalidTagsSkipsRequest(t *testing.T) {
	host, p, svc := unusedTagFixture(0)
	host.tagLists["qb"] = []string{"a,b", strings.Repeat("x", 129)}
	p.delUnusedTags(context.Background(), host, svc)
	if len(host.deleteTags) != 0 {
		t.Fatalf("全部标签非法时不应调用 DeleteDownloaderTags: %+v", host.deleteTags)
	}
}

// TestTaskDelUnusedTagsFallsBackWhenSyncUnsupported 旧宿主/未装配增量桥返回 ErrUnsupportedCapability（含 501 包装）时，
// 降级为全量核对未使用标签且后续不再重复请求失败的增量接口。
func TestTaskDelUnusedTagsFallsBackWhenSyncUnsupported(t *testing.T) {
	host, p, _ := unusedTagFixture(3)
	cfg := testConfig()
	cfg.Enabled = true
	cfg.EnabledDelTags = true
	p.cfg = cfg

	// 场景 1：真正的 errors.Is 包装
	host.syncErr = errors.Join(errors.New("bridge"), pluginsdk.ErrUnsupportedCapability)
	p.taskDelUnusedTags(context.Background())
	if !p.delFallback["qb"] {
		t.Fatal("ErrUnsupportedCapability 应记录 delFallback 标记")
	}
	if len(host.deleteTags) == 0 {
		t.Fatal("不支持增量游标时应降级执行全量未使用标签清理")
	}
	if len(host.syncCalls) != 1 {
		t.Fatalf("首次失败仅应调用一次增量桥，got=%d", len(host.syncCalls))
	}

	// 场景 2：后续轮次直接走全量核对，不再调用增量接口
	p.taskDelUnusedTags(context.Background())
	if len(host.syncCalls) != 1 {
		t.Fatalf("进入降级模式后不应再调用 SyncDownloaderChanges，got=%d", len(host.syncCalls))
	}
}

// TestTaskDelUnusedTagsNonUnsupportedErrorKeepsRetry 普通错误不进入降级模式（保持上游异常记录语义）。
func TestTaskDelUnusedTagsNonUnsupportedErrorKeepsRetry(t *testing.T) {
	host, p, _ := unusedTagFixture(3)
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p.cfg = cfg
	host.syncErr = errors.New("qB 连接超时")

	p.taskDelUnusedTags(context.Background())
	if p.delFallback["qb"] {
		t.Fatal("普通网络错误不应标记为永久不支持增量桥")
	}
	if len(host.deleteTags) != 0 {
		t.Fatal("普通增量拉取失败时不应误触发全量删除")
	}
}

// TestCleanTorrentTagsForBridge 与宿主 sanitizeDownloaderTags 对齐，防止清洗后为空导致 append/remove 400。
func TestCleanTorrentTagsForBridge(t *testing.T) {
	in := []string{" SiteA ", "sitea", "  ", "\r\n", "B,C", "x\x00y"}
	got := cleanTorrentTagsForBridge(in)
	want := []string{"SiteA", "B", "C"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cleanTorrentTagsForBridge got=%q want=%q", got, want)
	}
}

func TestSetTorrentInfoSanitizesTagsAndUsesDownloaderName(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(host, testConfig())
	svc := &downloaderService{Name: "QB-实例A", Type: "qbittorrent"}
	tv := torrentView{Hash: strings.Repeat("a", 40), Name: "Seed", Tags: []string{"Keep"}}

	if err := p.setTorrentInfo(context.Background(), host, svc, tv.Hash, &tv,
		[]string{"SiteA", " ", "\r\n"}, "", nil, false, []string{"Old", "\n"}); err != nil {
		t.Fatalf("setTorrentInfo: %v", err)
	}
	for _, req := range host.setTags {
		if req.Downloader != "QB-实例A" {
			t.Fatalf("Downloader 必须传下载器 Name（宿主按 MultiManager.Get(Name) 匹配）: %q", req.Downloader)
		}
		for _, tag := range req.Tags {
			if strings.TrimSpace(tag) == "" || strings.ContainsAny(tag, "\r\n") {
				t.Fatalf("发送了未清洗的标签: %q", tag)
			}
		}
	}
}
