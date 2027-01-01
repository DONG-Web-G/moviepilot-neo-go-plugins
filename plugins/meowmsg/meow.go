package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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
		outcome.Detail = "请检查 MeoW 服务器地址和昵称（" + err.Error() + "）"
		outcome.Mode, outcome.Height = tierModeLabel(card, "full")
		return outcome
	}
	// Agent reply delivery has a distinct management endpoint/session contract.
	// Do not attach the Agent bearer token to the ordinary MeoW push endpoint:
	// that leaks credentials to the wrong service and ignores manage_server/session_id.
	return p.deliverCardAt(ctx, cfg, card, record, endpoint)
}

func (p *Plugin) deliverAgentCard(ctx context.Context, cfg Config, card *Card, record bool, taskID string) pushOutcome {
	if !cfg.AgentEnabled {
		return pushOutcome{Detail: "手机可回复未启用"}
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return pushOutcome{Detail: "未配置 MeoW Agent API Key"}
	}
	manage := strings.TrimRight(strings.TrimSpace(cfg.ManageServer), "/")
	if manage == "" {
		manage = "https://api.chuckfang.com:12500"
	}
	if _, err := normalizeServer(manage); err != nil {
		return pushOutcome{Detail: "管理服务地址不合法：" + err.Error()}
	}
	// Agent endpoint support is not available in the current Neo bridge contract.
	// Keep this explicit rather than silently sending the bearer to the normal push URL.
	return pushOutcome{Detail: "当前版本暂不支持 Agent 回复通道，请关闭手机可回复或等待宿主 Agent 通道适配"}
}

func truncatePolicyReason(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 140 {
		return string(r[:140]) + "…"
	}
	return string(r)
}

// isMeowDNSLookupFailureText 识别宿主 DNS 解析失败文案（含无可用解析记录），
// 此类错误发生在 DNS 阶段，HTTP 请求尚未发出，结果确定可安全退避重试。
func isMeowDNSLookupFailureText(s string) bool {
	return strings.Contains(s, "解析外网目标域名失败") || strings.Contains(s, "无可用解析记录")
}

var meowDNSRetryBackoff = []time.Duration{1 * time.Second, 2 * time.Second}

func newTaskID() string {
	return fmt.Sprintf("meow-%d", time.Now().UnixNano())
}

func (p *Plugin) deliverCardAt(ctx context.Context, cfg Config, card *Card, record bool, endpoint string) pushOutcome {
	return p.deliverCardAtWithAgent(ctx, cfg, card, record, endpoint, "")
}

