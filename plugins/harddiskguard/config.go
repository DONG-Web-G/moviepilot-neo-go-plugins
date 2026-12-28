package main

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
)

const (
	pluginID      = "HardDiskGuard"
	pluginVersion = "0.1.0"
	kvStateKey    = "state_v1"
	kvHistoryKey  = "history_v1"
	kvLastRunKey  = "last_run_v1"
	jobID         = "HardDiskGuardJob"
)

type Config struct {
	Enabled             bool     `json:"enabled"`
	DryRun              bool     `json:"dry_run"`
	NotificationEnabled bool     `json:"notification_enabled"`
	Downloaders         []string `json:"downloaders"`
	DirPairs            string   `json:"dir_pairs"`
	MinSeedHours        int      `json:"min_seed_hours"`
	CheckIntervalMin    int      `json:"check_interval_minutes"`
	RequiredTags        string   `json:"required_tags"`
	ExcludeTags         string   `json:"exclude_tags"`
	RunOnce             bool     `json:"run_once"`
}

type DirPair struct {
	Name       string `json:"name"`
	MediaType  string `json:"media_type"`
	SeedRoot   string `json:"seed_root"`
	UploadRoot string `json:"upload_root"`
}

func defaultConfig() Config {
	return Config{DryRun: true, MinSeedHours: 72, CheckIntervalMin: 30}
}

func (c Config) ToMap() map[string]any {
	d := append([]string(nil), c.Downloaders...)
	if d == nil {
		d = []string{}
	}
	return map[string]any{
		"enabled": c.Enabled, "dry_run": c.DryRun, "notification_enabled": c.NotificationEnabled,
		"downloaders": d, "dir_pairs": c.DirPairs, "min_seed_hours": c.MinSeedHours,
		"check_interval_minutes": c.CheckIntervalMin, "required_tags": c.RequiredTags,
		"exclude_tags": c.ExcludeTags, "run_once": c.RunOnce,
	}
}

func parseConfigMap(m map[string]any) (Config, error) {
	c := defaultConfig()
	if m == nil {
		return c, nil
	}
	c.Enabled = mapBool(m, "enabled", c.Enabled)
	c.DryRun = mapBool(m, "dry_run", c.DryRun)
	c.NotificationEnabled = mapBool(m, "notification_enabled", c.NotificationEnabled)
	c.Downloaders = mapStringSlice(m, "downloaders")
	c.DirPairs = strings.TrimSpace(mapString(m, "dir_pairs", c.DirPairs))
	c.MinSeedHours = mapInt(m, "min_seed_hours", c.MinSeedHours)
	c.CheckIntervalMin = mapInt(m, "check_interval_minutes", c.CheckIntervalMin)
	c.RequiredTags = strings.TrimSpace(mapString(m, "required_tags", c.RequiredTags))
	c.ExcludeTags = strings.TrimSpace(mapString(m, "exclude_tags", c.ExcludeTags))
	c.RunOnce = mapBool(m, "run_once", false)
	if c.MinSeedHours < 1 {
		return c, errors.New("最短保种时间必须不小于 1 小时")
	}
	if c.CheckIntervalMin < 5 {
		return c, errors.New("检查间隔必须不小于 5 分钟")
	}
	if _, err := parseDirPairs(c.DirPairs); err != nil {
		return c, err
	}
	return c, nil
}

func parseDirPairs(raw string) ([]DirPair, error) {
	var out []DirPair
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "=>", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("目录对应格式无效: %s", line)
		}
		left, dst := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if dst == "" || !isPortableAbsPath(dst) {
			return nil, fmt.Errorf("上传目录必须是绝对路径: %s", line)
		}
		fields := strings.Split(left, "|")
		name, media, src := "", "", ""
		if len(fields) >= 3 {
			name, media, src = strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
		} else if len(fields) == 2 {
			name, src = strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		} else {
			src = strings.TrimSpace(left)
		}
		if src == "" || !isPortableAbsPath(src) {
			return nil, fmt.Errorf("保种目录必须是绝对路径: %s", line)
		}
		media = normalizeMediaType(media)
		out = append(out, DirPair{Name: name, MediaType: media, SeedRoot: portableCleanPath(src), UploadRoot: portableCleanPath(dst)})
	}
	return out, nil
}

func portableCleanPath(p string) string {
	return path.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
}

// Neo runs in Linux containers while tests/builds may run on Windows; accept
// both Unix absolute paths and native Windows volume paths in configuration.
func isPortableAbsPath(p string) bool {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/')
}

func normalizeMediaType(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie", "电影":
		return "movie"
	case "tv", "电视剧", "剧集":
		return "tv"
	}
	return ""
}

func mapString(m map[string]any, k, d string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return d
}
func mapBool(m map[string]any, k string, d bool) bool {
	v, ok := m[k]
	if !ok || v == nil {
		return d
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(x))
		return b
	case float64:
		return x != 0
	}
	return d
}
func mapInt(m map[string]any, k string, d int) int {
	v, ok := m[k]
	if !ok || v == nil {
		return d
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, e := strconv.Atoi(strings.TrimSpace(x))
		if e == nil {
			return n
		}
	}
	return d
}
func mapStringSlice(m map[string]any, k string) []string {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, i := range x {
			out = append(out, fmt.Sprint(i))
		}
		return out
	case string:
		var out []string
		for _, s := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == '\n' }) {
			if strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}
