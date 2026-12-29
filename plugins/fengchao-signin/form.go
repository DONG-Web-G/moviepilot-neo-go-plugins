package main

import (
	"fmt"
	"strings"
)

// formLogoURL 使用随插件打包的上游蜂巢横版 Logo（ui/logo.png），避免 iframe 依赖外链图片。
const formLogoURL = "logo.png"

// rgbaHex 对应上游 rgba(hex_color, alpha) 的字符串输出。
func rgbaHex(hexColor, alpha string) string {
	h := strings.TrimPrefix(hexColor, "#")
	if len(h) < 6 {
		return "rgba(128, 128, 128, " + alpha + ")"
	}
	var r, g, b int
	if _, err := fmt.Sscanf(h[0:2], "%02x", &r); err != nil {
		return "rgba(128, 128, 128, " + alpha + ")"
	}
	if _, err := fmt.Sscanf(h[2:4], "%02x", &g); err != nil {
		return "rgba(128, 128, 128, " + alpha + ")"
	}
	if _, err := fmt.Sscanf(h[4:6], "%02x", &b); err != nil {
		return "rgba(128, 128, 128, " + alpha + ")"
	}
	return fmt.Sprintf("rgba(%d, %d, %d, %s)", r, g, b, alpha)
}

// buildFormTree 逐项复刻上游 get_form() 的 Vuetify JSON 组件树（hero + 三个分区卡片 + 三个折叠面板）。
func buildFormTree(forumURL, logoURL string) []any {
	field := func(model, label string, props map[string]any) map[string]any {
		merged := map[string]any{
			"model": model, "label": label, "variant": "outlined", "density": "comfortable",
		}
		for k, v := range props {
			merged[strings.ReplaceAll(k, "_", "-")] = v
		}
		return map[string]any{"component": "VTextField", "props": merged}
	}
	column := func(content []any, cols, md int) map[string]any {
		props := map[string]any{"cols": cols}
		if md > 0 {
			props["md"] = md
		}
		return map[string]any{"component": "VCol", "props": props, "content": content}
	}
	switchCtl := func(model, label, color, hint string) map[string]any {
		props := map[string]any{"model": model, "label": label, "color": color}
		if hint != "" {
			props["hint"] = hint
			props["persistent-hint"] = true
		} else {
			props["hide-details"] = true
		}
		return map[string]any{"component": "VSwitch", "props": props}
	}
	infoCard := func(text, icon, color, extraClass string) map[string]any {
		class := strings.TrimSpace("d-flex align-center ga-3 w-100 " + extraClass)
		return map[string]any{
			"component": "div",
			"props": map[string]any{
				"class": class,
				"style": fmt.Sprintf("background: %s; border: 1px solid %s; border-radius: 12px; padding: 12px 16px;",
					rgbaHex(color, "0.08"), rgbaHex(color, "0.22")),
			},
			"content": []any{
				map[string]any{"component": "VIcon", "props": map[string]any{"size": 22, "color": color}, "text": icon},
				map[string]any{"component": "div", "props": map[string]any{"class": "text-body-2 text-medium-emphasis"}, "text": text},
			},
		}
	}
	infoBlock := func(title, text, icon, color string) map[string]any {
		return map[string]any{
			"component": "div",
			"props": map[string]any{
				"class": "d-flex align-center ga-3",
				"style": fmt.Sprintf("background: %s; border: 1px solid %s; border-radius: 12px; padding: 14px 16px;",
					rgbaHex(color, "0.08"), rgbaHex(color, "0.22")),
			},
			"content": []any{
				map[string]any{
					"component": "div",
					"props": map[string]any{
						"class": "d-flex align-center justify-center",
						"style": fmt.Sprintf("width: 40px; height: 40px; border-radius: 12px; background: %s;", rgbaHex(color, "0.16")),
					},
					"content": []any{
						map[string]any{"component": "VIcon", "props": map[string]any{"size": 22, "color": color}, "text": icon},
					},
				},
				map[string]any{"component": "div", "content": []any{
					map[string]any{"component": "div", "props": map[string]any{"class": "text-body-2 font-weight-medium"}, "text": title},
					map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis mt-1"}, "text": text},
				}},
			},
		}
	}
	iconTile := func(icon, color string, size int) map[string]any {
		return map[string]any{
			"component": "div",
			"props": map[string]any{
				"class": "d-flex align-center justify-center",
				"style": fmt.Sprintf("width: %dpx; height: %dpx; border-radius: 10px; background: %s;", size, size, rgbaHex(color, "0.12")),
			},
			"content": []any{
				map[string]any{"component": "VIcon", "props": map[string]any{"size": int(float64(size) * 0.56), "color": color}, "text": icon},
			},
		}
	}
	section := func(title, icon, color string, rows []any) map[string]any {
		return map[string]any{
			"component": "VCard",
			"props": map[string]any{
				"variant": "flat", "rounded": "xl", "class": "mb-3 overflow-hidden",
				"style": "border: 1px solid rgba(128, 128, 128, 0.18);",
			},
			"content": []any{
				map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center ga-3 px-4 pt-4 pb-3"}, "content": []any{
					iconTile(icon, color, 36),
					map[string]any{"component": "div", "props": map[string]any{"class": "text-subtitle-1 font-weight-bold"}, "text": title},
				}},
				map[string]any{"component": "VDivider"},
				map[string]any{"component": "VCardText", "props": map[string]any{"class": "px-4 pt-3 pb-4"}, "content": rows},
			},
		}
	}
	panel := func(title, icon, color, caption string, rows []any) map[string]any {
		return map[string]any{
			"component": "VExpansionPanel",
			"content": []any{
				map[string]any{"component": "VExpansionPanelTitle", "content": []any{
					map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center ga-3"}, "content": []any{
						iconTile(icon, color, 30),
						map[string]any{"component": "span", "text": title},
						map[string]any{"component": "span", "props": map[string]any{"class": "text-caption text-medium-emphasis ml-1"}, "text": caption},
					}},
				}},
				map[string]any{"component": "VExpansionPanelText", "content": rows},
			},
		}
	}
	row := func(content ...any) map[string]any {
		return map[string]any{"component": "VRow", "content": content}
	}

	hero := map[string]any{
		"component": "VCard",
		"props": map[string]any{
			"variant": "flat", "rounded": "xl", "class": "mb-4 overflow-hidden",
			"style": "position: relative; border: 1px solid rgba(128, 128, 128, 0.18);",
		},
		"content": []any{
			map[string]any{
				"component": "div",
				"props": map[string]any{
					"class": "d-none d-sm-flex",
					"style": "position: absolute; width: 150px; height: 150px; border-radius: 50%; background: rgba(249, 115, 22, 0.08); top: -60px; left: -40px;",
				},
				"content": []any{},
			},
			map[string]any{
				"component": "div",
				"props": map[string]any{
					"class": "d-none d-sm-flex",
					"style": "position: absolute; width: 190px; height: 190px; border-radius: 50%; background: rgba(14, 165, 233, 0.07); bottom: -75px; right: -55px;",
				},
				"content": []any{},
			},
			map[string]any{
				"component": "div",
				"props": map[string]any{
					"class": "d-flex flex-column align-center justify-center pa-5",
					"style": "position: relative;",
				},
				"content": []any{
					map[string]any{"component": "VImg", "props": map[string]any{"src": logoURL, "width": 146, "height": 40, "contain": true}},
					map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center ga-2 mt-3"}, "content": []any{
						map[string]any{"component": "div", "props": map[string]any{"style": "width: 4px; height: 4px; border-radius: 50%; background: #f97316;"}, "content": []any{}},
						map[string]any{"component": "span", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": "专注长期讨论与高质量交流"},
						map[string]any{"component": "div", "props": map[string]any{"style": "width: 4px; height: 4px; border-radius: 50%; background: #0ea5e9;"}, "content": []any{}},
					}},
					map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center justify-center mt-1", "style": "color: rgba(128, 128, 128, 0.78);"}, "content": []any{
						map[string]any{"component": "span", "props": map[string]any{"class": "text-caption"}, "text": "蜂巢论坛出品"},
						map[string]any{"component": "span", "props": map[string]any{"class": "text-caption ml-1", "style": "opacity: 0.5;"}, "text": "· @madrays"},
					}},
				},
			},
			map[string]any{
				"component": "VBtn",
				"props": map[string]any{
					"href": forumURL, "target": "_blank", "rel": "noopener",
					"size": "small", "variant": "tonal", "color": "#f97316",
					"prepend-icon": "mdi-open-in-new",
					"style":        "position: absolute; top: 14px; right: 14px;",
				},
				"text": "前往论坛",
			},
		},
	}

	basicSection := section("基础设置", "mdi-tune-variant", "#6366f1", []any{
		row(
			column([]any{switchCtl("enabled", "启用蜂巢", "#f97316", "")}, 12, 4),
			column([]any{switchCtl("mp_push_enabled", "同步 PT 人生", "#0ea5e9", "")}, 12, 4),
			column([]any{switchCtl("notify", "发送结果通知", "#6366f1", "")}, 12, 4),
		),
		row(
			column([]any{switchCtl("onlyonce", "立即签到一次", "#f59e0b", "")}, 12, 4),
			column([]any{switchCtl("update_info_now", "立即同步一次", "#14b8a6", "")}, 12, 4),
		),
	})

	apiSection := section("API 接入", "mdi-key-variant", "#0ea5e9", []any{
		row(column([]any{infoBlock(
			"如何获取 API Key",
			"首次生成：论坛「隐秘的角落」；后续轮换：论坛「PT 人生」。Key 仅用于接口鉴权，不含登录密码，泄露后请及时轮换。",
			"mdi-key-variant", "#0ea5e9",
		)}, 12, 0)),
		row(column([]any{field("api_key", "MP 专用 API Key", map[string]any{
			"type": "password", "placeholder": "粘贴论坛「隐秘的角落」生成的 Key",
			"prepend_inner_icon": "mdi-key-variant", "hint": "用于蜂巢接口鉴权",
			"persistent_hint": true, "autocomplete": "off", "clearable": true,
		})}, 12, 0)),
	})

	webhookSection := section("论坛通知", "mdi-bell-outline", "#14b8a6", []any{
		row(column([]any{infoCard(
			"当前论坛服务器仅支持 IPv4 回连。MoviePilot 公网域名必须有可用 A 记录；可以填写 HTTPS 非 443 端口，但纯 IPv6 地址无法接通。",
			"mdi-ip-network-outline", "#0ea5e9", "",
		)}, 12, 0)),
		row(
			column([]any{switchCtl("webhook_enabled", "接收论坛通知", "#14b8a6", "保存后自动在论坛启用或关闭，无需手动填写 Webhook")}, 12, 4),
			column([]any{switchCtl("webhook_system_notification", "系统通知", "#6366f1", "")}, 12, 4),
			column([]any{switchCtl("webhook_reply_notification", "帖子与评论回复", "#f59e0b", "包含帖子回复、评论回复和私密回复，不包含私信")}, 12, 4),
		),
		row(
			column([]any{switchCtl("webhook_private_message", "私信", "#0ea5e9", "")}, 12, 4),
			column([]any{switchCtl("webhook_test_now", "发送测试通知", "#f97316", "保存后测试一次并自动复位")}, 12, 4),
		),
		row(
			column([]any{field("webhook_public_url", "MoviePilot 公网地址", map[string]any{
				"type": "url", "placeholder": "https://mp.example.com:端口",
				"prepend_inner_icon": "mdi-web",
				"hint":               "仅支持可解析到 IPv4 的 HTTPS 地址；支持显式非 443 端口和固定路径前缀",
				"persistent_hint":    true, "clearable": true,
			})}, 12, 6),
			column([]any{field("webhook_mp_api_key", "MoviePilot APIKEY", map[string]any{
				"type": "password", "placeholder": "填写 MoviePilot 主程序 APIKEY",
				"prepend_inner_icon": "mdi-shield-key-outline",
				"hint":               "仅保存在本机，用于派生当前实例的 Webhook 密钥，不会发送给论坛",
				"persistent_hint":    true, "autocomplete": "off", "clearable": true,
			})}, 12, 6),
		),
	})

	cronField := func(model, label, placeholder, hint string) map[string]any {
		// 上游 V3 的 VERSION_FLAG 不是 "v2"，cron_field_component 为 VTextField。
		return map[string]any{"component": "VTextField", "props": map[string]any{
			"model": model, "label": label, "placeholder": placeholder, "hint": hint,
			"persistent-hint": true, "variant": "outlined", "density": "comfortable",
		}}
	}

	panels := map[string]any{
		"component": "VExpansionPanels",
		"props":     map[string]any{"variant": "accordion", "class": "mt-1"},
		"content": []any{
			panel("定时任务", "mdi-calendar-month-outline", "#f59e0b", "签到与 PT 人生数据的定时同步", []any{
				row(
					column([]any{cronField("cron", "签到时间", "30 8 * * *", "默认每日 08:30")}, 12, 4),
					column([]any{cronField("timed_update_cron", "PT 人生同步时间", "0 3 * * *", "默认每日 03:00")}, 12, 4),
					column([]any{field("mp_push_interval", "PT 人生推送间隔（天）", map[string]any{"type": "number", "min": 1, "max": 7})}, 12, 4),
				),
				row(
					column([]any{switchCtl("timed_update_enabled", "独立同步任务", "#f59e0b", "关闭后仅在签到时同步")}, 12, 4),
					column([]any{infoCard("PT 人生数据推送间隔：1-7 天，默认每 1 天推送一次。", "mdi-sync", "#f59e0b", "h-100")}, 12, 8),
				),
			}),
			panel("重试与记录", "mdi-history", "#a855f7", "失败重试策略与记录留存", []any{
				row(
					column([]any{field("retry_count", "签到重试次数", map[string]any{"type": "number", "min": 0, "max": 10})}, 12, 6),
					column([]any{field("retry_interval", "签到重试间隔（小时）", map[string]any{"type": "number", "min": 1, "max": 24})}, 12, 6),
				),
				row(
					column([]any{field("timed_update_retry_count", "同步重试次数", map[string]any{"type": "number", "min": 0, "max": 10})}, 12, 4),
					column([]any{field("timed_update_retry_interval", "同步重试间隔（小时）", map[string]any{"type": "number", "min": 1, "max": 24})}, 12, 4),
					column([]any{field("history_days", "签到记录保留天数", map[string]any{"type": "number", "min": 1, "max": 3650})}, 12, 4),
				),
				row(column([]any{infoCard(
					"签到记录会展示在详情页的签到日历与历史列表中；超出保留天数的历史记录会被自动清理。",
					"mdi-calendar-check-outline", "#a855f7", "",
				)}, 12, 0)),
			}),
			panel("行为", "mdi-toggle-switch-outline", "#14b8a6", "网络代理与一次性刷新", []any{
				row(
					column([]any{map[string]any{"component": "VSwitch", "props": map[string]any{
						"model": "use_proxy", "label": "使用系统代理", "color": "#14b8a6",
						"hint":            "目前仅支持国内出口 IP；代理通常会增加超时和故障点，建议保持关闭",
						"persistent-hint": true,
					}}}, 12, 6),
					column([]any{map[string]any{"component": "VSwitch", "props": map[string]any{
						"model": "force_refresh", "label": "强制刷新论坛信息（一次性）", "color": "#f97316",
						"hint":            "保存后立即重新拉取身份、签到与圈子状态，执行后自动复位",
						"persistent-hint": true,
					}}}, 12, 6),
				),
			}),
		},
	}

	form := map[string]any{
		"component": "VForm",
		"content": []any{
			hero,
			basicSection,
			apiSection,
			webhookSection,
			panels,
		},
	}
	return []any{form}
}
