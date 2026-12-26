package webui

import (
	_ "embed"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// StandardCommunityHTML 是社区插件自定义 iframe 面板（沙箱 iframe + mp-plugin-bridge v1）的页面内容。
// 唯一真源为同目录 ui.html；发布时复制为插件包内 ui/index.html 供宿主 assets 路由加载。
//
//go:embed ui.html
var StandardCommunityHTML string

// FieldSpec defines a UI field rendered by the config panel（自定义 iframe 面板使用 Span 做 12 列栅格布局）。
type FieldSpec struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Type        string         `json:"type"` // boolean | text | number | password | textarea | multiselect | cron
	Hint        string         `json:"hint,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Default     any            `json:"default,omitempty"`
	Full        bool           `json:"full,omitempty"`
	Span        int            `json:"span,omitempty"` // 12 列栅格宽度
	Options     []SelectOption `json:"options,omitempty"`
}

// SelectOption represents an option for select fields.
type SelectOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// KPI defines a top summary metric card.
type KPI struct {
	Label string `json:"label"`
	Value any    `json:"value"`
}

// Column defines a history table column.
type Column struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// PanelState is returned by GET /_proxy/state and converted into declarative pluginsdk.UISchema.
type PanelState struct {
	PluginID       string                     `json:"plugin_id"`
	Title          string                     `json:"title"`
	Subtitle       string                     `json:"subtitle"`
	Version        string                     `json:"version"`
	Enabled        bool                       `json:"enabled"`
	Notice         string                     `json:"notice,omitempty"`
	CanRun         bool                       `json:"can_run"`
	RunLabel       string                     `json:"run_label,omitempty"`
	KPIs           []KPI                      `json:"kpis,omitempty"`
	Fields         []FieldSpec                `json:"fields"`
	Config         map[string]any             `json:"config"`
	HistoryColumns []Column                   `json:"history_columns,omitempty"`
	History        []map[string]any           `json:"history,omitempty"`
	ExtraActions   []pluginsdk.UIActionButton `json:"-"`
	ExtraTabs      []pluginsdk.UITab          `json:"-"`
}
