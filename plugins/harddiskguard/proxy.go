package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// maxProxyBodyBytes 限制 iframe 经宿主透明代理提交的请求体大小；配置保存远小于该值。
const maxProxyBodyBytes = 4 << 20

var _ pluginsdk.HTTPProxyPlugin = (*Plugin)(nil)

// ServeProxyHTTP 处理宿主 http_proxy 透传的 iframe 请求（/_proxy 前缀已由宿主剥离）。
// 只放行展示/配置所需动作，写动作强制 POST，随后复用统一动作分发，避免代理与动作语义漂移。
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !proxyPathKnown(clean) {
		writeProxyJSON(w, http.StatusNotFound, pluginsdk.APIResponse{
			Success: false,
			Message: "未知路径",
		})
		return
	}
	if !proxyMethodAllowed(clean, method) {
		writeProxyJSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{
			Success: false,
			Message: "不支持的请求方法或路径",
		})
		return
	}
	if method == http.MethodPost {
		pluginsdk.LogInfo("HardDiskGuard 代理请求", map[string]any{"path": clean})
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxProxyBodyBytes+1))
	if err != nil {
		writeProxyJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "读取请求失败"})
		return
	}
	if len(body) > maxProxyBodyBytes {
		writeProxyJSON(w, http.StatusRequestEntityTooLarge, pluginsdk.APIResponse{Success: false, Message: "请求体过大"})
		return
	}
	query := map[string]string{}
	for key, values := range r.URL.Query() {
		if len(values) > 0 {
			query[key] = values[0]
		}
	}
	res := p.HandleAction(r.Context(), &pluginsdk.ActionRequest{
		Method: method,
		Action: clean,
		Query:  query,
		Body:   body,
	})
	if res == nil {
		writeProxyJSON(w, http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "插件无响应"})
		return
	}
	status := res.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	contentType := strings.TrimSpace(res.ContentType)
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if len(res.Body) > 0 {
		_, _ = w.Write(res.Body)
	}
}

func proxyPathKnown(clean string) bool {
	switch clean {
	case "/state", "/page", "/status", "/meta", "/config", "/browse_dirs", "/local-folders",
		"/run", "/scan", "/clear", "/clear_history", "/cleanup_history", "/force_cleanup", "/cleanup_force", "/restore_config":
		return true
	default:
		return false
	}
}

// proxyMethodAllowed 只允许 iframe 需要的读取路径与写动作：
// 读动作仅 GET；目录浏览兼容 GET（查询参数）与 POST；所有副作用动作必须 POST。
func proxyMethodAllowed(clean, method string) bool {
	switch clean {
	case "/state", "/page", "/status", "/meta":
		return method == http.MethodGet
	case "/config":
		return method == http.MethodGet || method == http.MethodPost
	case "/browse_dirs", "/local-folders":
		return method == http.MethodGet || method == http.MethodPost
	case "/run", "/scan", "/clear", "/clear_history", "/cleanup_history", "/force_cleanup", "/cleanup_force", "/restore_config":
		return method == http.MethodPost
	default:
		return false
	}
}

func writeProxyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
