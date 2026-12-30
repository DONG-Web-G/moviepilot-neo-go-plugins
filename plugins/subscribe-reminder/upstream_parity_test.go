package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 与 thsrite V3 v2.0.0 上游对拍后固化的回归用例（mock HostClient，不触外网）。

func TestUpstreamParityParseHourPythonIntSemantics(t *testing.T) {
	cases := []struct {
		in   any
		want int
		ok   bool
	}{
		{"１２", 12, true},
		{"２", 2, true},
		{"٠٥", 5, true},
		{"۰۷", 7, true},
		{"११", 11, true},
		{"١٢_٣", 0, false}, // ١٢_٣ = 123 超出 23 → false
		{"1_0", 10, true},
		{"2_3", 23, true},
		{"+1_0", 10, true},
		{"_9", 0, false},
		{"9_", 0, false},
		{"1__0", 0, false},
		{"9.0", 0, false},
		{"1_٤", 14, true},
		{float64(9), 9, true}, // JSON 数字经宿主解码为 float64，对应 Python int 9
		{true, 0, false},
	}
	for _, tc := range cases {
		got, ok := parseHourValue(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseHourValue(%#v)=(%d,%v), want (%d,%v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestUpstreamParityTVNonContiguousEpisodesFirstLastRange(t *testing.T) {
	// 上游 episode_text 取当天命中集号排序去重后的首尾区间（非连续枚举）：
	// 当天命中 E02 与 E05 时格式化为 E02-E05。
	f := newFakeHost()
	f.episodesFn = func(_ int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		season := *opts.Season
		if opts.EpisodeGroup != "grp-1" {
			t.Errorf("episode_group 未透传: %q", opts.EpisodeGroup)
		}
		return &pluginsdk.TMDBTVEpisodesResponse{
			Season: &season,
			Episodes: []pluginsdk.TMDBEpisodeItem{
				{SeasonNumber: season, EpisodeNumber: 5, AirDate: testDate + "T10:00:00"},
				{SeasonNumber: season, EpisodeNumber: 3, AirDate: "2026-12-30"},
				{SeasonNumber: season, EpisodeNumber: 2, AirDate: testDate},
				{SeasonNumber: season, EpisodeNumber: 2, AirDate: testDate},
			},
		}, nil
	}
	p := NewPlugin()
	sub := &pluginsdk.SubscribeItem{
		Name: "非连续更新", Year: "2026", Type: mediaTypeTV,
		MediaSource: "tmdb", MediaID: "1399", Season: intPtr(1), EpisodeGroup: "grp-1",
		Backdrop: "bd.jpg", Poster: "p.jpg",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil || item == nil {
		t.Fatalf("tvReminder err=%v item=%#v", err, item)
	}
	if item.Episode != "E02-E05" || item.Season != "S01" || item.Image != "bd.jpg" || item.Name != "非连续更新 (2026)" {
		t.Fatalf("提醒项字段与上游不符: %#v", item)
	}
}

func TestUpstreamParitySendBatchesEightPerBatchRandomImageAndNoFalseUndelivered(t *testing.T) {
	f := newFakeHost()
	// 宿主未配置内置通知渠道且分类为默认订阅：保持 INFO 不误报，继续投递后续批次。
	f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册"}
	p := NewPlugin()
	p.randIndex = func(n int) int { return n - 1 } // 取本批最后一张非空图片
	items := make([]reminderItem, 0, 9)
	for i := 0; i < 9; i++ {
		img := ""
		if i == 3 {
			img = "batch1.jpg"
		}
		if i == 8 {
			img = "batch2.jpg"
		}
		items = append(items, reminderItem{Name: "剧", Season: "S01", Episode: "E01", Image: img})
	}
	if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "Subscribe", true); err != nil {
		t.Fatalf("sendBatches err: %v", err)
	}
	attempts := f.sendAttempts()
	if len(attempts) != 2 {
		t.Fatalf("9 项应按 8 条分批投递 2 次，实际 %d", len(attempts))
	}
	if attempts[0].Image != "batch1.jpg" || attempts[1].Image != "batch2.jpg" {
		t.Fatalf("每批应从本批非空图片选图: %q / %q", attempts[0].Image, attempts[1].Image)
	}
	wantPrefix := tvPrefix + "剧 S01E01\n"
	if len(attempts[0].Text) != 8*len(wantPrefix) || attempts[1].Text != wantPrefix {
		t.Fatalf("分批正文拼接格式不符: %q", attempts[1].Text)
	}
	// 固定当前日期检查辅助（确保时区转换与 YYYY-MM-DD 比较路径可用）
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if got := currentDateIn(time.Date(2026, 12, 30, 16, 30, 0, 0, time.UTC), loc); got != "2026-12-31" {
		t.Fatalf("跨时区日期窗口比较错误: %s", got)
	}
}
