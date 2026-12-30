package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	coverhistory "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/history"
)

const maxProxyBodyBytes = 4 << 20

func writeJSONEnvelope(w http.ResponseWriter, status int, success bool, message string, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": success, "message": message, "data": data,
	})
}

func writeJSONOK(w http.ResponseWriter, data any, message string) {
	writeJSONEnvelope(w, http.StatusOK, true, message, data)
}

func writeJSONError(w http.ResponseWriter, status int, err error) {
	writeJSONEnvelope(w, status, false, err.Error(), nil)
}

func writeBinary(w http.ResponseWriter, data []byte, contentType string) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func decodeJSONBody(r *http.Request, dst any) error {
	body := http.MaxBytesReader(nil, r.Body, maxProxyBodyBytes)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		return fmt.Errorf("读取请求体失败: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("请求体 JSON 格式不正确: %w", err)
	}
	return nil
}

func decodeJSONBytes(raw []byte, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("请求体 JSON 格式不正确: %w", err)
	}
	return nil
}

func (p *Plugin) coversRoot() (string, error) {
	dataDir, _ := p.dataPaths()
	if dataDir == "" {
		return "", errors.New("插件数据目录未初始化")
	}
	return filepath.Join(dataDir, "covers"), nil
}

func (p *Plugin) openHistory() (*coverhistory.Store, error) {
	root, err := p.coversRoot()
	if err != nil {
		return nil, err
	}
	return coverhistory.Open(root)
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch clean {
	case "/ping":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		writeJSONOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case "/config":
		p.proxyConfig(w, r)
	case "/state":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyState(w, r)
	case "/targets":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyTargets(w, r)
	case "/libraries":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyLibraries(w, r)
	case "/inventory":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyInventory(w, r)
	case "/sample":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxySample(w, r)
	case "/preview":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
			return
		}
		p.proxyPreview(w, r)
	case "/preview_status":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyPreviewStatus(w, r)
	case "/preview_image":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyPreviewImage(w, r)
	case "/generate":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
			return
		}
		p.proxyGenerate(w, r)
	case "/history":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyHistory(w, r)
	case "/history_image":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET"))
			return
		}
		p.proxyHistoryImage(w, r)
	case "/history_delete":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
			return
		}
		p.proxyHistoryDelete(w, r)
	case "/history_apply":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 POST"))
			return
		}
		p.proxyHistoryApply(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, errors.New("未知路径"))
	}
}

func (p *Plugin) proxyConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSONOK(w, p.configMap(), "ok")
	case http.MethodPost, http.MethodPut:
		var raw map[string]any
		if err := decodeJSONBody(r, &raw); err != nil {
			writeJSONError(w, http.StatusBadRequest, err)
			return
		}
		if err := p.saveConfig(r.Context(), raw); err != nil {
			writeJSONError(w, http.StatusBadRequest, err)
			return
		}
		writeJSONOK(w, p.configMap(), "配置已保存并生效")
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, errors.New("仅支持 GET/POST"))
	}
}

func (p *Plugin) proxyState(w http.ResponseWriter, r *http.Request) {
	data, err := p.apiState(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, data, "ok")
}

