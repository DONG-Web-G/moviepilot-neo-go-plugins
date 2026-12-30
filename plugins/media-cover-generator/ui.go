package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func uif(v float64) *float64 { return &v }

func opt(label, value string) pluginsdk.UIOption {
	return pluginsdk.UIOption{Label: label, Value: value}
}

func chooseOptions(pairs ...string) []pluginsdk.UIOption {
	out := make([]pluginsdk.UIOption, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, opt(pairs[i], pairs[i+1]))
	}
	return out
}

// UISchema 返回声明式回退界面；manifest 为 hybrid iframe 时宿主优先加载 ui/index.html。
// 回退界面覆盖全部可见配置字段与历史列表，但不具备 iframe 中的实时样例/预览/条件布局。
func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	serverOptions := []pluginsdk.UIOption{}
	libraryOptions := []pluginsdk.UIOption{}
	if api := p.hostAPI(); api != nil && p.supportsMediaBridge() {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if servers, err := api.ListMediaServers(sctx); err == nil {
			for _, s := range servers {
				t := strings.ToLower(strings.TrimSpace(s.Type))
				if !s.Enabled || (t != "emby" && t != "jellyfin") {
					continue
				}
				serverOptions = append(serverOptions, opt(s.Name, s.ID))
				if libs, err := api.ListMediaServerLibraries(sctx, s.ID); err == nil {
					for _, lib := range libs {
						pair, _ := json.Marshal([]string{s.ID, lib.ID})
						libraryOptions = append(libraryOptions, opt(s.Name+"："+lib.Name, string(pair)))
					}
				}
			}
		} else {
			pluginsdk.LogWarn(logTag+"声明式 UI 读取媒体服务器失败", map[string]any{"error": err.Error()})
		}
	}
	return p.buildUISchema(serverOptions, libraryOptions), nil
}

func (p *Plugin) buildUISchema(serverOptions, libraryOptions []pluginsdk.UIOption) *pluginsdk.UISchema {
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "为媒体库生成静态/动态封面并上传（iframe 页面提供完整样式预览与历史管理）",
		RenderMode:    pluginsdk.RenderModeHybrid,
		HeaderActions: []pluginsdk.UIActionButton{
			{
				ID: "generate", Label: "立即生成", Variant: "primary",
				Action: "/generate", Method: "POST", RefreshAfter: true,
			},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID: "config", Label: "配置",
				Sections: []pluginsdk.UISection{
					{
						ID: "settings", Title: "封面生成设置", Kind: pluginsdk.SectionKindForm,
						DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST",
						Fields: configFormFields(serverOptions, libraryOptions),
					},
				},
			},
			{
				ID: "history", Label: "数据统计",
				Sections: []pluginsdk.UISection{
					{
						ID: "history", Title: "历史封面", Kind: pluginsdk.SectionKindDataTable,
						DataAction: "/history", DataPath: "items",
						EmptyText: "暂无历史封面。开启“保留最近生成封面”后，新成品会保存在这里。",
						Columns: []pluginsdk.UITableColumn{
							{Key: "name", Label: "媒体库"},
							{Key: "server_name", Label: "媒体服务器"},
							{Key: "status", Label: "结果", Type: "badge"},
							{Key: "style", Label: "样式"},
							{Key: "resolution", Label: "分辨率"},
							{Key: "format", Label: "格式"},
							{Key: "bytes", Label: "大小", Type: "bytes"},
							{Key: "created_at", Label: "生成时间", Type: "datetime"},
						},
					},
				},
			},
		},
	}
}

