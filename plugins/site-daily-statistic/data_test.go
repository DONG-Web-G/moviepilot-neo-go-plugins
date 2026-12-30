package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestBuildTotalsAndRows(t *testing.T) {
	today := map[string]SiteData{
		"A": {
			Upload: 3 * gib, Download: 2 * gib, Seeding: 10, SeedingSize: 100 * gib,
			Ratio: 0.85, Bonus: 1234.56, UpdatedAt: "2026-12-30",
		},
		"B": {
			Upload: 1 * gib, Download: 1 * gib, Seeding: 5, SeedingSize: 50 * gib,
			Username: "bob", UserLevel: "Power User", Ratio: 0, Bonus: 0, UpdatedAt: "2026-12-29",
		},
	}
	totals := buildTotals(today)
	if totals.Upload != 4*gib || totals.Download != 3*gib || totals.Seeding != 15 || totals.SeedingSize != 150*gib {
		t.Fatalf("totals raw mismatch: %+v", totals)
	}
	if totals.UploadText != "4.0G" || totals.DownloadText != "3.0G" ||
		totals.SeedingText != "15" || totals.SeedingSizeText != "150.0G" {
		t.Fatalf("totals text mismatch: %+v", totals)
	}

	rows := buildSiteRows(today)
	if len(rows) != 2 || rows[0].Name != "A" || rows[1].Name != "B" {
		t.Fatalf("rows order mismatch: %+v", rows)
	}
	if rows[0].Username != "未知" || rows[0].UserLevel != "未知" ||
		rows[0].RatioText != "0.85" || rows[0].BonusText != "1,234.6" ||
		rows[0].UploadText != "3.0G" || rows[0].DownloadText != "2.0G" ||
		rows[0].SeedingText != "10" || rows[0].SeedingSizeText != "100.0G" {
		t.Fatalf("row A mismatch: %+v", rows[0])
	}
	if rows[1].Username != "bob" || rows[1].UserLevel != "Power User" || rows[1].RatioText != "0" ||
		rows[1].BonusText != "0.0" || rows[1].UploadText != "1.0G" {
		t.Fatalf("row B mismatch: %+v", rows[1])
	}
}

func TestBuildPieIncrementAndClamp(t *testing.T) {
	today := map[string]SiteData{
		"A": {Upload: 3 * gib, Download: 2 * gib},
		"B": {Upload: 1 * gib, Download: 1 * gib},
	}
	yesterday := map[string]SiteData{
		"A": {Upload: 1 * gib, Download: 1 * gib},
	}
	up := buildPie("2026-12-30", today, yesterday, "upload")
	if !reflect.DeepEqual(up.Labels, []string{"A", "B"}) {
		t.Fatalf("upload labels=%v", up.Labels)
	}
	if !reflect.DeepEqual(up.Series, []float64{2, 1}) {
		t.Fatalf("upload series=%v", up.Series)
	}
	if up.Title != "今日上传（2026-12-30）共 3.0 GB" {
		t.Fatalf("upload title=%q", up.Title)
	}
	down := buildPie("2026-12-30", today, yesterday, "download")
	if !reflect.DeepEqual(down.Labels, []string{"A", "B"}) {
		t.Fatalf("download labels=%v", down.Labels)
	}
	if !reflect.DeepEqual(down.Series, []float64{1, 1}) {
		t.Fatalf("download series=%v", down.Series)
	}
	if down.Title != "今日下载（2026-12-30）共 2.0 GB" {
		t.Fatalf("download title=%q", down.Title)
	}

	// 首日无昨日数据：直接展示今日累计；负增量归零且不进入图表。
	first := buildPie("2026-12-30", today, map[string]SiteData{}, "upload")
	if !reflect.DeepEqual(first.Series, []float64{3, 1}) {
		t.Fatalf("first-day series=%v", first.Series)
	}
	clamped := buildPie("2026-12-30", map[string]SiteData{
		"A": {Upload: 1 * gib},
		"B": {Upload: 2 * gib},
		"C": {Upload: 2 * gib},
	}, map[string]SiteData{
		"A": {Upload: 2 * gib},
		"C": {Upload: 1 * gib},
	}, "upload")
	if !reflect.DeepEqual(clamped.Labels, []string{"B", "C"}) {
		t.Fatalf("clamped labels=%v", clamped.Labels)
	}
	if !reflect.DeepEqual(clamped.Series, []float64{2, 1}) {
		t.Fatalf("clamped series=%v", clamped.Series)
	}
	empty := buildPie("", nil, nil, "upload")
	if empty.Title != "今日上传（）共 0 GB" || len(empty.Labels) != 0 {
		t.Fatalf("empty pie mismatch: %+v", empty)
	}
}

