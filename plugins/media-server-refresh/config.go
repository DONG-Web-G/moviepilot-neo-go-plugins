package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	pluginID      = "MediaServerRefresh"
	pluginName    = "媒体库服务器刷新"
	pluginVersion = "1.0.3"
	pluginBinary  = "mediaserverrefresh"
	pluginIcon    = "icon.png"
	pluginDesc    = "入库后自动刷新 Emby/Jellyfin/Plex 服务器海报墙；移植自 jxxghp/MoviePilot-Plugins 的 MediaServerRefresh v1.2（上游作者 jxxghp），刷新经宿主媒体服网关执行，API Key 留在宿主。"
	pluginAuthor  = "DONG-Web-G"
	authorURL     = "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins"
	minCoreVer    = "1.0.19-0"

	upstreamRepo   = "jxxghp/MoviePilot-Plugins"
	upstreamCommit = "f346efeefb24010af03bd1fd25f3a9eafa7203b6"
	upstreamVer    = "1.3.3"
	upstreamAuthor = "jxxghp"

	logTag = "[MediaServerRefresh] "

	// maxDelaySeconds 是延迟刷新允许的最大秒数；上游对 delay 未设上限，
	// 这里保留 0..86400 的安全区间，避免定时器跨越过长时间且无法观测。
	maxDelaySeconds = 86400
)

// Config 对应上游 get_form() 的配置项：enabled、mediaservers 与 delay。
type Config struct {
	Enabled      bool     `json:"enabled"`
	Delay        float64  `json:"delay"`
	MediaServers []string `json:"mediaservers"`
}

func defaultConfig() Config {
	return Config{Enabled: false, Delay: 0, MediaServers: []string{}}
}

func (c Config) ToMap() map[string]any {
	servers := append([]string{}, c.MediaServers...)
	if servers == nil {
		servers = []string{}
	}
	return map[string]any{
		"enabled":      c.Enabled,
		"delay":        c.Delay,
		"mediaservers": servers,
	}
}

// parseServerNames 解析多选媒体服务器名称（数组或逗号分隔字符串），去空、去重、保序。
func parseServerNames(v any) []string {
	out := []string{}
	seen := map[string]struct{}{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	switch x := v.(type) {
	case nil:
	case []string:
		for _, item := range x {
			add(item)
		}
	case []any:
		for _, item := range x {
			if item == nil {
				continue
			}
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case string:
		for _, part := range strings.Split(x, ",") {
			add(part)
		}
	}
	return out
}

// parseConfig 严格解析配置；上游 init_plugin 接受 enabled/delay/mediaservers 三个键，
// delay 为数字或可转数字的字符串，默认 0 秒；mediaservers 为空表示不刷新任何服务器。
func parseConfig(raw map[string]any) (Config, error) {
	cfg := defaultConfig()
	if raw == nil {
		return cfg, nil
	}
	if v, ok := raw["enabled"]; ok && v != nil {
		b, err := parseBoolStrict(v)
		if err != nil {
			return cfg, fmt.Errorf("启用插件必须为布尔值")
		}
		cfg.Enabled = b
	}
	if v, ok := raw["delay"]; ok && v != nil {
		f, err := parseFloatStrict(v)
		if err != nil {
			return cfg, fmt.Errorf("延迟时间必须为非负数字（秒）")
		}
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			return cfg, fmt.Errorf("延迟时间不能小于 0 秒")
		}
		if f > maxDelaySeconds {
			return cfg, fmt.Errorf("延迟时间不能超过 %d 秒", maxDelaySeconds)
		}
		cfg.Delay = f
	}
	if v, ok := raw["mediaservers"]; ok {
		cfg.MediaServers = parseServerNames(v)
	}
	return cfg, nil
}

func parseBoolStrict(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "on", "yes":
			return true, nil
		case "false", "0", "off", "no", "":
			return false, nil
		}
	case json.Number:
		if f, err := x.Float64(); err == nil {
			switch f {
			case 0:
				return false, nil
			case 1:
				return true, nil
			}
		}
	case float64:
		switch x {
		case 0:
			return false, nil
		case 1:
			return true, nil
		}
	case int:
		switch x {
		case 0:
			return false, nil
		case 1:
			return true, nil
		}
	}
	return false, fmt.Errorf("not a bool")
}

func parseFloatStrict(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case float32:
		return float64(x), nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, err
		}
		return f, nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		return f, nil
	}
	return 0, fmt.Errorf("not a number")
}
