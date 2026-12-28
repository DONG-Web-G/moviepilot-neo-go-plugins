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
	pluginVersion = "0.2.0"
	jobID         = "HardDiskGuardJob"

	kvStateKey         = "state_v1"
	kvHistoryKey       = "history_v1"
	kvLastRunKey       = "last_run_v1"
	kvLastScheduledKey = "last_scheduled_v1"
	kvConfigBackupKey  = "config_backup_v1"
	kvHandledHistory   = "cleanup_handled_v1"

	historyKeepLimit       = 100
	movedStateKeepLimit    = 200
	handledHistoryLimit    = 1000
	cleanupHistoryMaxPages = 10
	cleanupHistoryPageSize = 50
)

type Config struct {
	Enabled               bool     `json:"enabled"`
	DryRun                bool     `json:"dry_run"`
	NotificationEnabled   bool     `json:"notification_enabled"`
	DashboardWidget       bool     `json:"dashboard_widget"`
	Downloaders           []string `json:"downloaders"`
	DirPairs              string   `json:"dir_pairs"`
	MinSeedHours          int      `json:"min_seed_hours"`
	CheckIntervalMin      int      `json:"check_interval_minutes"`
	RequiredTags          string   `json:"required_tags"`
	ExcludeTags           string   `json:"exclude_tags"`
	RunOnce               bool     `json:"run_once"`
	CleanupHistoryEnabled bool     `json:"cleanup_history_enabled"`
	CleanupDeleteScope    string   `json:"cleanup_delete_scope"`
	DeleteTaskAfterMove   bool     `json:"delete_task_after_move"`
}

type DirPair struct {
	Name       string `json:"name"`
	MediaType  string `json:"media_type"`
	SeedRoot   string `json:"seed_root"`
	UploadRoot string `json:"upload_root"`
}