func TestBuildRefreshDigestAllMode(t *testing.T) {
	cfg := defaultConfig()
	cfg.StatisticType = "all"
	sites := map[string]SiteData{
		"A": {Upload: 3 * gib, Download: 2 * gib, UpdatedAt: "2026-12-30"},
		"B": {Upload: 1 * gib, Download: 1 * gib, UpdatedAt: "2026-12-30"},
		"C": {Upload: 0, Download: 0, UpdatedAt: "2026-12-30"},
	}
	title, text, ok := buildRefreshDigest(cfg, "2026-12-30", sites, nil)
	if !ok || title != "站点数据统计" {
		t.Fatalf("digest ok=%v title=%q", ok, title)
	}
	want := "【汇总】\n" +
		"总上传：4.0G\n" +
		"总下载：3.0G\n" +
		"————————————\n" +
		"【A】\n" +
		"上传量：3.0G\n" +
		"下载量：2.0G\n" +
		"————————————\n" +
		"【B】\n" +
		"上传量：1.0G\n" +
		"下载量：1.0G\n" +
		"————————————"
	if text != want {
		t.Fatalf("digest text mismatch\n got:\n%s\nwant:\n%s", text, want)
	}
}

func TestBuildRefreshDigestAddModeAndStaleDate(t *testing.T) {
	cfg := defaultConfig()
	cfg.StatisticType = "add"
	sites := map[string]SiteData{
		"A": {Upload: 3 * gib, Download: 2 * gib, UpdatedAt: "2026-12-29"},
		"B": {Upload: 1 * gib, Download: 1 * gib, UpdatedAt: "2026-12-30"},
	}
	baseline := map[string]SiteData{
		"A": {Upload: 1 * gib, Download: 1 * gib},
	}
	_, text, ok := buildRefreshDigest(cfg, "2026-12-30", sites, baseline)
	if !ok {
		t.Fatal("digest should be sent")
	}
	if !strings.Contains(text, "总上传：3.0G") || !strings.Contains(text, "总下载：2.0G") {
		t.Fatalf("add-mode summary mismatch:\n%s", text)
	}
	if !strings.Contains(text, "【A】（2026-12-29）\n上传量：2.0G\n下载量：1.0G") {
		t.Fatalf("stale date / adjusted A mismatch:\n%s", text)
	}
	if !strings.Contains(text, "【B】\n上传量：1.0G\n下载量：1.0G") {
		t.Fatalf("B message mismatch:\n%s", text)
	}
	// A 调整后 2G，应排在 B 的 1G 之前。
	if strings.Index(text, "【A】") > strings.Index(text, "【B】") {
		t.Fatalf("digest order mismatch:\n%s", text)
	}
}

func TestBuildRefreshDigestSkipsEmpty(t *testing.T) {
	cfg := defaultConfig()
	if _, _, ok := buildRefreshDigest(cfg, "2026-12-30", map[string]SiteData{
		"A": {Upload: 0, Download: 0},
	}, nil); ok {
		t.Fatal("empty digest must not be sent")
	}
	if _, _, ok := buildRefreshDigest(cfg, "2026-12-30", map[string]SiteData{}, nil); ok {
		t.Fatal("no sites digest must not be sent")
	}
}
