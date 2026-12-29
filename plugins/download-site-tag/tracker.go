package main

import (
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// trackerMapping 是 tracker 映射中的一条规则。
type trackerMapping struct {
	Key   string
	Value string
}

// trackerMappingSet 保留插入顺序，等价于 Python dict 的迭代顺序：
// 重复 key 更新值但保留首次出现的位置；合并时用户规则覆盖默认值，新 key 追加到末尾。
type trackerMappingSet struct {
	items []trackerMapping
	index map[string]int
}

func newTrackerMappingSet() trackerMappingSet {
	return trackerMappingSet{index: map[string]int{}}
}

func (s *trackerMappingSet) set(key, value string) {
	if s.index == nil {
		s.index = map[string]int{}
	}
	if idx, ok := s.index[key]; ok {
		s.items[idx].Value = value
		return
	}
	s.index[key] = len(s.items)
	s.items = append(s.items, trackerMapping{Key: key, Value: value})
}

// parseTrackerMappings 与上游 _parse_tracker_mappings 逐行等价：
//   - strip 后跳过空行与 # 注释行；
//   - 依次尝试分隔符 ->、→、:、：，命中后只切一次；
//   - 无上述分隔符时按空白切分，至少两段取前两段；
//   - key/value 均非空才保留。
func parseTrackerMappings(mappingStr string) trackerMappingSet {
	out := newTrackerMappingSet()
	if mappingStr == "" {
		return out
	}
	separators := []string{"->", "→", ":", "："}
	for _, rawLine := range strings.Split(strings.TrimSpace(mappingStr), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		separator := ""
		for _, sep := range separators {
			if strings.Contains(line, sep) {
				separator = sep
				break
			}
		}
		if separator != "" {
			parts := strings.SplitN(line, separator, 2)
			if len(parts) == 2 {
				key := strings.TrimSpace(parts[0])
				value := strings.TrimSpace(parts[1])
				if key != "" && value != "" {
					out.set(key, value)
				}
			}
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			key := strings.TrimSpace(parts[0])
			value := strings.TrimSpace(parts[1])
			if key != "" && value != "" {
				out.set(key, value)
			}
		}
	}
	return out
}

// mergeTrackerMappings 将用户映射合并到默认映射上（用户覆盖同 key，新 key 追加）。
func mergeTrackerMappings(base, user trackerMappingSet) trackerMappingSet {
	out := newTrackerMappingSet()
	for _, item := range base.items {
		out.set(item.Key, item.Value)
	}
	for _, item := range user.items {
		out.set(item.Key, item.Value)
	}
	return out
}

// resolveTrackerMappings 复刻上游 init_plugin：默认映射永远存在，用户配置非空时合并覆盖。
func resolveTrackerMappings(userStr string) trackerMappingSet {
	mappings := parseTrackerMappings(trackerMappingsDefault)
	if userStr != "" {
		mappings = mergeTrackerMappings(mappings, parseTrackerMappings(userStr))
	}
	return mappings
}

// lookup 按 Python dict 迭代顺序返回首个 `key in tracker` 的映射值（大小写敏感，与上游一致）。
func (s trackerMappingSet) lookup(tracker string) (string, bool) {
	for _, item := range s.items {
		if strings.Contains(tracker, item.Key) {
			return item.Value, true
		}
	}
	return "", false
}

// trackerHost 从 tracker URL 提取规范主机名（小写、去端口、去 path/query/userinfo）。
// 对应上游 StringUtils.get_url_domain(tracker) 的核心效果；无 scheme 时按 host[/path] 处理。
func trackerHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	candidate := s
	if strings.HasPrefix(candidate, "//") {
		candidate = "http:" + candidate
	} else if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	if u, err := url.Parse(candidate); err == nil {
		if host := strings.TrimSpace(u.Hostname()); host != "" {
			return normalizeDomain(host)
		}
	}
	// 兜底：去掉 path/query/userinfo/port，避免异常 URL 让识别整体中断。
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndex(s, "@"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, ":"); idx >= 0 && !strings.Contains(s, "]") {
		s = s[:idx]
	}
	return normalizeDomain(s)
}

// normalizeDomain 归一化站点/映射域名：小写、去空白、去首尾点、若带协议则取 host。
func normalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "//") {
		return trackerHost(s)
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndex(s, "@"); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, ":"); idx >= 0 && !strings.Contains(s, "]") {
		s = s[:idx]
	}
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), "."))
}

