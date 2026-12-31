package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
)

// ---------------- BEP-52 Hybrid 候选 hash 身份匹配 ----------------

// expandSingleTorrentHash 与 SDK DownloaderTorrent.HashCandidates 及宿主 TorrentHashCandidates 一致：
// 小写去空白，过滤空串/"all"/复合哨兵，64 位 v2 hash 额外展开前 40 位截断形式。
func expandSingleTorrentHash(raw string) []string {
	nh := strings.ToLower(strings.TrimSpace(raw))
	if nh == "" || nh == "all" || strings.Contains(nh, "|") {
		return nil
	}
	if len(nh) == 64 && validTorrentHash(nh) {
		return []string{nh, nh[:40]}
	}
	return []string{nh}
}

func torrentHashCandidates(tr downloader.Torrent) []string {
	raws := make([]string, 0, len(tr.AltHashes)+1)
	raws = append(raws, tr.Hash)
	raws = append(raws, tr.AltHashes...)
	seen := map[string]struct{}{}
	var out []string
	for _, raw := range raws {
		for _, cand := range expandSingleTorrentHash(raw) {
			if _, ok := seen[cand]; ok {
				continue
			}
			seen[cand] = struct{}{}
			out = append(out, cand)
		}
	}
	return out
}

func torrentMatchesHash(tr downloader.Torrent, target string) bool {
	want := expandSingleTorrentHash(target)
	if len(want) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, c := range torrentHashCandidates(tr) {
		have[c] = true
	}
	for _, w := range want {
		if have[w] {
			return true
		}
	}
	return false
}

func snapshotAltHashes(m map[string]any) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, k := range []string{"infohash_v1", "infohash_v2"} {
		if s := strings.TrimSpace(anyToString(m[k])); s != "" {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}

// ---------------- 配置 CAS 增量合并保存（issue502） ----------------

func diffConfigMaps(before, after map[string]any) map[string]any {
	patch := make(map[string]any)
	for k, v := range after {
		bv, ok := before[k]
		if !ok || !reflect.DeepEqual(bv, v) {
			patch[k] = v
		}
	}
	return patch
}

// persistConfigPatch 使用 ConfigGetWithRevision + ConfigSaveIfMatch（CAS）将本次变更 patch 合并到宿主最新
// 配置上（保留宿主 map 中插件未管理的键，并在 412 冲突时重新读取合并重试，最多 4 次）。
// 仅面向支持配置 CAS 的宿主（min_core_version 1.0.19+）：不再回退无条件整表 ConfigSave，
// GET 失败、缺失 revision 或 If-Match 非法（400）均直接报错返回。
func persistConfigPatch(ctx context.Context, host *pluginsdk.HostClient, patch map[string]any, _ map[string]any) error {
	if host == nil || len(patch) == 0 {
		return nil
	}
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	baseCtx = context.WithoutCancel(baseCtx)
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		getCtx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		cur, rev, err := host.ConfigGetWithRevision(getCtx)
		cancel()
		if err != nil {
			return err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return errors.New("宿主配置接口未返回修订版本号，拒绝执行非 CAS 覆盖保存")
		}
		if cur == nil {
			cur = map[string]any{}
		}
		merged := make(map[string]any, len(cur)+len(patch))
		for k, v := range cur {
			merged[k] = v
		}
		for k, v := range patch {
			merged[k] = v
		}
		saveCtx, saveCancel := context.WithTimeout(baseCtx, 15*time.Second)
		_, saveErr := host.ConfigSaveIfMatch(saveCtx, merged, rev)
		saveCancel()
		if saveErr == nil {
			return nil
		}
		lastErr = saveErr
		if errors.Is(saveErr, pluginsdk.ErrConfigConflict) {
			continue
		}
		return saveErr
	}
	if lastErr != nil {
		return lastErr
	}
	return pluginsdk.ErrConfigConflict
}

// ---------------- IYUU API 经宿主 NetFetch 代发（能力位+授权门控+直连回退） ----------------

