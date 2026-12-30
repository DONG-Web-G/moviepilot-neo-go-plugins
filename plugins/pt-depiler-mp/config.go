package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// Config 是 PT 站点保号状态插件的强类型配置（与上游 get_form 的三个字段一一对应）。
// 上游没有 enabled/dashboard 开关：插件始终启用，仪表盘始终注册。
type Config struct {
	OnlyOnce   bool     `json:"onlyonce"`
	Cron       string   `json:"cron"`
	DonorSites []string `json:"donor_sites"`
}

func defaultConfig() Config {
	return Config{
		OnlyOnce:   false,
		Cron:       "",
		DonorSites: []string{},
	}
}

// ToMap 输出可持久化的配置映射（仅包含上游三个配置项）。
func (c Config) ToMap() map[string]any {
	sites := make([]string, len(c.DonorSites))
	copy(sites, c.DonorSites)
	return map[string]any{
		"onlyonce":    c.OnlyOnce,
		"cron":        c.Cron,
		"donor_sites": sites,
	}
}

// normalizeDonorSites 对应上游 init_plugin 的处理：去首尾空白、丢弃空值、
// 忽略大小写去重并保留首次出现的原始写法/顺序。
func normalizeDonorSites(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}

// parseConfigMap 宽松解析宿主保存的配置：非法值回退默认值并返回告警，
// 保证插件配置热更新/首次启动始终可用。
func parseConfigMap(m map[string]any) (Config, []string) {
	cfg := defaultConfig()
	if m == nil {
		return cfg, nil
	}
	var warnings []string
	cfg.OnlyOnce = mapBool(m, "onlyonce", cfg.OnlyOnce)
	cfg.Cron = strings.TrimSpace(mapString(m, "cron", cfg.Cron))
	if cfg.Cron != "" && pluginsdk.ValidateCronExpr(cfg.Cron) != nil {
		// 与上游一致：保留配置值但只记告警；cronJobs/RuntimeStatus 会跳过非法表达式，
		// 不会把宿主无法解析的表达式提交给宿主动态调度。
		warnings = append(warnings, "保号数据重算周期不是合法的 5 段 Vixie Cron 表达式，将不会创建定时任务")
	}
	cfg.DonorSites = parseDonorSites(m["donor_sites"])
	cfg.DonorSites = normalizeDonorSites(cfg.DonorSites)
	return cfg, warnings
}

func parseDonorSites(v any) []string {
	switch raw := v.(type) {
	case nil:
		return []string{}
	case []string:
		return append([]string(nil), raw...)
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if item == nil {
				continue
			}
			out = append(out, anyToString(item))
		}
		return out
	case string:
		// 兼容宿主以逗号/换行分隔的字符串形态保存。
		fields := strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r' || r == ';'
		})
		return fields
	default:
		return []string{}
	}
}

// validateConfig 严格校验 /config 提交的配置。
func validateConfig(cfg Config) error {
	if cfg.Cron != "" && pluginsdk.ValidateCronExpr(cfg.Cron) != nil {
		return fmt.Errorf("保号数据重算周期需要合法的 5 段 Vixie Cron 表达式（分 时 日 月 周，支持 *、列表、范围、步长及 jan..dec/sun..sat 缩写；留空可关闭定时任务）")
	}
	for _, name := range cfg.DonorSites {
		if len([]rune(name)) > 200 {
			return fmt.Errorf("黄星/捐赠者站点名称过长")
		}
	}
	return nil
}

func anyToString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case json.Number:
		return s.String()
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	default:
		return fmt.Sprint(v)
	}
}

func mapString(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	return anyToString(v)
}

func mapBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	case float64:
		return b != 0
	case int:
		return b != 0
	case int64:
		return b != 0
	case json.Number:
		if f, err := b.Float64(); err == nil {
			return f != 0
		}
	}
	return def
}
