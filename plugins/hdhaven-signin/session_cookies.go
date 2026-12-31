package main

import (
	"net/url"
	"strings"
)

// 本文件对齐上游 CineCircuit hdhavensignin 的会话 Cookie 逻辑：
// - client.py _cookie_header()：配置 Cookie 与 _session_cookies 按键合并（会话新值覆盖同键配置值）；
// - browser_session.py parse_set_cookie / is_cookie_deletion / client.py _absorb_cookies：
//   逐条解析 Set-Cookie 首段 name=value（不拆分 Expires 属性中的逗号），空值且 Max-Age=0 或 1970-01-01 时删除会话键。
// 宿主 #614（PR #630）修复后通过 NetFetchRequest.IncludeResponseCookies=true 在独立字段 SetCookies 返回清洗后的 Set-Cookie，
// 绝不混入 Headers；未返回 SetCookies（空切片）时自然保持原配置 Cookie，不新增任何旧宿主回退分支。

func sessionCookieScopeOf(cfg Config) string {
	return normalizeServerMustForScope(cfg.Server) + "\x00" + normalizeCookie(cfg.Cookie)
}

func normalizeServerMustForScope(raw string) string {
	s, err := normalizeServer(raw)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return s
}

func (p *Plugin) resetSessionLocked(scope string) {
	p.sessionCookieScope = scope
	p.sessionCookies = make(map[string]string, 8)
	p.sessionCookieOrder = p.sessionCookieOrder[:0]
}

func (p *Plugin) ensureSessionScopeLocked(scope string) {
	if p.sessionCookies == nil || p.sessionCookieScope != scope {
		p.resetSessionLocked(scope)
	}
}

// cookieHeaderWithSession 生成携带会话 Cookie 的请求头（首次或配置变更时重置会话 Cookie）。
func (p *Plugin) cookieHeaderWithSession(cfg Config) string {
	scope := sessionCookieScopeOf(cfg)
	p.sessionCookieMu.Lock()
	defer p.sessionCookieMu.Unlock()
	p.ensureSessionScopeLocked(scope)
	return mergeCookieHeader(cfg.Cookie, p.sessionCookies, p.sessionCookieOrder)
}

func mergeCookieHeader(baseCookie string, session map[string]string, order []string) string {
	parts := make(map[string]string)
	keys := make([]string, 0, len(order)+4)
	addKey := func(k string) {
		if _, exists := parts[k]; !exists {
			keys = append(keys, k)
		}
	}
	for _, item := range strings.Split(normalizeCookie(baseCookie), ";") {
		k, v, ok := strings.Cut(item, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			continue
		}
		addKey(k)
		parts[k] = strings.TrimSpace(v)
	}
	for _, k := range order {
		v, exists := session[k]
		if !exists {
			continue
		}
		addKey(k)
		parts[k] = v
	}
	if len(keys) == 0 {
		return ""
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+parts[k])
	}
	return strings.Join(out, "; ")
}

// absorbSessionCookies 吸收一次响应中的 Set-Cookie（无论状态码是 2xx、3xx 还是 4xx/5xx，与上游 _request_once 一致）。
// 若该响应发出后配置 Cookie/站点已被切换（scope 已变更），丢弃旧响应的 Cookie，避免污染新会话。
func (p *Plugin) absorbSessionCookies(cfg Config, setCookies []string) {
	if len(setCookies) == 0 {
		return
	}
	scope := sessionCookieScopeOf(cfg)
	p.sessionCookieMu.Lock()
	defer p.sessionCookieMu.Unlock()
	if p.sessionCookies == nil || p.sessionCookieScope != scope {
		return
	}
	for _, raw := range setCookies {
		name, value, attrsLower, ok := parseSingleSetCookie(raw)
		if !ok {
			continue
		}
		if isSessionCookieDeletion(value, attrsLower) {
			if _, exists := p.sessionCookies[name]; exists {
				delete(p.sessionCookies, name)
				for i, k := range p.sessionCookieOrder {
					if k == name {
						p.sessionCookieOrder = append(p.sessionCookieOrder[:i], p.sessionCookieOrder[i+1:]...)
						break
					}
				}
			}
			continue
		}
		if _, exists := p.sessionCookies[name]; !exists {
			p.sessionCookieOrder = append(p.sessionCookieOrder, name)
		}
		p.sessionCookies[name] = value
	}
}

// parseSingleSetCookie 解析单条 Set-Cookie 头（宿主已按条拆分并过滤 CR/LF/控制字符，单条 ≤4 KiB）。
// 只取第一个分号前的 name=value，不解析逗号，因此 Expires=Thu, 01 Jan ... 中的逗号不会破坏值。
func parseSingleSetCookie(raw string) (name, value, attrsLower string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", "", false
	}
	segs := strings.Split(raw, ";")
	seg := strings.TrimSpace(segs[0])
	k, v, found := strings.Cut(seg, "=")
	if !found {
		return "", "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" || !isValidCookieName(k) {
		return "", "", "", false
	}
	v = strings.TrimSpace(v)
	// 防御：分号后属性已被分离，值内不应再含分号或控制字符。
	if strings.ContainsAny(v, ";\x00\r\n") {
		return "", "", "", false
	}
	attrs := strings.TrimSpace(strings.ToLower(strings.Join(segs[1:], ";")))
	return k, v, attrs, true
}

func isValidCookieName(k string) bool {
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c <= 0x20 || c >= 0x7f || strings.ContainsRune(`()<>@,;:\"/[]?={}`, rune(c)) {
			return false
		}
	}
	return true
}

// isSessionCookieDeletion 与上游 is_cookie_deletion 完全一致：
// 值为空，且包含 max-age=0 或 Expires 为 1970-01-01 00:00:00 GMT/+0000。
func isSessionCookieDeletion(value, attrsLower string) bool {
	if value != "" {
		return false
	}
	if strings.Contains(attrsLower, "max-age=0") {
		return true
	}
	for _, piece := range strings.Split(attrsLower, ";") {
		piece = strings.TrimSpace(piece)
		if strings.HasPrefix(piece, "expires=") {
			exp := strings.TrimSpace(piece[len("expires="):])
			return exp == "thu, 01 jan 1970 00:00:00 gmt" || exp == "thu, 01 jan 1970 00:00:00 +0000"
		}
	}
	return false
}

// safeRedirectLocationForLog 输出用于错误提示的跳转目标：保留 scheme/host/path，
// 剥离 query 与 fragment 以防 passkey/token 等参数落入历史、通知或 UI；再叠加 Cookie 敏感值脱敏。
func safeRedirectLocationForLog(raw, cookie string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[已隐藏非法跳转地址]"
	}
	if u.User != nil {
		u.User = nil
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return redactSensitiveText(u.String(), cookie)
}