// iyuuAPINetFetchTransport 只拦截发往 iyuuBaseURL（官方 IYUU API）的 GET/POST/PUT 请求，
// 在宿主支持 net.fetch.v1 与 net.fetch.no_redirect.v1（防 token 跨域重定向泄漏）时经宿主 NetFetch 代发；
// 其它请求（站点取种、详情页等）原样交给 fallback RoundTripper，不影响 PT 站点 Cookie/passkey 直连语义。
type iyuuAPINetFetchTransport struct {
	p        *Plugin
	fallback http.RoundTripper
}

func (t *iyuuAPINetFetchTransport) fallbackRT() http.RoundTripper {
	if t != nil && t.fallback != nil {
		return t.fallback
	}
	return http.DefaultTransport
}

func (t *iyuuAPINetFetchTransport) isOfficialIYUUURL(u *url.URL) bool {
	if u == nil || u.Host == "" {
		return false
	}
	base, err := url.Parse(strings.TrimSpace(iyuuBaseURL))
	if err != nil || base == nil || base.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host)
}

func (t *iyuuAPINetFetchTransport) netFetchReady() (*pluginsdk.HostClient, bool) {
	if t == nil || t.p == nil {
		return nil, false
	}
	p := t.p
	p.mu.RLock()
	host := p.host
	disabled := p.iyuuNetFetchDisabled
	featFetch := p.hostFeatures[strings.ToLower(pluginsdk.HostFeatureNetFetch)]
	featNoRedir := p.hostFeatures[strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect)]
	p.mu.RUnlock()
	if host == nil || disabled || !featFetch || !featNoRedir {
		return nil, false
	}
	return host, true
}

func (t *iyuuAPINetFetchTransport) disableNetFetch(reason string) {
	p := t.p
	p.mu.Lock()
	already := p.iyuuNetFetchDisabled
	p.iyuuNetFetchDisabled = true
	shouldLog := !already
	p.mu.Unlock()
	if shouldLog {
		pluginsdk.LogWarn("IYUU 宿主 NetFetch 不可用或未授权，后续回退直连 HTTP", map[string]any{"reason": truncateForLog(reason, 160)})
	}
}

func (t *iyuuAPINetFetchTransport) logFallbackThrottled(reason string) {
	p := t.p
	p.mu.Lock()
	if time.Since(p.iyuuNetFetchLastLog) < time.Minute {
		p.mu.Unlock()
		return
	}
	p.iyuuNetFetchLastLog = time.Now()
	p.mu.Unlock()
	pluginsdk.LogWarn("IYUU NetFetch 本次调用失败，回退直连 HTTP 重试", map[string]any{"reason": truncateForLog(reason, 160)})
}

func cloneReqWithBufferedBody(req *http.Request, raw []byte) *http.Request {
	r2 := req.Clone(req.Context())
	r2.Body = io.NopCloser(bytes.NewReader(raw))
	r2.ContentLength = int64(len(raw))
	return r2
}

// maxNetFetchBridgeBodyBytes 留出 JSON 转义余量（宿主 /host/v1/net/fetch 请求体上限为 1MB），
// 超限请求不白白打桥触发 400，直接读取完整 body 走直连 HTTP（保证不截断）。
const maxNetFetchBridgeBodyBytes = 512 << 10

