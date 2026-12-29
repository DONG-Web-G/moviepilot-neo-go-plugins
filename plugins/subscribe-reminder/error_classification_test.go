package main

import (
	"errors"
	"testing"
)

func TestNoResultErrorTextClassification(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want bool
	}{
		{
			name: "bare v1.0.17 no-metadata-result",
			msg:  "宿主返回错误 (500): 所有元数据来源均未返回结果",
			want: true,
		},
		{
			name: "bare v1.0.17 no-metadata-result with status prefix only",
			msg:  "所有元数据来源均未返回结果",
			want: true,
		},
		{
			name: "empty aggregate map",
			msg:  "所有元数据来源均未返回结果: map[]",
			want: true,
		},
		{
			name: "negative cache hint",
			msg:  "元数据识别命中负缓存：缓存命中：未匹配到对应影视条目（负缓存剩余 1m0s）",
			want: true,
		},
		{
			name: "wrapped bangumi 404 with id containing 500",
			msg:  "宿主返回错误 (500): 所有元数据来源均未返回结果: map[bangumi:Bangumi HTTP 404 (/v0/subjects/500001)]",
			want: true,
		},
		{
			name: "plain bangumi 404 with id containing 500",
			msg:  "Bangumi HTTP 404 (/v0/subjects/500001)",
			want: true,
		},
		{
			name: "wrapped tmdb 404 with id containing 500",
			msg:  "所有元数据来源均未返回结果: map[tmdb:TMDB HTTP 404 (/movie/500001)]",
			want: true,
		},
		{
			name: "wrapped tvdb 404 with id containing 503",
			msg:  "所有元数据来源均未返回结果: map[tvdb:TVDB HTTP 404 (/series/503001/extended)]",
			want: true,
		},
		{
			name: "wrapped douban 404 and missing page",
			msg:  "所有元数据来源均未返回结果: map[douban:豆瓣双通道均失败 (rexxar: 豆瓣请求失败: HTTP 404; web: 豆瓣条目不存在 (页面不存在 (豆瓣)))]",
			want: true,
		},
		{
			name: "wrapped anilist not found text",
			msg:  "所有元数据来源均未返回结果: map[anilist:AniList 未找到指定番剧]",
			want: true,
		},
		{
			name: "wrapped anilist graphql not found",
			msg:  "所有元数据来源均未返回结果: map[anilist:AniList GraphQL 错误: Not Found]",
			want: true,
		},
		{
			name: "wrapped explicit 404 text without status",
			msg:  "所有元数据来源均未返回结果: map[douban:豆瓣条目不存在 (页面不存在)]",
			want: true,
		},
		{
			name: "wrapped provider 500",
			msg:  "所有元数据来源均未返回结果: map[douban:豆瓣请求失败: HTTP 500]",
			want: false,
		},
		{
			name: "connection refused",
			msg:  `所有元数据来源均未返回结果: map[tmdb:Get "https://api.example.invalid/v3/search": dial tcp 203.0.113.10:443: connection refused]`,
			want: false,
		},
		{
			name: "deadline exceeded",
			msg:  "所有元数据来源均未返回结果: map[tmdb:context deadline exceeded]",
			want: false,
		},
		{
			name: "timeout",
			msg:  "所有元数据来源均未返回结果: map[tmdb:Get https://api.example.invalid: i/o timeout]",
			want: false,
		},
		{
			name: "rate limit text",
			msg:  "所有元数据来源均未返回结果: map[douban:豆瓣接口限流 too many requests]",
			want: false,
		},
		{
			name: "wrapped 401",
			msg:  "所有元数据来源均未返回结果: map[anilist:AniList HTTP 401]",
			want: false,
		},
		{
			name: "wrapped 403",
			msg:  "所有元数据来源均未返回结果: map[anilist:AniList HTTP 403]",
			want: false,
		},
		{
			name: "wrapped 429",
			msg:  "所有元数据来源均未返回结果: map[anilist:AniList HTTP 429]",
			want: false,
		},
		{
			name: "wrapped 404 plus 500 mixed",
			msg:  "所有元数据来源均未返回结果: map[bangumi:Bangumi HTTP 404 (/v0/subjects/500001); tmdb:TMDB HTTP 500]",
			want: false,
		},
		{
			name: "wrapped 404 plus connection fault",
			msg:  "所有元数据来源均未返回结果: map[bangumi:Bangumi HTTP 404 (/v0/subjects/500001); douban:dial tcp 203.0.113.10:443: connection refused]",
			want: false,
		},
		{
			name: "provider not configured",
			msg:  "所有元数据来源均未返回结果: map[douban:豆瓣客户端未配置，元数据提供者不可用]",
			want: false,
		},
		{
			name: "unknown wrapped error fails closed",
			msg:  "所有元数据来源均未返回结果: map[foo:unexpected internal error]",
			want: false,
		},
		{
			name: "raw 500 error is not a miss",
			msg:  "metadata internal error",
			want: false,
		},
		{
			name: "provider unavailable text is not a miss",
			msg:  "元数据提供者未配置或暂不可用",
			want: false,
		},
		{
			name: "not found wording with real 500",
			msg:  "豆瓣接口错误: 未找到条目 HTTP 500",
			want: false,
		},
		{
			name: "explicit not found text",
			msg:  "元数据未找到",
			want: true,
		},
		{
			name: "not found wording with connection fault",
			msg:  "未找到对应条目: dial tcp 203.0.113.10:443: connection refused",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isNoResultErrorText(tc.msg); got != tc.want {
				t.Fatalf("isNoResultErrorText(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestIsUnresolvedIdentityErrorPlainMessages(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"no-metadata bare", errors.New("所有元数据来源均未返回结果"), true},
		{"no-metadata wrapped 404", errors.New("所有元数据来源均未返回结果: map[bangumi:Bangumi HTTP 404 (/v0/subjects/500001)]"), true},
		{"no-metadata wrapped provider 500", errors.New("所有元数据来源均未返回结果: map[douban:豆瓣请求失败: HTTP 500]"), false},
		{"no-metadata connection refused", errors.New(`所有元数据来源均未返回结果: map[tmdb:dial tcp 203.0.113.10:443: connection refused]`), false},
		{"no-metadata deadline", errors.New("所有元数据来源均未返回结果: map[tmdb:context deadline exceeded]"), false},
		{"no-metadata unknown wrapped", errors.New("所有元数据来源均未返回结果: map[foo:unexpected]"), false},
		{"unmatched marker", errors.New("缓存命中：未匹配到对应影视条目"), true},
		{"plain generic error", errors.New("metadata gateway unavailable"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isUnresolvedIdentityError(tc.err); got != tc.want {
				t.Fatalf("isUnresolvedIdentityError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
