package main

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestParseSiteTagAliasesMatchesUpstream34(t *testing.T) {
	raw := strings.Join([]string{
		"# 注释",
		" 馒头 -> MT ",
		"馒头->最终",
		"无箭头: X",
		" -> 空名",
		"空别名 ->  ",
		"坏 -> a,b",
		"多 -> a -> b",
		"中文: -> 值:1",
		"A -> B #备注",
		"X\t->\tY",
	}, "\r\n")

	got := parseSiteTagAliases(raw)
	want := map[string]string{
		"馒头":  "最终",
		"中文:": "值:1",
		"A":   "B #备注",
		"X":   "Y",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("别名解析不一致:\n got=%#v\nwant=%#v", got, want)
	}
	if got := parseSiteTagAliases("甲 -> A\r乙 -> B"); !reflect.DeepEqual(got, map[string]string{"甲": "A", "乙": "B"}) {
		t.Fatalf("单独 \\r 换行应按 Python splitlines 拆分: %#v", got)
	}
	if got := parseSiteTagAliases(""); len(got) != 0 {
		t.Fatalf("空配置应返回空 map: %#v", got)
	}
}

func TestGenerateSiteTagWithAliases(t *testing.T) {
	aliases := map[string]string{"馒头": "MT"}
	if got := generateSiteTag("馒头", "站-", aliases); got != "站-MT" {
		t.Fatalf("前缀应在别名替换后拼接: %q", got)
	}
	if got := generateSiteTag("馒头", "", aliases); got != "MT" {
		t.Fatalf("空前缀别名: %q", got)
	}
	if got := generateSiteTag("其它站", "站-", aliases); got != "站-其它站" {
		t.Fatalf("未命中别名保持原名: %q", got)
	}
	if got := generateSiteTag("", "站-", aliases); got != "" {
		t.Fatalf("空站点名应为空串: %q", got)
	}

	catalog := buildSiteCatalog(siteSummaries("馒头", "春天"))
	set := catalog.indexerSet("站-", aliases)
	for _, want := range []string{"站-MT", "站-春天", "站-JackettIndexers"} {
		if _, ok := set[want]; !ok {
			t.Errorf("indexerSet 缺少别名标签 %q: %#v", want, set)
		}
	}
	if _, ok := set["站-馒头"]; ok {
		t.Errorf("indexerSet 不应再包含未别名的原站点标签: %#v", set)
	}
}

func TestHistoryScanSiteAliasMigrationAndThirdPartyProtection(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("馒头")
	host.histories["abc"] = historyItem("馒头", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"馒头", "站-馒头", "刷流-馒头"}, "", "")),
	}
	cfg := testConfig()
	cfg.SitePrefix = "站-"
	cfg.SiteTagAliases = "馒头 -> MT"
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应执行 remove + append 两次请求，got %d: %+v", len(reqs), reqs)
	}
	wantRemove := []string{"站-馒头", "馒头"}
	sort.Strings(wantRemove)
	if reqs[0].Mode != pluginsdk.TorrentTagModeRemove || !reflect.DeepEqual(reqs[0].Tags, wantRemove) {
		t.Errorf("应移除裸站点与当前前缀原站点旧标签: got=%v want=%v", reqs[0].Tags, wantRemove)
	}
	if reqs[1].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[1].Tags, []string{"站-MT"}) {
		t.Errorf("应追加带前缀别名标签: %+v", reqs[1])
	}
}

func TestHistoryScanAliasAlreadyOnTorrentSkipsSiteWrite(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("馒头")
	host.histories["abc"] = historyItem("馒头", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站-MT"}, "", "")),
	}
	cfg := testConfig()
	cfg.SitePrefix = "站-"
	cfg.SiteTagAliases = "馒头 -> MT"
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("种子已有别名站点标签时不应再修改: %+v", reqs)
	}
}

func TestHistoryScanDisabledSiteTagDoesNotCleanOldSiteTags(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("馒头")
	host.histories["abc"] = historyItem("馒头", "电影", "电影A", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"馒头"}, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.SiteTagAliases = "馒头 -> MT"
	cfg.EnabledMediaTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	// 上游 3.4.0：enabled_tag=false 时不清理站点旧标签；剧名标签仍写入。
	if len(reqs) != 1 || reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"电影A"}) {
		t.Fatalf("enabled_tag=false 不应移除站点旧标签，只追加剧名标签: %+v", reqs)
	}
}

func TestEventDownloadAddedUsesSiteTagAlias(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.SitePrefix = "站-"
	cfg.SiteTagAliases = "馒头 -> MT"
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "馒头",
		"title":         "剧名X",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"站-MT", "剧名X"}) {
		t.Fatalf("事件即时站点标签应使用别名+前缀: %+v", reqs)
	}
}

func TestConfigSiteTagAliasesPersistAndMap(t *testing.T) {
	base := defaultConfig()
	cfg, _ := applyConfigMap(base, map[string]any{"site_tag_aliases": "馒头 -> MT\n春天 -> CT"})
	if cfg.SiteTagAliases != "馒头 -> MT\n春天 -> CT" {
		t.Fatalf("applyConfigMap 未读取 site_tag_aliases: %+v", cfg)
	}
	m := configToMap(cfg)
	if m["site_tag_aliases"] != cfg.SiteTagAliases {
		t.Fatalf("configToMap 未输出 site_tag_aliases: %#v", m)
	}
	// 显式 null 与上游 config.get 为 None 一致，按空字符串处理。
	nullCfg, _ := applyConfigMap(cfg, map[string]any{"site_tag_aliases": nil})
	if nullCfg.SiteTagAliases != "" {
		t.Fatalf("site_tag_aliases=null 应为空串: %q", nullCfg.SiteTagAliases)
	}
	// 收敛比较快照包含 site_tag_aliases，变更别名不会被误判为纯配置收敛 no-op。
	s1 := onlyOnceComparableConfig(cfg)
	b, _ := json.Marshal(s1)
	if !strings.Contains(string(b), "site_tag_aliases") {
		t.Fatalf("收敛比较快照缺少 site_tag_aliases: %s", b)
	}
}