func (p *Plugin) proxyTargets(w http.ResponseWriter, r *http.Request) {
	data, err := p.apiTargets(r.Context(), r.URL.Query().Get("servers"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, data, "ok")
}

func (p *Plugin) proxyLibraries(w http.ResponseWriter, r *http.Request) {
	data, err := p.apiLibraries(r.Context(), r.URL.Query().Get("server_id"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, data, "ok")
}

func (p *Plugin) proxyInventory(w http.ResponseWriter, r *http.Request) {
	data, err := p.apiInventory(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, data, "ok")
}

func (p *Plugin) proxySample(w http.ResponseWriter, r *http.Request) {
	data, mimeType, err := p.sampleImage(r.Context(), r.URL.Query().Get("style"), r.URL.Query().Get("variant"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeBinary(w, data, mimeType)
}

func (p *Plugin) proxyPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config map[string]any `json:"config"`
		Async  bool           `json:"async"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	merged := p.configMap()
	for k, v := range body.Config {
		merged[k] = v
	}
	cfg, warnings := parseConfig(merged)
	for _, wmsg := range warnings {
		pluginsdk.LogWarn(logTag+"预览配置解析告警", map[string]any{"warning": wmsg})
	}
	id, err := p.preview.start(func(ctx context.Context) (*previewResult, error) {
		return p.renderPreview(ctx, cfg)
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	if body.Async {
		writeJSONOK(w, map[string]any{"status": "rendering", "preview_id": id}, "ok")
		return
	}
	if err := p.preview.waitContext(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	complete, width, height, mimeType, err := p.preview.status(id)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	if !complete {
		writeJSONOK(w, map[string]any{"status": "rendering", "preview_id": id}, "ok")
		return
	}
	writeJSONOK(w, map[string]any{"status": "complete", "preview_id": id, "width": width, "height": height, "mime": mimeType}, "ok")
}

func (p *Plugin) proxyPreviewStatus(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, errors.New("缺少预览标识"))
		return
	}
	complete, width, height, mimeType, err := p.preview.status(id)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	if !complete {
		writeJSONOK(w, map[string]any{"status": "rendering", "preview_id": id}, "ok")
		return
	}
	writeJSONOK(w, map[string]any{"status": "complete", "preview_id": id, "width": width, "height": height, "mime": mimeType}, "ok")
}

func (p *Plugin) proxyPreviewImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, errors.New("缺少预览标识"))
		return
	}
	data, mimeType, err := p.preview.image(id)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeBinary(w, data, mimeType)
}

func (p *Plugin) proxyGenerate(w http.ResponseWriter, r *http.Request) {
	summary, err := p.runGeneration(r.Context(), "manual", nil)
	if err != nil {
		writeJSONEnvelope(w, http.StatusBadGateway, false, err.Error(), summary)
		return
	}
	message := summaryMessage(summary)
	writeJSONOK(w, summary, message)
}

func summaryMessage(s *generationSummary) string {
	if s == nil {
		return "生成已结束"
	}
	if s.Status == "skipped" {
		switch s.Reason {
		case "no_servers_selected":
			return "未选择媒体服务器"
		case "no_libraries":
			return "没有可处理的媒体库"
		default:
			return "已跳过生成"
		}
	}
	return fmt.Sprintf("生成完成：媒体库 %d，生成 %d（上传 %d / 预览 %d），跳过 %d，失败 %d",
		s.LibraryCount, s.GeneratedCount, s.UpdatedCount, s.PreviewCount, s.UnchangedCount, s.ErrorCount)
}

func (p *Plugin) proxyHistory(w http.ResponseWriter, r *http.Request) {
	data, err := p.apiHistory(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, data, "ok")
}

func (p *Plugin) proxyHistoryImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	thumbnail := r.URL.Query().Get("thumbnail") == "1"
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, errors.New("缺少历史封面标识"))
		return
	}
	hist, err := p.openHistory()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	row, data, err := hist.Read(id, thumbnail)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err)
		return
	}
	mimeType := "image/jpeg"
	if !thumbnail {
		mimeType = historyMime(row.Suffix)
	}
	writeBinary(w, data, mimeType)
}

func historyMime(suffix string) string {
	switch strings.ToLower(strings.TrimSpace(suffix)) {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

func (p *Plugin) proxyHistoryDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	if len(body.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, errors.New("请选择要清理的历史封面"))
		return
	}
	hist, err := p.openHistory()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	deleted, err := hist.Delete(body.IDs)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, map[string]any{"deleted": deleted}, "历史封面已清理")
}

func (p *Plugin) proxyHistoryApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	if err := p.applyHistory(r.Context(), strings.TrimSpace(body.ID)); err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSONOK(w, map[string]any{"applied": true}, "封面已重新应用")
}

func (p *Plugin) applyHistory(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("缺少历史封面标识")
	}
	hist, err := p.openHistory()
	if err != nil {
		return err
	}
	row, data, err := hist.Read(id, false)
	if err != nil {
		return err
	}
	api := p.hostAPI()
	if api == nil {
		return errors.New("宿主尚未就绪")
	}
	if !p.supportsArtworkWrite() {
		return errors.New("当前宿主不支持媒体库主封面上传桥接")
	}
	servers, err := api.ListMediaServers(ctx)
	if err != nil {
		return fmt.Errorf("读取媒体服务器列表失败: %w", err)
	}
	found := false
	for _, s := range servers {
		t := strings.ToLower(strings.TrimSpace(s.Type))
		if s.ID == row.ServerID && s.Enabled && (t == "emby" || t == "jellyfin") {
			found = true
			break
		}
	}
	if !found {
		return errors.New("媒体服务器已停用或删除")
	}
	libs, err := api.ListMediaServerLibraries(ctx, row.ServerID)
	if err != nil {
		return fmt.Errorf("读取媒体库列表失败: %w", err)
	}
	foundLib := false
	for _, lib := range libs {
		if lib.ID == row.LibraryID {
			foundLib = true
			break
		}
	}
	if !foundLib {
		return errors.New("媒体库已删除")
	}
	resp, err := api.SetMediaServerLibraryPrimaryImage(ctx, row.ServerID, row.LibraryID, data, historyMime(row.Suffix))
	if err != nil {
		return fmt.Errorf("上传媒体库主封面失败: %w", err)
	}
	if resp != nil && !resp.Success {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "宿主未接受封面"
		}
		return fmt.Errorf("上传媒体库主封面失败: %s", msg)
	}
	if err := hist.Applied(id); err != nil {
		pluginsdk.LogWarn(logTag+"更新历史封面状态失败", map[string]any{"error": err.Error()})
	}
	if state := p.state; state != nil {
		// 上游 context.items.record 用历史行的结果覆盖该库最新记录（row 已移除 output_path）。
		rec := coverRecord{
			Status: "updated", SHA256: row.SHA256, Bytes: int64(len(data)),
			SourceImages: row.SourceImages, ItemCount: row.ItemCount,
			Name: row.Name, Style: row.Style, Format: row.Format, Resolution: row.Resolution,
			UpdatedAt: p.now().UTC().Format(time.RFC3339),
		}
		if err := state.Set(row.ServerID, row.LibraryID, rec); err != nil {
			pluginsdk.LogWarn(logTag+"更新封面状态失败", map[string]any{"error": err.Error()})
		}
	}
	return nil
}

func (p *Plugin) apiState(ctx context.Context) (map[string]any, error) {
	cfg := p.configMap()
	data := map[string]any{"config": cfg}
	if api := p.hostAPI(); api != nil && p.supportsMediaBridge() {
		if servers, err := api.ListMediaServers(ctx); err == nil {
			data["servers"] = servers
		}
	}
	return data, nil
}

func (p *Plugin) apiTargets(ctx context.Context, serversQuery string) (map[string]any, error) {
	api := p.hostAPI()
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	if !p.supportsMediaBridge() {
		return nil, errors.New("当前宿主不支持媒体库素材读取桥接（需要 Neo v1.0.18+）")
	}
	if strings.TrimSpace(serversQuery) == "" {
		serversQuery = "[]"
	}
	var requested []string
	if err := json.Unmarshal([]byte(serversQuery), &requested); err != nil || len(requested) > 100 {
		return nil, errors.New("媒体服务器选择无效")
	}
	wanted := map[string]bool{}
	for _, s := range requested {
		wanted[strings.TrimSpace(s)] = true
	}
	servers, err := api.ListMediaServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取媒体服务器列表失败: %w", err)
	}
	enabled := make([]pluginsdk.MediaServerSummary, 0, len(servers))
	for _, s := range servers {
		t := strings.ToLower(strings.TrimSpace(s.Type))
		if !s.Enabled || (t != "emby" && t != "jellyfin") {
			continue
		}
		enabled = append(enabled, s)
	}
	serverItems := make([]map[string]any, 0, len(enabled))
	for _, s := range enabled {
		serverItems = append(serverItems, map[string]any{"value": s.ID, "title": s.Name, "type": s.Type})
	}
	libraries := make([]map[string]any, 0)
	errorsOut := make([]string, 0)
	for _, s := range enabled {
		if !wanted[s.ID] {
			continue
		}
		libs, err := api.ListMediaServerLibraries(ctx, s.ID)
		if err != nil {
			errorsOut = append(errorsOut, fmt.Sprintf("%s：媒体库读取失败，请检查连接后重试", s.Name))
			continue
		}
		for _, lib := range libs {
			pair, _ := json.Marshal([]string{s.ID, lib.ID})
			libraries = append(libraries, map[string]any{
				"value": string(pair), "title": s.Name + "：" + lib.Name,
			})
		}
	}
	return map[string]any{"servers": serverItems, "libraries": libraries, "errors": errorsOut}, nil
}

func (p *Plugin) apiLibraries(ctx context.Context, serverID string) (map[string]any, error) {
	api := p.hostAPI()
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return nil, errors.New("缺少媒体服务器标识")
	}
	libs, err := api.ListMediaServerLibraries(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"server_id": serverID, "items": libs}, nil
}

func (p *Plugin) apiInventory(ctx context.Context) (map[string]any, error) {
	api := p.hostAPI()
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	servers, err := api.ListMediaServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取媒体服务器列表失败: %w", err)
	}
	cfg := p.currentConfig()
	serverID := ""
	if len(cfg.SelectedServers) > 0 {
		serverID = cfg.SelectedServers[0]
	} else if len(servers) > 0 {
		serverID = servers[0].ID
	}
	libs := []pluginsdk.MediaServerLibrary{}
	if serverID != "" {
		if got, err := api.ListMediaServerLibraries(ctx, serverID); err == nil {
			libs = got
		}
	}
	historyItems := []any{}
	if hist, err := p.openHistory(); err == nil {
		if listing, err := hist.Listing(100, cfg.CoversHistoryLimitPerLibrary); err == nil && listing != nil {
			historyItems = make([]any, 0, len(listing.Items))
			for _, row := range listing.Items {
				historyItems = append(historyItems, row)
			}
		}
	}
	return map[string]any{
		"servers": servers, "libraries": libs, "config": p.configMap(), "history": historyItems,
	}, nil
}

type historyAPIItem struct {
	coverhistory.Row
	ServerName string `json:"server_name"`
}

func (p *Plugin) apiHistory(ctx context.Context) (map[string]any, error) {
	hist, err := p.openHistory()
	if err != nil {
		return nil, err
	}
	cfg := p.currentConfig()
	listing, err := hist.Listing(cfg.CoversPageHistoryLimit, cfg.CoversHistoryLimitPerLibrary)
	if err != nil {
		return nil, err
	}
	if listing == nil {
		listing = &coverhistory.Listing{Items: []coverhistory.Row{}, Counts: coverhistory.Counts{}}
	}
	names := map[string]string{}
	if api := p.hostAPI(); api != nil {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if servers, err := api.ListMediaServers(sctx); err == nil {
			for _, s := range servers {
				names[s.ID] = s.Name
			}
		}
		cancel()
	}
	items := make([]historyAPIItem, 0, len(listing.Items))
	for _, row := range listing.Items {
		name := names[row.ServerID]
		if name == "" {
			name = row.ServerID
		}
		items = append(items, historyAPIItem{Row: row, ServerName: name})
	}
	return map[string]any{
		"items": items, "limit": listing.Limit, "total": listing.Total, "counts": listing.Counts,
	}, nil
}

// HandleAction 支持声明式 UI 回退与动作路由（/generate 等）；二进制接口仅走代理。
func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	action := "/" + strings.TrimLeft(strings.TrimSpace(req.Action), "/")
	query := func(k string) string {
		if req.Query == nil {
			return ""
		}
		return req.Query[k]
	}
	switch action {
	case "/ping":
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case "/config":
		if req.Method == http.MethodGet {
			return pluginsdk.OK(p.configMap(), "ok")
		}
		if req.Method != http.MethodPost && req.Method != http.MethodPut {
			return pluginsdk.Fail("仅支持 GET/POST")
		}
		var raw map[string]any
		if err := decodeJSONBytes(req.Body, &raw); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if err := p.saveConfig(ctx, raw); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(p.configMap(), "配置已保存并生效")
	case "/state":
		data, err := p.apiState(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "ok")
	case "/targets":
		data, err := p.apiTargets(ctx, query("servers"))
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "ok")
	case "/libraries":
		data, err := p.apiLibraries(ctx, query("server_id"))
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "ok")
	case "/inventory":
		data, err := p.apiInventory(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "ok")
	case "/history":
		data, err := p.apiHistory(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "ok")
	case "/history_delete":
		var body struct {
			IDs []string `json:"ids"`
		}
		if err := decodeJSONBytes(req.Body, &body); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if len(body.IDs) == 0 {
			return pluginsdk.Fail("请选择要清理的历史封面")
		}
		hist, err := p.openHistory()
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		deleted, err := hist.Delete(body.IDs)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"deleted": deleted}, "历史封面已清理")
	case "/history_apply":
		var body struct {
			ID string `json:"id"`
		}
		if err := decodeJSONBytes(req.Body, &body); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if err := p.applyHistory(ctx, strings.TrimSpace(body.ID)); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"applied": true}, "封面已重新应用")
	case "/preview":
		var body struct {
			Config map[string]any `json:"config"`
			Async  bool           `json:"async"`
		}
		if err := decodeJSONBytes(req.Body, &body); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		merged := p.configMap()
		for k, v := range body.Config {
			merged[k] = v
		}
		cfg, _ := parseConfig(merged)
		id, err := p.preview.start(func(rctx context.Context) (*previewResult, error) {
			return p.renderPreview(rctx, cfg)
		})
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if body.Async {
			return pluginsdk.OK(map[string]any{"status": "rendering", "preview_id": id}, "ok")
		}
		if err := p.preview.waitContext(ctx, id); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		complete, width, height, mimeType, err := p.preview.status(id)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if !complete {
			return pluginsdk.OK(map[string]any{"status": "rendering", "preview_id": id}, "ok")
		}
		return pluginsdk.OK(map[string]any{"status": "complete", "preview_id": id, "width": width, "height": height, "mime": mimeType}, "ok")
	case "/preview_status":
		id := strings.TrimSpace(query("id"))
		if id == "" {
			return pluginsdk.Fail("缺少预览标识")
		}
		complete, width, height, mimeType, err := p.preview.status(id)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if !complete {
			return pluginsdk.OK(map[string]any{"status": "rendering", "preview_id": id}, "ok")
		}
		return pluginsdk.OK(map[string]any{"status": "complete", "preview_id": id, "width": width, "height": height, "mime": mimeType}, "ok")
	case "/generate":
		summary, err := p.runGeneration(ctx, "manual", nil)
		if err != nil {
			return pluginsdk.Fail(err.Error(), summary)
		}
		return pluginsdk.OK(summary, summaryMessage(summary))
	default:
		return pluginsdk.Fail("封面生成插件页面操作不存在")
	}
}

// 以下辅助函数保留给测试/诊断使用，避免未使用导入告警。
func parseHistoryLimit(v string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	return n
}

func mimeByFilename(name string) string {
	t := mime.TypeByExtension(filepath.Ext(name))
	if t == "" {
		return "application/octet-stream"
	}
	return t
}