func (p *Plugin) deliverCardAtWithAgent(ctx context.Context, cfg Config, card *Card, record bool, endpoint, taskID string) pushOutcome {
	outcome := pushOutcome{Tier: "full"}

	tiers := card.DeliveryTiers()
	if len(tiers) == 0 {
		tiers = []string{"compact"}
	}
	ok, uncertain := false, false
	detail := ""
	code, source := 0, ""
	tier := "full"
	recordCard := card
	agentMode := taskID != "" && cfg.AgentEnabled && strings.TrimSpace(cfg.APIKey) != ""

	reason := p.capabilityBlockReason()
	if strings.Contains(reason, "net:fetch") {
		// 管理员可能在插件运行期间补授 net:fetch；命中授权门禁时刷新一次能力，
		// 避免沿用 Init 时的旧授权快照一直拦截到手动重载插件。
		p.refreshCapabilities(ctx)
		reason = p.capabilityBlockReason()
	}
	if reason != "" {
		detail = reason
	} else {
		// 上游 _post 固定 allow_redirects=False；最新宿主原生支持 follow_redirects=false，直接禁用跟随。
		noRedirect := false
		followRedirects := &noRedirect
		lastRetryableDNS := false
		attempt := func(targetCard *Card, tierName string) bool {
			lastRetryableDNS = false
			tier = tierName
			recordCard = targetCard
			payload, params := targetCard.Payload(tierName)
			if agentMode {
				payload.TaskID = taskID
				payload.Category = cfg.ReplyCategory
			}
			raw, mErr := json.Marshal(payload)
			if mErr != nil {
				detail = "请求编码失败"
				return false
			}
			target := endpoint
			if len(params) > 0 {
				q := url.Values{}
				for k, v := range params {
					q.Set(k, v)
				}
				target += "?" + q.Encode()
			}
			headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
			if agentMode {
				headers["Authorization"] = "Bearer " + cfg.APIKey
			}
			p.mu.RLock()
			host := p.host
			p.mu.RUnlock()
			if host == nil {
				detail = "宿主能力不可用"
				return false
			}
			res, fErr := host.NetFetch(ctx, pluginsdk.NetFetchRequest{
				Method:          http.MethodPost,
				URL:             target,
				Headers:         headers,
				Body:            string(raw),
				TimeoutSeconds:  cfg.RequestTimeout,
				FollowRedirects: followRedirects,
			})
			if fErr != nil {
				code, source = 0, ""
				switch {
				case errors.Is(fErr, pluginsdk.ErrPolicyBlocked):
					// 旧宿主（含 v1.0.19，宿主 Issue #649 修复前）会把 DNS 解析失败也作为 403 policy 返回。
					// 不能直接套用“内网 IP 拦截”固定文案，需透传宿主原因；确为 DNS 解析失败（请求尚未发出）时标记可安全退避重试。
					hostMsg := strings.TrimSpace(strings.TrimPrefix(fErr.Error(), pluginsdk.ErrPolicyBlocked.Error()+": "))
					if isMeowDNSLookupFailureText(hostMsg) {
						lastRetryableDNS = true
						uncertain = false
						detail = "域名解析失败（DNS 异常/NXDOMAIN）：" + truncatePolicyReason(hostMsg)
					} else {
						detail = "宿主安全策略拒绝访问：" + truncatePolicyReason(hostMsg)
					}
				case pluginsdk.IsHostStatus(fErr, http.StatusBadGateway):
					// 宿主 Issue #649（PR #650）修复后：DNS 解析失败与普通上游传输错误均返回 HTTP 502（无 policy 头）。
					// 仅 DNS 解析失败发生在 HTTP 请求发出之前（确定未送达），可安全退避重试；
					// 其余传输层 502 可能已把 POST 发出但响应未回，保持 uncertain=true 且不盲目重试以防重复推送。
					if errors.Is(fErr, pluginsdk.ErrResponseTooLarge) {
						uncertain = true
						detail = "宿主代理响应超过大小上限（HTTP 502 response_too_large）"
					} else if isMeowDNSLookupFailureText(fErr.Error()) {
						lastRetryableDNS = true
						uncertain = false
						detail = "域名解析失败（DNS 异常/NXDOMAIN）：" + truncatePolicyReason(fErr.Error())
					} else {
						uncertain = true
						detail = "网络异常未确认（HTTP 502，请先查看 MeoW）：" + truncatePolicyReason(fErr.Error())
					}
				case errors.Is(fErr, pluginsdk.ErrForbidden):
					detail = "宿主拒绝访问：请检查 net:fetch 权限授权"
				case errors.Is(fErr, pluginsdk.ErrRateLimited):
					wait := pluginsdk.RateLimitRetryAfter(fErr)
					if wait > 0 {
						detail = fmt.Sprintf("宿主站点限流，请 %d 秒后重试", int(wait.Seconds()+0.5))
					} else {
						detail = "宿主站点限流，请稍后重试"
					}
				case errors.Is(fErr, pluginsdk.ErrUnsupportedCapability):
					detail = "当前宿主不支持 net.fetch.v1 能力"
				default:
					uncertain = true
					detail = "未确认，网络异常，请先查看 MeoW"
				}
				return false
			}
			if res == nil || res.StatusCode == 0 {
				code, source = 0, ""
				uncertain = true
				detail = "未确认，宿主无响应，请先查看 MeoW"
				return false
			}
			httpCode := res.StatusCode
			code, source = httpCode, "HTTP"

			switch {
			case httpCode == http.StatusRequestEntityTooLarge:
				// 明确的 HTTP 413：换下一档；最后一档仍 413 则终止。
				detail = "通知内容过长（HTTP 413）"
				return true
			case httpCode >= 200 && httpCode < 300:
				var body struct {
					Status *int   `json:"status"`
					Data   *bool  `json:"data"`
					Msg    string `json:"msg"`
				}
				if decErr := json.Unmarshal([]byte(res.Body), &body); decErr != nil || body.Status == nil {
					uncertain = true
					detail = "未确认，响应格式异常，请先查看 MeoW"
					return false
				}
				bizCode := *body.Status
				code, source = bizCode, "业务码"
				if bizCode == 200 && body.Data != nil && *body.Data {
					ok = true
					if agentMode {
						detail = "已受理（可回复）"
					} else {
						detail = "OK"
					}
					return false
				}
				// 上游 _post 要求非成功业务码必须显式 data:false 且 status∈[100,599]；
				// 否则视为响应格式异常（未确认），不能凭裸 status=413 触发降级。
				if body.Data == nil || *body.Data || bizCode < 100 || bizCode > 599 {
					uncertain = true
					detail = "未确认，响应格式异常，请先查看 MeoW"
					return false
				}
				if bizCode == http.StatusRequestEntityTooLarge {
					detail = "通知内容过长（业务码 413）"
					return true
				}
				if bizCode >= 500 || bizCode == http.StatusRequestTimeout {
					uncertain = true
					detail = fmt.Sprintf("未确认，请先查看 MeoW（业务码 %d）", bizCode)
				} else {
					detail = fmt.Sprintf("%s（业务码 %d）", httpHint(bizCode), bizCode)
				}
				return false
			case httpCode == http.StatusTooManyRequests:
				detail = fmt.Sprintf("%s（HTTP %d）", httpHint(httpCode), httpCode)
			case httpCode >= 500 || httpCode == http.StatusRequestTimeout:
				uncertain = true
				detail = fmt.Sprintf("未确认，请先查看 MeoW（HTTP %d）", httpCode)
			default:
				detail = fmt.Sprintf("%s（HTTP %d）", httpHint(httpCode), httpCode)
			}
			// 401/403/404/429、其他 4xx、5xx/408 与网络异常均不触发降级。
			return false
		}

		for _, t := range tiers {
			if ctx.Err() != nil {
				if detail == "" {
					detail = "未确认，请求已取消或超时"
				}
				break
			}
			is413 := false
			for tryIdx := 0; ; tryIdx++ {
				lastRetryableDNS = false
				is413 = attempt(card, t)
				if !lastRetryableDNS || is413 || tryIdx >= len(meowDNSRetryBackoff) || ctx.Err() != nil {
					break
				}
				pluginsdk.LogInfo("MeoW 域名解析失败（请求未发出），退避后重试", map[string]any{"next_attempt": tryIdx + 2})
				timer := time.NewTimer(meowDNSRetryBackoff[tryIdx])
				select {
				case <-ctx.Done():
					timer.Stop()
				case <-timer.C:
				}
				if ctx.Err() != nil {
					break
				}
			}
			if is413 && t == "full" && card.MiniHTML != "" && card.noImage != nil &&
				card.noImage.HTML != "" && len(card.noImage.HTML) < len(card.HTML) {
				// 上游 _deliver：完整卡片仅因带图超限时，先去掉图片按完整模板重发；
				// 去图版仍 413 才回到原 notice 的 mini_html / 摘要 / compact 档位。
				pluginsdk.LogInfo("MeoW 完整卡片带图超限，已去掉图片按完整模板重发", nil)
				is413 = attempt(card.noImage, "full")
			}
			if !is413 {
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
	outcome.Mode, outcome.Height = tierModeLabel(recordCard, tier)

	// 宿主热更新/Stop 主动取消 worker 上下文不记为一次推送失败；超时（DeadlineExceeded）仍正常记录「未确认」。
	if record && !errors.Is(ctx.Err(), context.Canceled) {
		if store := p.getStore(); store != nil {
			if rErr := store.RecordDelivery(ctx, recordCard, outcome); rErr != nil {
				// 服务端已给出结果时，统计落盘失败不能把已受理变成失败，否则调用方可能重复推送。
				pluginsdk.LogWarn("MeoW 推送记录保存失败", map[string]any{"error": rErr.Error()})
				outcome.Detail += "；推送记录保存失败"
			}
		}
	}
	return outcome
}
