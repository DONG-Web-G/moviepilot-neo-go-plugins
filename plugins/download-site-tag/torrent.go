package main

import (
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// torrentView 是宿主下载器快照中单条种子的插件侧视图。
// 对应上游对 qB dict / TR model 的字段读取（hash/name/size/added_on/tags/labels/category/trackers）。
type torrentView struct {
	Hash     string
	Name     string
	Size     int64
	AddedOn  int64
	Tags     []string
	Category string
	Trackers []string
}

// torrentKey 对应上游 _torrent_key 的 (size, name) 元组。
type torrentKey struct {
	Size int64
	Name string
}

func newTorrentView(row map[string]any) torrentView {
	if row == nil {
		return torrentView{}
	}
	t := torrentView{
		Hash:     strings.TrimSpace(asStringAny(row["hash"])),
		Name:     asStringAny(row["name"]),
		Size:     asInt64(row["size"]),
		AddedOn:  asInt64(row["added_on"]),
		Tags:     asStringSlice(row["tags"]),
		Category: asStringAny(row["category"]),
		Trackers: parseTorrentTrackers(row),
	}
	return t
}

// parseTorrentTrackers 读取种子全部 tracker：
//   - 宿主 v1.0.17（#537）快照/下载上下文提供脱敏 `trackers` 数组（`scheme://host[:port]`；
//     qB/TR/rTorrent 统一投影），这里优先使用该数组（兼容字符串或 {url|announce,tier} 形态）；
//   - 单 `tracker` 字段仅作为旧宿主/缺数组时的兼容回退（scheme://host，无 passkey）；
//   - tier < 0 的伪条目（DHT/PeX/LSD）与空值跳过，与上游 _get_trackers 的 tier >= 0 过滤一致。
func parseTorrentTrackers(row map[string]any) []string {
	out := make([]string, 0, 2)
	seen := map[string]struct{}{}
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if rawList, ok := row["trackers"]; ok && rawList != nil {
		switch list := rawList.(type) {
		case []string:
			for _, item := range list {
				add(item)
			}
		case []any:
			for _, item := range list {
				switch x := item.(type) {
				case string:
					add(x)
				case map[string]any:
					if tierRaw, hasTier := x["tier"]; hasTier && asInt64(tierRaw) < 0 {
						continue
					}
					if u, ok := x["url"].(string); ok && strings.TrimSpace(u) != "" {
						add(u)
						continue
					}
					if a, ok := x["announce"].(string); ok && strings.TrimSpace(a) != "" {
						add(a)
					}
				}
			}
		}
	}
	if len(out) == 0 {
		if single, ok := row["tracker"].(string); ok {
			add(single)
		}
	}
	return out
}

// torrentsFromSnapshot 将宿主快照的原始 torrent 字典转换为插件视图（保序）。
func torrentsFromSnapshot(snapshot pluginsdk.DownloaderSnapshot) []torrentView {
	if len(snapshot.Torrents) == 0 {
		return nil
	}
	out := make([]torrentView, 0, len(snapshot.Torrents))
	for _, row := range snapshot.Torrents {
		out = append(out, newTorrentView(row))
	}
	return out
}

// sortTorrentsByAddedOn 对应上游 _torrents_sort：按添加时间升序稳定排序。
func sortTorrentsByAddedOn(torrents []torrentView) {
	sort.SliceStable(torrents, func(i, j int) bool {
		return torrents[i].AddedOn < torrents[j].AddedOn
	})
}

// torrentKeyOf 对应上游 _torrent_key：size 或 name 为空时返回 nil。
func torrentKeyOf(t torrentView) (torrentKey, bool) {
	if t.Size == 0 || t.Name == "" {
		return torrentKey{}, false
	}
	return torrentKey{Size: t.Size, Name: t.Name}, true
}

func isQBType(downloaderType string) bool {
	return strings.EqualFold(strings.TrimSpace(downloaderType), downloaderTypeQB)
}

// generateSiteTag 对应上游 _generate_site_tag：
// 站点别名仅影响下载器标签（未命中别名保持原名），前缀在别名替换后拼接。
func generateSiteTag(siteName, sitePrefix string, aliases ...map[string]string) string {
	if siteName == "" {
		return ""
	}
	name := siteName
	if len(aliases) > 0 && aliases[0] != nil {
		if alias, ok := aliases[0][siteName]; ok {
			name = alias
		}
	}
	return sitePrefix + name
}

// generateMediaTag 对应上游 _generate_media_tag。
func generateMediaTag(mediaTitle, mediaPrefix string) string {
	if mediaTitle == "" {
		return ""
	}
	if mediaPrefix != "" {
		return mediaPrefix + mediaTitle
	}
	return mediaTitle
}

// normalizeMediaType 将宿主可能输出的中英文媒体类型归一；未知值原样返回（上层按“非电影但非空”处理）。
func normalizeMediaType(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "movie", "movies", "电影":
		return "电影"
	case "tv", "tvshow", "tv_show", "series", "电视剧":
		return "电视剧"
	case "未知", "unknown":
		return "未知"
	case "音乐", "music":
		return "音乐"
	default:
		return s
	}
}

// genreIDsGetCat 对应上游 _genre_ids_get_cat：
//   - 电影 → 电影分类（即使题材含动画）；
//   - 其它非空类型 → 题材与 ANIME_GENREIDS（默认 16）有交集则动漫，否则电视；
//   - 空类型 → 不设置分类。
func genreIDsGetCat(cfg Config, mtype string, genreIDs []int) string {
	t := normalizeMediaType(mtype)
	if t == "电影" {
		return cfg.CategoryMovie
	}
	if t == "" {
		return ""
	}
	for _, gid := range genreIDs {
		if gid == animeGenreID {
			return cfg.CategoryAnime
		}
	}
	return cfg.CategoryTV
}

// containsAnyTag 判断 tags 是否与集合有交集（对应上游 set.intersection）。
func containsAnyTag(set map[string]struct{}, tags []string) bool {
	if len(set) == 0 || len(tags) == 0 {
		return false
	}
	for _, tag := range tags {
		if _, ok := set[tag]; ok {
			return true
		}
	}
	return false
}

func stringSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		out[item] = struct{}{}
	}
	return out
}

// tagsMinus 返回保持 items 原顺序、去除 removed 集合中元素的切片；对应上游 list(set(a) - set(b)) 的语义（顺序确定化）。
func tagsMinus(items []string, removed map[string]struct{}) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, skip := removed[item]; skip {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// appendUnique 合并标签（保留顺序、去重、跳过空串）。
func appendUnique(base []string, extra ...string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]struct{}, len(base)+len(extra))
	add := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, item := range base {
		add(item)
	}
	for _, item := range extra {
		add(item)
	}
	return out
}

// uniqueNonEmpty 去重非空字符串（保持顺序）。
func uniqueNonEmpty(items ...string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// containsString 判断切片是否包含目标（区分大小写，与上游 `in` 列表语义一致）。
func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