func configFormFields(serverOptions, libraryOptions []pluginsdk.UIOption) []pluginsdk.UIFormField {
	if serverOptions == nil {
		serverOptions = []pluginsdk.UIOption{}
	}
	if libraryOptions == nil {
		libraryOptions = []pluginsdk.UIOption{}
	}
	styleOptions := chooseOptions(
		"焦点单图", styleSingle, "多图拼贴", styleMulti, "海报长廊", stylePoster,
		"动态轮播", styleAnimated, "动态斜向海报墙", styleAnimatedDiag, "动态斜切轮播", styleAnimatedWedge,
		"斜向画廊", styleDiagonal, "扇形叠影", styleEcho, "斜切大图", styleWedge,
		"留白双海报", styleDuo, "扇形叠卡", styleStack, "杂志拼版", styleEditorial,
		"胶片横窗", stylePanorama, "极简巨幕", styleCinema,
	)
	fields := []pluginsdk.UIFormField{
		{Key: "enabled", Label: "启用定时生成", Type: "boolean", Default: false},
		{Key: "cron", Label: "执行周期", Type: "cron", Placeholder: "5位cron表达式，留空自动", Default: ""},
		{Key: "trigger_event", Label: "触发事件", Type: "select", Default: "", Options: chooseOptions(
			"不启用", "", "整理完成", "organizer.completed", "同步完成", "sync.completed", "刮削完成", "metadata.scrape.completed",
		), Help: "同步完成事件宿主 v1.0.18 暂不支持；整理/刮削事件按已选媒体库降级触发。"},
		{Key: "delay", Label: "触发后延迟执行（秒）", Type: "number", Default: 60, Min: uif(0), Max: uif(3600)},
		{Key: "dry_run", Label: "预览模式（不上传）", Type: "boolean", Default: false},
		{Key: "max_libraries", Label: "单次处理媒体库上限", Type: "number", Default: 10, Min: uif(1), Max: uif(50)},
		{Key: "selected_servers", Label: "媒体服务器", Type: "multiselect", Default: []string{}, Options: serverOptions, ColSpan: 2},
		{Key: "library_targets", Label: "更新媒体库", Type: "multiselect", Default: []string{}, Options: libraryOptions, ColSpan: 2, Help: "留空表示更新所选服务器的全部媒体库"},
		{Key: "cover_style_base", Label: "样式", Type: "select", Default: styleMulti, Options: styleOptions},
		{Key: "cover_style_variant", Label: "多图布局", Type: "select", Default: "1", Options: chooseOptions("八宫格", "1", "主次拼贴", "2", "左右分镜", "3", "三联画", "4")},
		{Key: "animation_direction", Label: "海报移动方向", Type: "select", Default: "up", Options: chooseOptions("向上", "up", "向下", "down", "交错滚动", "alternate")},
		{Key: "sort_by", Label: "媒体排序", Type: "select", Default: "Random", Options: chooseOptions("随机选择", "Random", "按入库时间", "DateCreated", "按首映时间", "PremiereDate")},
		{Key: "use_primary", Label: "优先使用海报图", Type: "boolean", Default: true},
		{Key: "show_library_title", Label: "显示媒体库标题", Type: "boolean", Default: true},
		{Key: "show_item_count", Label: "显示媒体数量角标", Type: "boolean", Default: false},
		{Key: "title_config", Label: "媒体库标题配置（可选，每行一个）", Type: "textarea", Default: "", Placeholder: "电影=电影|MOVIES", ColSpan: 2, Help: "每行：媒体库名称或 ID=中文标题|英文标题"},
		{Key: "zh_font_preset", Label: "主标题字体", Type: "select", Default: "wendao", Options: chooseOptions(
			"文道潮黑", "wendao", "粗雅宋", "cuyasong", "现代黑体", "modern", "电影粗黑", "bold", "典雅宋体", "serif",
		)},
		{Key: "en_font_preset", Label: "副标题字体", Type: "select", Default: "emblemaone", Options: chooseOptions(
			"EmblemaOne", "emblemaone", "Melete", "melete", "Phosphate", "phosphate", "JosefinSans", "josefinsans",
			"LilitaOne", "lilitaone", "Monoton", "monoton", "Plaster", "plaster", "Inter 简洁", "inter",
			"Cinema 宽体", "cinema", "Editorial 衬线", "editorial",
		)},
		{Key: "zh_font_size", Label: "中文字号", Type: "number", Default: 170, Min: uif(20), Max: uif(400)},
		{Key: "en_font_size", Label: "英文字号", Type: "number", Default: 75, Min: uif(12), Max: uif(240)},
		{Key: "resolution", Label: "输出分辨率", Type: "select", Default: "1080p", Options: chooseOptions(
			"1920 × 1080", "1080p", "1280 × 720", "720p", "854 × 480", "480p", "自定义", "custom",
		)},
		{Key: "custom_width", Label: "自定义宽度", Type: "number", Default: 1920, Min: uif(320), Max: uif(7680)},
		{Key: "custom_height", Label: "自定义高度", Type: "number", Default: 1080, Min: uif(180), Max: uif(4320)},
		{Key: "source_limit", Label: "每张封面最多使用图片", Type: "number", Default: 8, Min: uif(1), Max: uif(12)},
		{Key: "background_color", Label: "背景底色／装饰色", Type: "text", Default: "", Placeholder: "留空自动取色，如 #101828"},
		{Key: "blur_radius", Label: "背景模糊强度", Type: "number", Default: 32, Min: uif(0), Max: uif(80)},
		{Key: "background_mode", Label: "留白背景", Type: "select", Default: "blurred", Options: chooseOptions("纯色底", "solid", "柔焦取色", "blurred", "柔和渐变", "gradient")},
		{Key: "text_finish", Label: "文字质感", Type: "select", Default: "shadow", Options: chooseOptions("海报白字", "clean", "柔影立体", "shadow", "银色质感", "silver")},
		{Key: "background_mix", Label: "底色占比（%）", Type: "number", Default: 80, Min: uif(0), Max: uif(100)},
		{Key: "background_light", Label: "横向提亮（%）", Type: "number", Default: 35, Min: uif(0), Max: uif(100)},
		{Key: "background_grain", Label: "磨砂颗粒", Type: "number", Default: 3, Min: uif(0), Max: uif(10)},
		{Key: "jpeg_quality", Label: "JPEG 质量", Type: "number", Default: 92, Min: uif(75), Max: uif(96)},
		{Key: "animation_format", Label: "动态格式", Type: "select", Default: "gif", Options: chooseOptions("WebP", "webp", "APNG", "apng", "GIF", "gif"), Help: "请根据媒体服务器类型选择。"},
		{Key: "animation_colors", Label: "GIF 颜色数量", Type: "select", Default: "192", Options: chooseOptions("192 色", "192", "256 色", "256")},
		{Key: "animation_duration", Label: "动画时长（秒）", Type: "number", Default: 6, Min: uif(2), Max: uif(60), Help: "默认 6 秒循环；高清 GIF 可能超过 20 MiB，请按实际结果调整。"},
		{Key: "animation_fps", Label: "动画帧率", Type: "number", Default: 12, Min: uif(1), Max: uif(30), Help: "逐帧写入临时目录，最多 500 帧；超过时保留时长并降低实际帧率。"},
		{Key: "animation_resolution", Label: "动画分辨率", Type: "select", Default: "400x225", Options: chooseOptions(
			"320 × 180", "320x180", "400 × 225（兼容推荐）", "400x225", "480 × 270", "480x270",
			"640 × 360", "640x360", "1280 × 720（720p）", "1280x720", "1920 × 1080（1080p）", "1920x1080",
		), Help: "控制动态封面的输出尺寸；分辨率越高，画面越清晰，生成耗时和文件体积也越大。"},
		{Key: "clean_images", Label: "生成后清理图片缓存", Type: "boolean", Default: true},
		{Key: "clean_fonts", Label: "生成后清理字体缓存", Type: "boolean", Default: false},
		{Key: "save_recent_covers", Label: "保留最近生成封面", Type: "boolean", Default: true},
		{Key: "skip_unchanged", Label: "跳过未变化封面", Type: "boolean", Default: true},
		{Key: "covers_history_limit_per_library", Label: "每个媒体库保留数量", Type: "number", Default: 10, Min: uif(1), Max: uif(100)},
		{Key: "covers_page_history_limit", Label: "页面历史显示数量", Type: "number", Default: 50, Min: uif(10), Max: uif(500)},
	}
	return fields
}
