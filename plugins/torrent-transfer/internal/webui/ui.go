package webui

import "github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"

// FieldSpec defines a UI field rendered by the plugin config form.
type FieldSpec struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Type        string         `json:"type"` // boolean | text | number | password | textarea | select
	Hint        string         `json:"hint,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Default     any            `json:"default,omitempty"`
	Full        bool           `json:"full,omitempty"`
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
