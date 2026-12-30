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

// TestTaskDelUnusedTagsUsesNativeSyncWithoutFallback 最新宿主直接使用原生 SyncDownloaderChanges 增量桥；
// 拉取失败（含任何错误）只记录错误、不触发全量删除兜底，下一轮继续重试增量接口。
func TestTaskDelUnusedTagsUsesNativeSyncWithoutFallback(t *testing.T) {
	for _, syncErr := range []error{
		errors.New("qB 连接超时"),
		errors.Join(errors.New("bridge"), pluginsdk.ErrUnsupportedCapability),
	} {
		host, p, _ := unusedTagFixture(3)
		cfg := testConfig()
		cfg.Enabled = true
		cfg.EnabledDelTags = true
		p.cfg = cfg
		host.syncErr = syncErr

		p.taskDelUnusedTags(context.Background())
		p.taskDelUnusedTags(context.Background())
		if len(host.syncCalls) != 2 {
			t.Fatalf("每轮失败都应继续尝试原生增量桥，got=%d", len(host.syncCalls))
		}
		if len(host.deleteTags) != 0 {
			t.Fatalf("增量拉取失败不得触发全量删除兜底，got=%+v", host.deleteTags)
		}
	}
}

// TestCleanTorrentTagsForBridge 对齐宿主 sanitizeDownloaderTags：保留逗号与大小写、精确去重，
// 仅剔除空白与 \x00/\r\n 标签，防止清洗后为空导致 append/remove 400。
func TestCleanTorrentTagsForBridge(t *testing.T) {
	in := []string{" SiteA ", "sitea", "  ", "\r\n", "B,C", "x\x00y", "SiteA"}
	got := cleanTorrentTagsForBridge(in)
	want := []string{"SiteA", "sitea", "B,C"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cleanTorrentTagsForBridge got=%q want=%q", got, want)
	}
}

// TestSetTorrentInfoNonQBPreservesRawTagsDirectly 非 qB 直接按原始标签 mode=set 写回，不做拆逗号/小写兼容预清洗。
func TestSetTorrentInfoNonQBPreservesRawTagsDirectly(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(host, testConfig())
	svc := &downloaderService{Name: "TR-实例", Type: "transmission"}
	tv := torrentView{Hash: strings.Repeat("b", 40), Name: "Seed", Tags: []string{"Keep,Comma", "SiteA"}}
	if err := p.setTorrentInfo(context.Background(), host, svc, tv.Hash, &tv,
		[]string{"sitea", "Title,X"}, "", tv.Tags, true, nil); err != nil {
		t.Fatalf("setTorrentInfo: %v", err)
	}
	if len(host.setTags) != 1 {
		t.Fatalf("非 qB 应恰好一次 mode=set，got=%d", len(host.setTags))
	}
	want := []string{"Keep,Comma", "SiteA", "sitea", "Title,X"}
	if host.setTags[0].Mode != pluginsdk.TorrentTagModeSet || !reflect.DeepEqual(host.setTags[0].Tags, want) {
		t.Fatalf("非 qB 标签应原样保留逗号与大小写: %+v", host.setTags[0])
	}
	if host.listDownloadersCalls != 0 {
		t.Fatalf("直接写回不应额外读快照探测: calls=%d", host.listDownloadersCalls)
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
