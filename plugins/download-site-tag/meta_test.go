package main

import "testing"

func TestParseTorrentMetaApproximatesMoviePilotNameYearType(t *testing.T) {
	cases := []struct {
		name  string
		input string
		title string
		year  string
		mtype string
	}{
		{name: "中文电影资源名", input: "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", title: "小气鬼", year: "2026", mtype: "未知"},
		{name: "英文电影资源名", input: "Dune.2021.2160p.WEB-DL", title: "Dune", year: "2021", mtype: "未知"},
		{name: "中文剧集 SxxExx", input: "三体.2023.S01.2160p", title: "三体", year: "2023", mtype: "电视剧"},
		{name: "英美剧 SxxExx", input: "Example.S01E01.2024.1080p", title: "Example", year: "2024", mtype: "电视剧"},
		{name: "中文+英文混合片名取 cn_name", input: "三体.Three.Body.2023.S01", title: "三体", year: "2023", mtype: "电视剧"},
		{name: "中文带数字片名", input: "流浪地球2.2023.2160p", title: "流浪地球2", year: "2023", mtype: "未知"},
		{name: "英文系列片名", input: "The.Wandering.Earth.II.2023.2160p", title: "The Wandering Earth II", year: "2023", mtype: "未知"},
		{name: "英文带连字符片名", input: "Spider-Man.No.Way.Home.2021.1080p", title: "Spider-Man No Way Home", year: "2021", mtype: "未知"},
		{name: "开头年份作为片名", input: "2001.A.Space.Odyssey.1968.2160p", title: "2001 A Space Odyssey", year: "1968", mtype: "未知"},
		{name: "片名即年份", input: "1917.2019.1080p", title: "1917", year: "2019", mtype: "未知"},
		{name: "字幕组+标题+集数+分辨率", input: "[喵萌奶茶屋][葬送的芙莉莲][01][1080p]", title: "葬送的芙莉莲", year: "", mtype: "电视剧"},
		{name: "字幕组+英文标题+横杠集数", input: "[SubsPlease] One Piece - 1000 (1080p)", title: "One Piece", year: "", mtype: "电视剧"},
		{name: "全括号标题含年份", input: "[Dune.2021.2160p]", title: "Dune", year: "2021", mtype: "未知"},
		{name: "字幕组+片名年份", input: "[字幕组][电影名.2020.1080p]", title: "电影名", year: "2020", mtype: "未知"},
		{name: "去掉视频扩展名", input: "Dune.2021.2160p.WEB-DL.mkv", title: "Dune", year: "2021", mtype: "未知"},
		{name: "仅季标记", input: "Show.S01.1080p.WEB-DL", title: "Show", year: "", mtype: "电视剧"},
		{name: "中文季标记", input: "Show.第1季.2023", title: "Show", year: "2023", mtype: "电视剧"},
		{name: "括号年份", input: "电影名称 (2020)", title: "电影名称", year: "2020", mtype: "未知"},
		{name: "中字标签", input: "Title.2020.1080p.中字", title: "Title", year: "2020", mtype: "未知"},
		{name: "显式 type=tv 标签", input: "Some.Resource.{[type=tv]}", title: "Some Resource", year: "", mtype: "电视剧"},
		{name: "显式 type=movie 标签", input: "Some.Movie.{[type=movie]}", title: "Some Movie", year: "", mtype: "电影"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseTorrentMeta(tc.input)
			if got.Name != tc.title || got.Year != tc.year || got.Type != tc.mtype {
				t.Errorf("parseTorrentMeta(%q) = {Name:%q Year:%q Type:%q}, want {Name:%q Year:%q Type:%q}",
					tc.input, got.Name, got.Year, got.Type, tc.title, tc.year, tc.mtype)
			}
		})
	}
}

func TestParseTorrentMetaEmpty(t *testing.T) {
	if got := parseTorrentMeta(""); got.Name != "" || got.Year != "" {
		t.Errorf("空输入应返回空解析结果: %+v", got)
	}
}

func TestParseTorrentMetaYearMaskedResolutionDimension(t *testing.T) {
	// 1920 是合法年份区间，但 1920x1080 属于分辨率尺寸，不应被当作年份。
	got := parseTorrentMeta("Movie.1920x1080.1080p")
	if got.Year == "1920" {
		t.Errorf("不应把 1920x1080 的 1920 识别为年份: %+v", got)
	}
}
