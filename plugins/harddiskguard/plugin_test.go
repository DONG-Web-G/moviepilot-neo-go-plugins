package main

import (
	"context"
	"testing"
)

func TestParseDirPairs(t *testing.T) {
	ps, err := parseDirPairs("电视剧 | tv | /downloads/seed => /downloads/115\n电影 | movie | /movies/seed => /movies/115")
	if err != nil || len(ps) != 2 || ps[0].MediaType != "tv" || ps[1].UploadRoot != "/movies/115" {
		t.Fatalf("pairs=%+v err=%v", ps, err)
	}
}
func TestMatchPairLongestAndMedia(t *testing.T) {
	ps, _ := parseDirPairs("base | /downloads/seed => /uploads/base\n剧集 | tv | /downloads/seed/tv => /uploads/tv")
	p := matchPair(ps, "/downloads/seed/tv/Show", "tv")
	if p == nil || p.Name != "剧集" || p.MediaType != "tv" {
		t.Fatalf("pair=%+v", p)
	}
}
func TestTagsAllowed(t *testing.T) {
	c := Config{RequiredTags: "keep,pt", ExcludeTags: "skip"}
	if !tagsAllowed(c, []string{"keep", "pt"}) {
		t.Fatal("required tags rejected")
	}
	if tagsAllowed(c, []string{"keep", "pt", "skip"}) {
		t.Fatal("excluded tag accepted")
	}
}
func TestConfigRejectsBadPair(t *testing.T) {
	if _, err := parseConfigMap(map[string]any{"dir_pairs": "relative => /uploads"}); err == nil {
		t.Fatal("relative pair accepted")
	}
}
func TestUISchema(t *testing.T) {
	p := NewPlugin()
	s, err := p.UISchema(context.Background())
	if err != nil || s.Title != "硬盘守卫" || len(s.Tabs) != 3 {
		t.Fatalf("schema=%+v err=%v", s, err)
	}
}