// siteCatalog 由宿主 ListSites 构造（包含已启用与停用的全部已配置站点），
// 对应上游 SitesHelper().get_indexers()/get_indexer(domain) 的数据面。
type siteCatalog struct {
	names      []string
	byDomain   map[string]string
	domains    []string
	nameToDom  map[string]string
	configured int
}

func buildSiteCatalog(sites []pluginsdk.SiteSummary) *siteCatalog {
	c := &siteCatalog{
		byDomain:  map[string]string{},
		nameToDom: map[string]string{},
	}
	for _, site := range sites {
		name := strings.TrimSpace(site.Name)
		domain := normalizeDomain(site.Domain)
		if name == "" {
			continue
		}
		c.names = append(c.names, name)
		if _, exists := c.nameToDom[name]; !exists {
			c.nameToDom[name] = domain
		}
		if domain != "" {
			if _, exists := c.byDomain[domain]; !exists {
				c.byDomain[domain] = name
				c.domains = append(c.domains, domain)
			}
		}
		c.configured++
	}
	// 长域名优先，便于把 tracker.xxx.example.com 归一匹配到最具体的站点。
	sort.SliceStable(c.domains, func(i, j int) bool {
		if len(c.domains[i]) != len(c.domains[j]) {
			return len(c.domains[i]) > len(c.domains[j])
		}
		return c.domains[i] < c.domains[j]
	})
	return c
}

// lookupSiteByDomain 先精确匹配规范域名/映射域名，再按标签边界做子域后缀匹配。
// 子域后缀匹配近似上游 get_url_domain 对 tracker 子域名的归一效果（如 tracker.chdbits.xyz → chdbits.xyz）。
func (c *siteCatalog) lookupSiteByDomain(rawDomain string) (string, bool) {
	if c == nil {
		return "", false
	}
	domain := normalizeDomain(rawDomain)
	if domain == "" {
		return "", false
	}
	if name, ok := c.byDomain[domain]; ok {
		return name, true
	}
	for _, siteDomain := range c.domains {
		if strings.HasSuffix(domain, "."+siteDomain) {
			if name, ok := c.byDomain[siteDomain]; ok {
				return name, true
			}
		}
	}
	return "", false
}

// indexerSet 复刻上游：全部站点索引名 + JackettIndexers（均按站点标签前缀配置生成）。
// 仅用于“种子是否已带任意站点标签”的成员判断，使用站点名精确匹配。
func (c *siteCatalog) indexerSet(sitePrefix string) map[string]struct{} {
	out := map[string]struct{}{}
	if c != nil {
		for _, name := range c.names {
			if name == "" {
				continue
			}
			if sitePrefix != "" {
				out[sitePrefix+name] = struct{}{}
			} else {
				out[name] = struct{}{}
			}
		}
	}
	jackett := "JackettIndexers"
	if sitePrefix != "" {
		jackett = sitePrefix + jackett
	}
	out[jackett] = struct{}{}
	return out
}

// customIntersection 复刻上游自定义交集算法（后缀匹配模式）。上游当前主流程改用精确交集，
// 该函数仍保留以保持与上游源码逐项对应（并被测试覆盖）。
func customIntersection(indexers []string, tags []string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, idx := range indexers {
		for _, tag := range tags {
			if idx == tag || strings.HasSuffix(tag, idx) {
				out[idx] = struct{}{}
			}
		}
	}
	return out
}

// pythonJSONString 输出与 Python json.dumps(..., ensure_ascii=False) 等价的字符串字面量（含引号）。
// 仅用于复刻上游 MediaTitleCacheV2 的缓存键格式 `["name", "year", "type"]`（含 ", " 分隔）。
func pythonJSONString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			// 非法 UTF-8 字节：Python 会报错；此处以替换字符输出，保证缓存键不丢失条目。
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		i += size
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				const hex = "0123456789abcdef"
				b.WriteString(`\u00`)
				b.WriteByte(hex[(r>>4)&0xF])
				b.WriteByte(hex[r&0xF])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// mediaTitleCacheKey 生成上游兼容缓存键：json.dumps([name, str(year or ""), str(type or "")], ensure_ascii=False)。
func mediaTitleCacheKey(name, year, metaType string) string {
	return "[" + pythonJSONString(name) + ", " + pythonJSONString(year) + ", " + pythonJSONString(metaType) + "]"
}
