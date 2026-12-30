package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestConfigDefaultsAndParse(t *testing.T) {
	def := defaultConfig()
	if def.OnlyOnce || def.Cron != "" || len(def.DonorSites) != 0 {
		t.Fatalf("默认配置异常: %+v", def)
	}
	if m := def.ToMap(); m["onlyonce"] != false || m["cron"] != "" {
		t.Fatalf("ToMap 默认值异常: %+v", m)
	}

	cfg, warnings := parseConfigMap(nil)
	if len(warnings) != 0 || !reflect.DeepEqual(cfg, def) {
		t.Fatalf("nil map 应返回默认配置，got=%+v warnings=%v", cfg, warnings)
	}
	cfg, warnings = parseConfigMap(map[string]any{"onlyonce": true, "cron": " 0 3 * * * ", "donor_sites": []any{"HDU"}})
	if len(warnings) != 0 || !cfg.OnlyOnce || cfg.Cron != "0 3 * * *" || !reflect.DeepEqual(cfg.DonorSites, []string{"HDU"}) {
		t.Fatalf("配置解析异常: %+v warnings=%v", cfg, warnings)
	}
	// 非法 cron 在上游只告警、不建任务；parseConfigMap 保留原值并给出 warning。
	cfg, warnings = parseConfigMap(map[string]any{"cron": "61 * * * *"})
	if len(warnings) == 0 || cfg.Cron != "61 * * * *" {
		t.Fatalf("非法 cron 应告警且保留，got=%+v warnings=%v", cfg, warnings)
	}
}

func TestDonorSitesNormalization(t *testing.T) {
	got := normalizeDonorSites([]string{" HDU ", "hdu", "", "  ", "Other", "OTHER", "Third"})
	want := []string{"HDU", "Other", "Third"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeDonorSites = %v, want %v", got, want)
	}
	// 兼容宿主以字符串/逗号分隔的形式。
	got = normalizeDonorSites(parseDonorSites("HDU, hdu ; Other"))
	if !reflect.DeepEqual(got, []string{"HDU", "Other"}) {
		t.Fatalf("字符串 donor_sites 解析异常: %v", got)
	}
	cfg, _ := parseConfigMap(map[string]any{"donor_sites": []any{"HDU", "hdu", 123}})
	if !reflect.DeepEqual(cfg.DonorSites, []string{"HDU", "123"}) {
		t.Fatalf("混合类型 donor_sites 应保留首见顺序并忽略大小写去重: %v", cfg.DonorSites)
	}
}

func TestValidateConfigCron(t *testing.T) {
	if err := validateConfig(defaultConfig()); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	if err := validateConfig(Config{Cron: "0 3 * * *"}); err != nil {
		t.Fatalf("合法 cron 不应报错: %v", err)
	}
	if err := validateConfig(Config{Cron: "*/10 * * * *"}); err != nil {
		t.Fatalf("合法 cron 不应报错: %v", err)
	}
	for _, bad := range []string{"61 * * * *", "* * * *", "0 3 * * * *", "0 3 * * mon-5"} {
		err := validateConfig(Config{Cron: bad})
		if err == nil || !strings.Contains(err.Error(), "Vixie") {
			t.Fatalf("非法 cron %q 应报错，got=%v", bad, err)
		}
	}
}