// ConfigBackup 是迁移自上游的配置保护：Neo 插件配置被清空/重装后可一键恢复。
// 备份只存在插件自己的 KV 命名空间，不会读取或写入宿主其他配置。
type ConfigBackup struct {
	SavedAt    string         `json:"saved_at"`
	RestoredAt string         `json:"restored_at,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
}

var cleanupScopes = []string{"history", "history_media", "history_source_media", "history_source_media_strm"}

func defaultConfig() Config {
	return Config{DryRun: true, MinSeedHours: 72, CheckIntervalMin: 30, CleanupDeleteScope: "history_media"}
}

func (c Config) ToMap() map[string]any {
	d := append([]string(nil), c.Downloaders...)
	if d == nil {
		d = []string{}
	}
	scope := c.CleanupDeleteScope
	if scope == "" {
		scope = "history_media"
	}
	return map[string]any{
		"enabled": c.Enabled, "dry_run": c.DryRun, "notification_enabled": c.NotificationEnabled,
		"dashboard_widget": c.DashboardWidget, "downloaders": d, "dir_pairs": c.DirPairs,
		"min_seed_hours": c.MinSeedHours, "check_interval_minutes": c.CheckIntervalMin,
		"required_tags": c.RequiredTags, "exclude_tags": c.ExcludeTags, "run_once": false,
		"cleanup_history_enabled": c.CleanupHistoryEnabled, "cleanup_delete_scope": scope,
		"delete_task_after_move": c.DeleteTaskAfterMove,
	}
}

// Meaningful 判断配置是否包含用户数据，避免用空配置覆盖已有备份。
func (c Config) Meaningful() bool {
	d := defaultConfig()
	return c.Enabled || c.Downloaders != nil && len(c.Downloaders) > 0 ||
		strings.TrimSpace(c.DirPairs) != "" || strings.TrimSpace(c.RequiredTags) != "" ||
		strings.TrimSpace(c.ExcludeTags) != "" || c.NotificationEnabled || c.CleanupHistoryEnabled ||
		c.DeleteTaskAfterMove || !c.DryRun || c.DashboardWidget ||
		c.MinSeedHours != d.MinSeedHours || c.CheckIntervalMin != d.CheckIntervalMin ||
		c.CleanupDeleteScope != d.CleanupDeleteScope
}

func parseConfigMap(m map[string]any) (Config, error) {
	c := defaultConfig()
	if m == nil {
		return c, nil
	}
	c.Enabled = mapBool(m, "enabled", c.Enabled)
	c.DryRun = mapBool(m, "dry_run", c.DryRun)
	c.NotificationEnabled = mapBool(m, "notification_enabled", c.NotificationEnabled)
	c.DashboardWidget = mapBool(m, "dashboard_widget", c.DashboardWidget)
	c.Downloaders = mapStringSlice(m, "downloaders")
	c.DirPairs = strings.TrimSpace(mapString(m, "dir_pairs", c.DirPairs))
	c.MinSeedHours = mapInt(m, "min_seed_hours", c.MinSeedHours)
	c.CheckIntervalMin = mapInt(m, "check_interval_minutes", c.CheckIntervalMin)
	c.RequiredTags = strings.TrimSpace(mapString(m, "required_tags", c.RequiredTags))
	c.ExcludeTags = strings.TrimSpace(mapString(m, "exclude_tags", c.ExcludeTags))
	c.RunOnce = mapBool(m, "run_once", false)
	c.CleanupHistoryEnabled = mapBool(m, "cleanup_history_enabled", c.CleanupHistoryEnabled)
	c.CleanupDeleteScope = strings.ToLower(strings.TrimSpace(mapString(m, "cleanup_delete_scope", c.CleanupDeleteScope)))
	c.DeleteTaskAfterMove = mapBool(m, "delete_task_after_move", c.DeleteTaskAfterMove)
	if c.MinSeedHours < 1 {
		return c, errors.New("最短保种时间必须不小于 1 小时")
	}
	if c.CheckIntervalMin < 5 {
		return c, errors.New("检查间隔必须不小于 5 分钟")
	}
	if c.CleanupDeleteScope == "" {
		c.CleanupDeleteScope = "history_media"
	}
	if !validCleanupScope(c.CleanupDeleteScope) {
		return c, fmt.Errorf("联动删除范围无效: %s", c.CleanupDeleteScope)
	}
	if _, err := parseDirPairs(c.DirPairs); err != nil {
		return c, err
	}
	return c, nil
}

func validCleanupScope(scope string) bool {
	for _, s := range cleanupScopes {
		if s == scope {
			return true
		}
	}
	return false
}

func parseDirPairs(raw string) ([]DirPair, error) {
	var out []DirPair
	seen := map[string]bool{}
	text := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sep := ""
		for _, candidate := range []string{"=>", "->", "="} {
			if strings.Contains(line, candidate) {
				sep = candidate
				break
			}
		}
		if sep == "" {
			return nil, fmt.Errorf("目录对应格式无效（缺少 =>）: %s", line)
		}
		left, dst, _ := strings.Cut(line, sep)
		left, dst = strings.TrimSpace(left), strings.TrimSpace(dst)
		if dst == "" || !isPortableAbsPath(dst) {
			return nil, fmt.Errorf("上传目录必须是绝对路径: %s", line)
		}
		fields := strings.Split(strings.ReplaceAll(left, "｜", "|"), "|")
		src, name, media := "", "", ""
		var textParts []string
		for _, f := range fields {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			if isPortableAbsPath(f) || strings.HasPrefix(f, "./") {
				src = f
				break
			}
			textParts = append(textParts, f)
		}
		if len(textParts) > 0 {
			first := textParts[0]
			if isEnglishMediaKeyword(first) {
				media = normalizeMediaType(first)
			} else {
				name = first
			}
			for _, seg := range textParts[1:] {
				if media == "" {
					media = normalizeMediaType(seg)
				}
			}
		}
		if src == "" || !isPortableAbsPath(src) {
			return nil, fmt.Errorf("保种目录必须是绝对路径: %s", line)
		}
		if hasDotDotSegment(src) || hasDotDotSegment(dst) {
			return nil, fmt.Errorf("目录对应不能包含 .. 路径穿越: %s", line)
		}
		src, dst = portableCleanPath(src), portableCleanPath(dst)
		if isFilesystemRoot(src) || isFilesystemRoot(dst) {
			return nil, fmt.Errorf("保种目录和上传目录不能是文件系统根目录: %s", line)
		}
		if src == dst {
			return nil, fmt.Errorf("保种目录与上传目录不能相同: %s", line)
		}
		key := strings.ToLower(src) + "|" + media
		if seen[key] {
			return nil, fmt.Errorf("保种目录与媒体类型存在重复映射: %s", line)
		}
		seen[key] = true
		out = append(out, DirPair{Name: name, MediaType: media, SeedRoot: src, UploadRoot: dst})
	}
	return out, nil
}

func isEnglishMediaKeyword(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie", "film", "tv", "series", "show":
		return true
	}
	return false
}

func portableCleanPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

// Neo runs in Linux containers while tests/builds may run on Windows; accept
// both Unix absolute paths and native Windows volume paths in configuration.
func isPortableAbsPath(p string) bool {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/')
}

func isFilesystemRoot(p string) bool {
	p = strings.TrimRight(portableCleanPath(p), "/")
	if p == "" {
		return true
	}
	return len(p) == 2 && p[1] == ':'
}

func normalizeMediaType(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie", "film", "电影":
		return "movie"
	case "tv", "series", "show", "电视剧", "剧集", "动漫", "番剧", "anime":
		return "tv"
	}
	return ""
}

func splitTagValues(v string) []string {
	var out []string
	for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '，' || r == '\n' || r == '\r' }) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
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
	case int:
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
		out := make([]string, 0, len(x))
		for _, s := range x {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, i := range x {
			if s := strings.TrimSpace(fmt.Sprint(i)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, s := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == '\n' || r == '\r' }) {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