func (t *iyuuAPINetFetchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	fallback := t.fallbackRT()
	if req == nil {
		return fallback.RoundTrip(req)
	}
	method := strings.ToUpper(req.Method)
	if (method != http.MethodGet && method != http.MethodPost && method != http.MethodPut) || !t.isOfficialIYUUURL(req.URL) {
		return fallback.RoundTrip(req)
	}
	host, ready := t.netFetchReady()
	if !ready {
		return fallback.RoundTrip(req)
	}
	var raw []byte
	if req.Body != nil {
		b, err := io.ReadAll(io.LimitReader(req.Body, maxNetFetchBridgeBodyBytes+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxNetFetchBridgeBodyBytes {
			rest, rerr := io.ReadAll(req.Body)
			if rerr != nil {
				return nil, rerr
			}
			raw = append(b, rest...)
			t.logFallbackThrottled("IYUU 请求体超过 NetFetch 桥安全阈值，直接走直连 HTTP")
			return fallback.RoundTrip(cloneReqWithBufferedBody(req, raw))
		}
		raw = b
	}
	headers := make(map[string]string, len(req.Header))
	for k, vs := range req.Header {
		if len(vs) > 0 {
			headers[k] = vs[0]
		}
	}
	timeoutSec := 30
	if dl, ok := req.Context().Deadline(); ok {
		rem := int(time.Until(dl).Seconds())
		if rem < 1 {
			rem = 1
		}
		if rem < timeoutSec {
			timeoutSec = rem
		}
	}
	follow := false
	nfResp, err := host.NetFetch(req.Context(), pluginsdk.NetFetchRequest{
		Method:          method,
		URL:             req.URL.String(),
		Headers:         headers,
		Body:            string(raw),
		UseProxy:        true, // 配置了宿主全局代理则走宿主代理；未配置时宿主自动回退其直连 SSRF 安全客户端
		TimeoutSeconds:  timeoutSec,
		FollowRedirects: &follow,
	})
	if err != nil {
		// 调用方主动取消/截止时间耗尽：直接返回错误，不再发起第二次直连请求。
		if req.Context().Err() != nil {
			return nil, err
		}
		// 宿主安全策略拒绝（403 + X-MP-Host-Reject-Reason: policy，如 SSRF/字面私网/非标端口校验拦截）：
		// 属单次请求被策略拦截，不是插件未授权/宿主缺能力，不能永久关闭 NetFetch（否则后续请求即使可代发也永不恢复）；
		// 按瞬时失败节流记录并回退直连一次。
		// 注：宿主 #615 已由 PR #629 修复——UseProxy=true 且配置有效全局代理时对域名跳过本地 DNS 预解析，
		// 本分支现仅对应真实策略拦截（或未配置代理回退直连时的本地 DNS/IP 校验失败）。
		if errors.Is(err, pluginsdk.ErrPolicyBlocked) {
			t.logFallbackThrottled("宿主 NetFetch 安全策略拒绝本次请求，回退直连 HTTP 重试: " + err.Error())
			return fallback.RoundTrip(cloneReqWithBufferedBody(req, raw))
		}
		// 桥本身权限被拒（外层 403 ErrForbidden，无 policy 拒绝原因）或能力未装配：关闭本进程后续 NetFetch 尝试并回退直连。
		// 注意：目标站 HTTP 403 在最新宿主外层 HTTP 200 中以 nfResp.StatusCode=403 返回（err=nil），不会走到这里。
		if errors.Is(err, pluginsdk.ErrForbidden) || errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
			t.disableNetFetch(err.Error())
		} else {
			t.logFallbackThrottled(err.Error())
		}
		// 桥超时/上游抖动等：回退原直连 http.Client 通道一次，保持上游 60s 超时与重试语义。
		return fallback.RoundTrip(cloneReqWithBufferedBody(req, raw))
	}
	if nfResp == nil || nfResp.StatusCode <= 0 {
		t.logFallbackThrottled("宿主 NetFetch 返回空响应或非法状态码")
		return fallback.RoundTrip(cloneReqWithBufferedBody(req, raw))
	}
	hdr := make(http.Header)
	for k, v := range nfResp.Headers {
		if strings.TrimSpace(k) != "" {
			hdr.Set(k, v)
		}
	}
	if nfResp.ContentType != "" && hdr.Get("Content-Type") == "" {
		hdr.Set("Content-Type", nfResp.ContentType)
	}
	body := nfResp.Body
	return &http.Response{
		StatusCode:    nfResp.StatusCode,
		Status:        fmt.Sprintf("%d %s", nfResp.StatusCode, http.StatusText(nfResp.StatusCode)),
		Header:        hdr,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}
