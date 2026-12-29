package main

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 宿主元数据错误分类辅助。
//
// 宿主错误语义：
//   - 下一版本（PR #559/#558 合入 main 后）：内置来源无匹配/负缓存 -> HTTP 404，
//     提供者不可用 -> HTTP 503，真实提供者 5xx/超时 -> HTTP 500；
//   - v1.0.17：非 IMDB 内置来源无匹配仍为 HTTP 500（错误文本为“所有元数据来源均未返回结果”
//     或“未匹配到对应影视条目”），GetTMDB 未命中同样可能以 HTTP 500 + 明确 not-found 文本出现；
//   - GetDouban 在 v1.0.17 未命中返回 HTTP 200 + DoubanMetadataResponse.Error（下一版本映射为 404）。
//
// 因此这里同时依赖结构化 HTTP 状态码与“明确未找到”文本，并严格排除真实故障证据
// （5xx/429/超时/连接失败/未配置/限流等），避免把瞬时故障当成“无结果”做负缓存或静默放行。

const (
	allMetadataEmptyMessage  = "所有元数据来源均未返回结果"
	unmatchedMetadataMessage = "未匹配到对应影视条目"
)

var (
	metadataHTTPStatusPattern    = regexp.MustCompile(`(?i)http(?:\s+status)?\s*[:=]?\s*(\d{3})`)
	metadataStatusCodePattern    = regexp.MustCompile(`(?i)\bstatus(?:\s+code|_code)?\s*[:=]?\s*(\d{3})`)
	metadataStandaloneEOFPattern = regexp.MustCompile(`(?i)\beof\b`)
)

// metadataHostStatuses 仅提取显式的 HTTP/status 状态码，绝不把裸数字（如媒体 ID
// `/v0/subjects/500001`）误判为状态码。
func metadataHostStatuses(msg string) []int {
	var codes []int
	for _, pattern := range []*regexp.Regexp{metadataHTTPStatusPattern, metadataStatusCodePattern} {
		for _, match := range pattern.FindAllStringSubmatch(msg, -1) {
			if len(match) < 2 {
				continue
			}
			code, err := strconv.Atoi(match[1])
			if err != nil {
				continue
			}
			codes = append(codes, code)
		}
	}
	return codes
}

// metadataHasRealFaultEvidence 报告真实故障/配置缺失证据。只要存在此类证据，
// 即使聚合错误里同时夹带来源级 404/“未找到”文本，也不得降级为“无结果”。
func metadataHasRealFaultEvidence(msg string) bool {
	for _, code := range metadataHostStatuses(msg) {
		if code == http.StatusUnauthorized ||
			code == http.StatusForbidden ||
			code == http.StatusTooManyRequests ||
			code >= http.StatusInternalServerError {
			return true
		}
	}
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"timeout",
		"timed out",
		"deadline",
		"connection",
		"context canceled",
		"context cancelled",
		"rate_limit",
		"rate limit",
		"ratelimit",
		"too many requests",
		"限流",
		"未配置",
		"不可用",
		"未初始化",
		"not configured",
		"unavailable",
		"no such host",
		"broken pipe",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return metadataStandaloneEOFPattern.MatchString(msg)
}

// metadataHasNotFoundEvidence 报告显式的条目不存在/未匹配信号。
func metadataHasNotFoundEvidence(msg string) bool {
	for _, code := range metadataHostStatuses(msg) {
		if code == http.StatusNotFound {
			return true
		}
	}
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"未找到",
		"不存在",
		"not found",
		"豆瓣条目不存在",
		"豆瓣双通道均未找到",
		"页面不存在",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// metadataNoResultErrorText 判断一段元数据错误文本是否明确表示“无匹配/不存在”。
// 真实故障证据优先；未知或含糊文本按故障处理（返回 false）。
func metadataNoResultErrorText(msg string) bool {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return false
	}
	if metadataHasRealFaultEvidence(msg) {
		return false
	}
	if strings.Contains(msg, unmatchedMetadataMessage) {
		return true
	}
	if idx := strings.Index(msg, allMetadataEmptyMessage); idx >= 0 {
		rest := strings.TrimSpace(msg[idx+len(allMetadataEmptyMessage):])
		rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "："))
		// 裸 metadata.ErrNoMetadataResult 或空聚合 map 是明确未命中。
		if rest == "" || rest == "map[]" {
			return true
		}
		return metadataHasNotFoundEvidence(msg)
	}
	return metadataHasNotFoundEvidence(msg)
}

// isMetadataNoResultError 将宿主/SDK 错误分类为“无匹配或无法解析身份”而非真实故障。
//
// 400（非法参数）、404（未命中）、能力端点不支持均按不可解析处理，调用方可回退到
// 名称匹配/豆瓣等兼容路径；503/429/5xx/超时/连接失败一律视为真实故障。
// v1.0.17 将无匹配包装为 HTTP 500 时，只有错误文本给出明确未命中证据才返回 true。
func isMetadataNoResultError(err error) bool {
	if err == nil {
		return false
	}
	if pluginsdk.IsHostStatus(err, http.StatusBadRequest, http.StatusNotFound) {
		return true
	}
	if errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
		return true
	}
	// 503 显式表示提供者/网关不可用；即使文本含未命中措辞也保持故障语义。
	if pluginsdk.IsHostStatus(err, http.StatusServiceUnavailable) {
		return false
	}
	return metadataNoResultErrorText(err.Error())
}
