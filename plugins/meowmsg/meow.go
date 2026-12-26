package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// pushOutcome 描述一次推送的最终结果（对外返回并写入推送历史）。
type pushOutcome struct {
	OK        bool   `json:"ok"`
	Uncertain bool   `json:"uncertain"`
	Tier      string `json:"tier"`
	Mode      string `json:"mode"`
	Height    int    `json:"height"`
	Code      int    `json:"code,omitempty"`
	Source    string `json:"source,omitempty"`
	Detail    string `json:"detail"`
	Fallback  string `json:"fallback,omitempty"`
}

// Message 返回面向用户的结果文案。
func (o pushOutcome) Message() string {
	if o.OK {
		msg := "MeoW 已受理"
		switch o.Tier {
		case "mini_html":
			msg += "（极简保图）"
		case "summary", "compact":
			msg += "（纯文本摘要）"
		}
		if o.Fallback != "" {
			msg += "；" + o.Fallback
		}
		return msg
	}
	return "MeoW " + o.Detail
}

// meowEndpoint 按 MeoW 接口规则构造推送地址：{server}/{urlencoded nickname}。
func meowEndpoint(server, nickname string) (string, error) {
	s, err := normalizeServer(server)
	if err != nil {
		return "", err
	}
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		return "", errors.New("未配置 MeoW 昵称")
	}
	if nick == "." || nick == ".." || strings.ContainsAny(nick, `/\`) {
		return "", errors.New("MeoW 昵称不合法")
	}
	for _, r := range nick {
		if !unicode.IsPrint(r) {
			return "", errors.New("MeoW 昵称不合法")
		}
	}
	return s + "/" + url.PathEscape(nick), nil
}

// httpHint 返回 MeoW 2.13.0 约定的 HTTP/业务码中文提示。
func httpHint(code int) string {
	switch code {
	case 200:
		return "请检查接收设备"
	case 400:
		return "请检查通知参数"
	case 401:
		return "请检查鉴权配置"
	case 403:
		return "请检查内容或发送权限"
	case 404:
		return "请检查昵称及设备注册"
	case 413:
		return "通知内容过长"
	case 429:
		return "已触发发送频率限制，请稍后再发"
	}
	if code >= 300 && code < 400 {
		return "请检查服务地址"
	}
	return "服务端拒绝请求"
}

// deliverCard 把一张卡片推送到 MeoW：
//   - 预计超限的档位不发送；仅当收到明确的 413（HTTP 或业务码）时切换到更小档位重试；
//   - 超时 / 5xx / 408 / 响应异常标记为「未确认」，不自动重发；
//   - 429 与业务失败不重试；每条通知只记录一次（按最终档位与版式）。
func (p *Plugin) deliverCard(ctx context.Context, cfg Config, card *Card, record bool) pushOutcome {
	outcome := pushOutcome{Tier: "full"}
	endpoint, err := meowEndpoint(cfg.Server, cfg.Nickname)
	if err != nil {
		// 与 MeoW 2.13.0 一致：未配置有效地址与昵称时不发起请求，也不计入统计。
		outcome.Detail = "请检查 MeoW 服务器地址和昵称（" + err.Error() + "）"
		outcome.Mode, outcome.Height = tierModeLabel(card, "full")
		return outcome
	}

	tiers := card.DeliveryTiers()
	ok, uncertain := false, false
	detail := ""
	code, source := 0, ""
	tier := tiers[0]

	if reason := p.capabilityBlockReason(); reason != "" {
		detail = reason
	} else {
		for idx, t := range tiers {
			tier = t
			payload, params := card.Payload(t)
			raw, mErr := json.Marshal(payload)
			if mErr != nil {
				detail = "请求编码失败"
				break
			}
			target := endpoint
			if len(params) > 0 {
				q := url.Values{}
				for k, v := range params {
					q.Set(k, v)
				}
				target += "?" + q.Encode()
			}
			res, fErr := p.host.NetFetch(ctx, pluginsdk.NetFetchRequest{
				Method:         http.MethodPost,
				URL:            target,
				Headers:        map[string]string{"Content-Type": "application/json", "Accept": "application/json"},
				Body:           string(raw),
				UseProxy:       cfg.UseProxy,
				TimeoutSeconds: cfg.RequestTimeout,
			})
			if fErr != nil {
				code, source = 0, ""
				switch {
				case errors.Is(fErr, pluginsdk.ErrPolicyBlocked):
					detail = "宿主安全策略拒绝访问（请检查服务器地址是否为公网地址）"
				case errors.Is(fErr, pluginsdk.ErrForbidden):
					detail = "宿主拒绝访问：请检查 metadata:read 权限授权"
				case errors.Is(fErr, pluginsdk.ErrUnsupportedCapability):
					detail = "当前宿主不支持 net.fetch.v1 能力"
				default:
					uncertain = true
					detail = "未确认，网络异常，请先查看 MeoW"
				}
				break
			}
			if res == nil {
				uncertain = true
				detail = "未确认，宿主无响应，请先查看 MeoW"
				break
			}
			httpCode := res.StatusCode
			code, source = httpCode, "HTTP"

			switch {
			case httpCode == http.StatusRequestEntityTooLarge:
				// 明确的 HTTP 413：换下一档；最后一档仍 413 则终止。
				detail = "通知内容过长（HTTP 413）"
				if idx < len(tiers)-1 {
					continue
				}
			case httpCode >= 200 && httpCode < 300:
				var body struct {
					Status *int   `json:"status"`
					Data   *bool  `json:"data"`
					Msg    string `json:"msg"`
				}
				if decErr := json.Unmarshal([]byte(res.Body), &body); decErr != nil || body.Status == nil {
					uncertain = true
					detail = "未确认，响应格式异常，请先查看 MeoW"
					break
				}
				bizCode := *body.Status
				code, source = bizCode, "业务码"
				if bizCode == http.StatusRequestEntityTooLarge {
					detail = "通知内容过长（业务码 413）"
					if idx < len(tiers)-1 {
						continue
					}
					break
				}
				if bizCode == 200 && body.Data != nil && *body.Data {
					ok = true
					detail = "OK"
					break
				}
				if body.Data != nil && !*body.Data && bizCode >= 100 && bizCode <= 599 {
					if bizCode >= 500 || bizCode == http.StatusRequestTimeout {
						uncertain = true
						detail = fmt.Sprintf("未确认，请先查看 MeoW（业务码 %d）", bizCode)
					} else {
						detail = fmt.Sprintf("%s（业务码 %d）", httpHint(bizCode), bizCode)
					}
					break
				}
				uncertain = true
				detail = "未确认，响应格式异常，请先查看 MeoW"
			case httpCode == http.StatusTooManyRequests:
				detail = fmt.Sprintf("%s（HTTP %d）", httpHint(httpCode), httpCode)
			case httpCode >= 500 || httpCode == http.StatusRequestTimeout:
				uncertain = true
				detail = fmt.Sprintf("未确认，请先查看 MeoW（HTTP %d）", httpCode)
			default:
				detail = fmt.Sprintf("%s（HTTP %d）", httpHint(httpCode), httpCode)
			}
			// 非 413 结果（成功、失败、未确认）均不再尝试更小档位。
			if !(httpCode == http.StatusRequestEntityTooLarge || (source == "业务码" && code == http.StatusRequestEntityTooLarge)) {
				break
			}
			if idx >= len(tiers)-1 {
				break
			}
		}
	}

	outcome.OK = ok
	outcome.Uncertain = uncertain
	outcome.Tier = tier
	outcome.Code = code
	outcome.Source = source
	outcome.Detail = detail
	outcome.Mode, outcome.Height = tierModeLabel(card, tier)

	// 可选回退：MeoW 未送达时改由宿主通知渠道（telegram/wechat/apppush/webhook）发送纯文本。
	// 未确认（超时/5xx）默认不回退，避免与稍后可能到达的 MeoW 推送重复；可显式开启 fallback_on_uncertain。
	if !ok && cfg.FallbackChannel != "" && (!uncertain || cfg.FallbackOnUncertain) {
		fb := p.sendFallback(ctx, cfg, card, detail)
		outcome.Fallback = fb.note
		outcome.Detail = detail + "；" + fb.note
	}

	if record {
		if rErr := p.store.RecordDelivery(ctx, card, outcome); rErr != nil {
			// 服务端已给出结果时，统计落盘失败不能把已受理变成失败，否则调用方可能重复推送。
			pluginsdk.LogWarn("MeoW 推送记录保存失败", map[string]any{"error": rErr.Error()})
			outcome.Detail += "；推送记录保存失败"
		}
	}
	return outcome
}

type fallbackResult struct {
	sent bool
	note string
}

// sendFallback 通过宿主通知渠道回退发送纯文本（需要 notify:send 权限）。
func (p *Plugin) sendFallback(ctx context.Context, cfg Config, card *Card, reason string) fallbackResult {
	if p.host == nil {
		return fallbackResult{note: "回退宿主渠道失败：宿主未初始化"}
	}
	text := card.PlainText()
	if text == "" {
		text = card.Title
	}
	text += "\n\n（MeoW 推送失败：" + reason + "）"
	resp, err := p.host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		Channel:    cfg.FallbackChannel,
		Source:     "MeoW",
		MType:      card.Category,
		Title:      "[MeoW未送达] " + card.Title,
		Text:       text,
		Link:       card.URL,
		ForcePlain: true,
	})
	if err != nil {
		return fallbackResult{note: "回退宿主渠道 " + cfg.FallbackChannel + " 失败：" + err.Error()}
	}
	if resp == nil || !resp.Success {
		msg := "无响应"
		if resp != nil && strings.TrimSpace(resp.Message) != "" {
			msg = resp.Message
		}
		return fallbackResult{note: "回退宿主渠道 " + cfg.FallbackChannel + " 未送达：" + msg}
	}
	return fallbackResult{sent: true, note: "已回退到宿主渠道 " + cfg.FallbackChannel}
}
