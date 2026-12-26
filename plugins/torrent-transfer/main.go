package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/webui"
)

const (
	kvHistoryKey      = "history"
	kvPendingRemovals = "pending_removals"
	maxHistory        = 350
	maxTorrentBytes   = 10 << 20
)

type Config struct {
	Enabled            bool   `json:"enabled"`
	Notify             bool   `json:"notify"`
	OnlyOnce           bool   `json:"onlyonce"`
	Cron               string `json:"cron"`
	FromDownloader     string `json:"from_downloader"`
	ToDownloader       string `json:"to_downloader"`
	FromType           string `json:"from_type"` // legacy fallback
	ToType             string `json:"to_type"`   // legacy fallback
	FromHost           string `json:"from_host"` // legacy fallback
	ToHost             string `json:"to_host"`   // legacy fallback
	FromUser           string `json:"from_user"` // legacy fallback
	FromPass           string `json:"from_pass"` // legacy fallback
	ToUser             string `json:"to_user"`   // legacy fallback
	ToPass             string `json:"to_pass"`   // legacy fallback
	FromTorrentPath    string `json:"fromtorrentpath"`
	FromPath           string `json:"frompath"`
	ToPath             string `json:"topath"`
	IncludeLabels      string `json:"includelabels"`
	IncludeCategory    string `json:"includecategory"`
	NoLabels           string `json:"nolabels"`
	TransferEmptyLabel bool   `json:"transferemptylabel"`
	AddTorrentTags     string `json:"add_torrent_tags"`
	AutoStart          bool   `json:"autostart"`
	SkipVerify         bool   `json:"skipverify"`
	DeleteSource       bool   `json:"deletesource"`
	DeleteDuplicate    bool   `json:"deleteduplicate"`
	RemainOldCat       bool   `json:"remainoldcat"`
	RemainOldTag       bool   `json:"remainoldtag"`
	NoPaths            string `json:"nopaths"`
}

type pendingRemoval struct {
	Hash             string `json:"hash"`
	Name             string `json:"name"`
	SourceDownloader string `json:"source_downloader"`
	TargetDownloader string `json:"target_downloader"`
	AutoStart        bool   `json:"auto_start"`
	CreatedAt        string `json:"created_at"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Name   string `json:"name"`
	Hash   string `json:"hash"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type Plugin struct {
	mu              sync.RWMutex
	runMu           sync.Mutex
	host            *pluginsdk.HostClient
	cfg             Config
	history         []HistoryItem
	lastRun         string
	pendingRemovals map[string]pendingRemoval
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		pendingRemovals: map[string]pendingRemoval{},
		cfg: Config{
			Enabled:            false,
			Notify:             false,
			Cron:               "0 2 * * *",
			FromType:           "qbittorrent",
			ToType:             "transmission",
			FromTorrentPath:    "/BT_backup",
			IncludeLabels:      "",
			NoLabels:           "MOVIEPILOT",
			TransferEmptyLabel: false,
			AddTorrentTags:     "转移做种",
			AutoStart:          false,
			SkipVerify:         false,
			DeleteSource:       false,
			DeleteDuplicate:    false,
		},
	}
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "TorrentTransfer",
		StorageNamespace: "TorrentTransfer",
		Name:             "自动转移做种",
		Version:          "1.0.16",
		Binary:           "torrenttransfer",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	p.cfg.OnlyOnce = webui.AsBool(m, "onlyonce", p.cfg.OnlyOnce)
	p.cfg.FromDownloader = strings.TrimSpace(webui.AsString(m, "from_downloader", p.cfg.FromDownloader))
	p.cfg.ToDownloader = strings.TrimSpace(webui.AsString(m, "to_downloader", p.cfg.ToDownloader))
	if c := strings.TrimSpace(webui.AsString(m, "cron", "")); c != "" {
		p.cfg.Cron = c
	}
	if v := strings.TrimSpace(webui.AsString(m, "from_type", "")); v != "" {
		p.cfg.FromType = v
	}
	p.cfg.FromHost = strings.TrimSpace(webui.AsString(m, "from_host", p.cfg.FromHost))
	p.cfg.FromUser = strings.TrimSpace(webui.AsString(m, "from_user", p.cfg.FromUser))
	p.cfg.FromPass = strings.TrimSpace(webui.AsString(m, "from_pass", p.cfg.FromPass))
	if v := strings.TrimSpace(webui.AsString(m, "to_type", "")); v != "" {
		p.cfg.ToType = v
	}
	p.cfg.ToHost = strings.TrimSpace(webui.AsString(m, "to_host", p.cfg.ToHost))
	p.cfg.ToUser = strings.TrimSpace(webui.AsString(m, "to_user", p.cfg.ToUser))
	p.cfg.ToPass = strings.TrimSpace(webui.AsString(m, "to_pass", p.cfg.ToPass))
	if v := strings.TrimSpace(webui.AsString(m, "fromtorrentpath", "")); v != "" {
		p.cfg.FromTorrentPath = v
	}
	p.cfg.FromPath = strings.TrimSpace(webui.AsString(m, "frompath", p.cfg.FromPath))
	p.cfg.ToPath = strings.TrimSpace(webui.AsString(m, "topath", p.cfg.ToPath))
	p.cfg.IncludeLabels = strings.TrimSpace(webui.AsString(m, "includelabels", p.cfg.IncludeLabels))
	p.cfg.IncludeCategory = strings.TrimSpace(webui.AsString(m, "includecategory", p.cfg.IncludeCategory))
	p.cfg.NoLabels = strings.TrimSpace(webui.AsString(m, "nolabels", p.cfg.NoLabels))
	p.cfg.TransferEmptyLabel = webui.AsBool(m, "transferemptylabel", p.cfg.TransferEmptyLabel)
	p.cfg.AddTorrentTags = strings.TrimSpace(webui.AsString(m, "add_torrent_tags", p.cfg.AddTorrentTags))
	p.cfg.AutoStart = webui.AsBool(m, "autostart", p.cfg.AutoStart)
	p.cfg.SkipVerify = webui.AsBool(m, "skipverify", p.cfg.SkipVerify)
	p.cfg.DeleteSource = webui.AsBool(m, "deletesource", p.cfg.DeleteSource)
	p.cfg.DeleteDuplicate = webui.AsBool(m, "deleteduplicate", p.cfg.DeleteDuplicate)
	p.cfg.RemainOldCat = webui.AsBool(m, "remainoldcat", p.cfg.RemainOldCat)
	p.cfg.RemainOldTag = webui.AsBool(m, "remainoldtag", p.cfg.RemainOldTag)
	p.cfg.NoPaths = strings.TrimSpace(webui.AsString(m, "nopaths", p.cfg.NoPaths))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":            p.cfg.Enabled,
		"notify":             p.cfg.Notify,
		"onlyonce":           p.cfg.OnlyOnce,
		"cron":               p.cfg.Cron,
		"from_downloader":    p.cfg.FromDownloader,
		"to_downloader":      p.cfg.ToDownloader,
		"from_type":          p.cfg.FromType,
		"from_host":          p.cfg.FromHost,
		"from_user":          p.cfg.FromUser,
		"from_pass":          p.cfg.FromPass,
		"to_type":            p.cfg.ToType,
		"to_host":            p.cfg.ToHost,
		"to_user":            p.cfg.ToUser,
		"to_pass":            p.cfg.ToPass,
		"fromtorrentpath":    p.cfg.FromTorrentPath,
		"frompath":           p.cfg.FromPath,
		"topath":             p.cfg.ToPath,
		"includelabels":      p.cfg.IncludeLabels,
		"includecategory":    p.cfg.IncludeCategory,
		"nolabels":           p.cfg.NoLabels,
		"transferemptylabel": p.cfg.TransferEmptyLabel,
		"add_torrent_tags":   p.cfg.AddTorrentTags,
		"autostart":          p.cfg.AutoStart,
		"skipverify":         p.cfg.SkipVerify,
		"deletesource":       p.cfg.DeleteSource,
		"deleteduplicate":    p.cfg.DeleteDuplicate,
		"remainoldcat":       p.cfg.RemainOldCat,
		"remainoldtag":       p.cfg.RemainOldTag,
		"nopaths":            p.cfg.NoPaths,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "TorrentTransferJob", Name: "定时转移做种任务", Expr: p.cfg.Cron, Action: "/run"},
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	crons := p.cronJobsLocked()
	p.mu.Unlock()
	if host != nil {
		var saved []HistoryItem
		if found, err := host.KVGet(ctx, kvHistoryKey, &saved); err == nil && found {
			p.mu.Lock()
			p.history = saved
			p.mu.Unlock()
		}
		var pending map[string]pendingRemoval
		if found, err := host.KVGet(ctx, kvPendingRemovals, &pending); err == nil && found && pending != nil {
			p.mu.Lock()
			p.pendingRemovals = pending
			p.mu.Unlock()
		}
	}
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: crons}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	if !p.cfg.Enabled {
		return false, nil, nil
	}
	return true, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.runTransfer(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.runTransfer(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/state":
		return pluginsdk.OK(p.panelStateData())
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfig(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			p.mu.RLock()
			m := p.configMapLocked()
			p.mu.RUnlock()
			return pluginsdk.OK(m, "配置已保存并生效")
		}
		p.mu.RLock()
		m := p.configMapLocked()
		p.mu.RUnlock()
		return pluginsdk.OK(m)
	case "/clear":
		p.clearHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录")
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.mu.Lock()
	oldCfg := p.cfg
	p.applyConfigMap(body)
	if sameDownloader(p.cfg) {
		p.cfg = oldCfg
		p.mu.Unlock()
		return fmt.Errorf("源下载器与目标下载器不能是同一实例")
	}
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()
	if host != nil {
		if err := host.ConfigSave(ctx, cfgMap); err != nil {
			p.mu.Lock()
			p.cfg = oldCfg
			p.mu.Unlock()
			return err
		}
	}
	p.mu.RLock()
	onlyOnce := p.cfg.OnlyOnce
	p.mu.RUnlock()
	if onlyOnce {
		go func() {
			runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			_, _ = p.runTransfer(runCtx)
			p.mu.Lock()
			p.cfg.OnlyOnce = false
			p.mu.Unlock()
			if host != nil {
				p.mu.RLock()
				m := p.configMapLocked()
				p.mu.RUnlock()
				_ = host.ConfigSave(runCtx, m)
			}
		}()
	}
	return nil
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		p.serveState(w)
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runTransfer(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空历史")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) clearHistory(ctx context.Context) {
	p.mu.Lock()
	p.history = nil
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, []HistoryItem{})
	}
}

func (p *Plugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	return p.buildPanelState().ToUISchema(), nil
}

func (p *Plugin) panelStateData() map[string]any {
	st := p.buildPanelState()
	opts := downloaderOptions(p.host)
	for i := range st.Fields {
		if st.Fields[i].Key == "from_downloader" || st.Fields[i].Key == "to_downloader" {
			st.Fields[i].Options = opts
		}
	}
	return map[string]any{
		"plugin_id":          st.PluginID,
		"title":              st.Title,
		"version":            st.Version,
		"enabled":            st.Enabled,
		"config":             st.Config,
		"fields":             st.Fields,
		"history":            st.History,
		"history_columns":    st.HistoryColumns,
		"downloader_options": downloaderOptions(p.host),
	}
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	webui.WriteOK(w, p.panelStateData(), "ok")
}

func downloaderOptions(host *pluginsdk.HostClient) []webui.SelectOption {
	if host == nil {
		return nil
	}
	list, err := host.ListDownloaders(context.Background())
	if err != nil {
		return nil
	}
	out := make([]webui.SelectOption, 0, len(list))
	for _, d := range list {
		label := d.Name
		if label == "" {
			label = d.Type
		}
		out = append(out, webui.SelectOption{Label: label, Value: d.Name})
	}
	return out
}

func (p *Plugin) buildPanelState() webui.PanelState {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"name":   h.Name,
			"hash":   h.Hash,
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "TorrentTransfer",
		Title:    "自动转移做种",
		Subtitle: "复用宿主下载器配置：从源下载器筛选已完成保种任务，经宿主转种至目标下载器继续做种",
		Version:  "1.0.16",
		Enabled:  cfg.Enabled,
		CanRun:   true,
		KPIs: []webui.KPI{
			{Label: "历史转移数", Value: len(hist)},
			{Label: "种子备份目录", Value: cfg.FromTorrentPath},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送通知", Type: "boolean", Default: false},
			{Key: "transferemptylabel", Label: "转移无标签种子", Type: "boolean", Default: false},
			{Key: "onlyonce", Label: "立即运行一次", Type: "boolean", Default: false},
			{Key: "cron", Label: "执行周期", Type: "text", Default: "0 2 * * *"},
			{Key: "add_torrent_tags", Label: "添加种子标签", Type: "text", Default: "转移做种"},
			{Key: "includecategory", Label: "转移种子分类", Type: "text"},
			{Key: "nolabels", Label: "不转移种子标签", Type: "text"},
			{Key: "includelabels", Label: "转移种子标签", Type: "text", Default: ""},
			{Key: "from_downloader", Label: "源下载器", Type: "select", Default: "", Options: nil},
			{Key: "fromtorrentpath", Label: "源下载器种子文件路径", Type: "text", Default: "/BT_backup"},
			{Key: "frompath", Label: "源数据文件根路径", Type: "text"},
			{Key: "to_downloader", Label: "目的下载器", Type: "select", Default: "", Options: nil},
			{Key: "topath", Label: "目的数据文件根路径", Type: "text"},
			{Key: "nopaths", Label: "不转移数据文件目录", Type: "text", Full: true},
			{Key: "autostart", Label: "校验完成后自动开始", Type: "boolean", Default: false},
			{Key: "skipverify", Label: "跳过校验(仅QB有效)", Type: "boolean", Default: false},
			{Key: "deletesource", Label: "删除源种子", Type: "boolean", Default: false},
			{Key: "deleteduplicate", Label: "删除重复种子", Type: "boolean", Default: false},
			{Key: "remainoldcat", Label: "保留原分类", Type: "boolean", Default: false},
			{Key: "remainoldtag", Label: "保留原标签", Type: "boolean", Default: false},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "name", Label: "种子名称"},
			{Key: "hash", Label: "Hash"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

func (p *Plugin) runTransfer(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if strings.TrimSpace(cfg.FromDownloader) == "" || strings.TrimSpace(cfg.ToDownloader) == "" {
		return "", fmt.Errorf("请先选择源下载器与目的下载器")
	}

	var srcList, dstList []downloader.Torrent
	var fromDL, toDL interface {
		ListTorrents(context.Context) ([]downloader.Torrent, error)
		AddTorrent(context.Context, downloader.AddOptions) error
		DeleteTorrents(context.Context, []string, bool) error
	}
	if host != nil && cfg.FromDownloader != "" && cfg.ToDownloader != "" {
		if strings.EqualFold(cfg.FromDownloader, cfg.ToDownloader) {
			return "", fmt.Errorf("源下载器与目标下载器不能是同一实例")
		}
		snaps, serr := host.ListDownloaders(ctx)
		if serr != nil {
			return "", fmt.Errorf("获取宿主下载器失败: %w", serr)
		}
		var fromFound, toFound bool
		for _, snap := range snaps {
			switch {
			case snap.Name == cfg.FromDownloader:
				fromFound = true
				srcList = torrentsFromSnapshot(snap)
			case snap.Name == cfg.ToDownloader:
				toFound = true
				dstList = torrentsFromSnapshot(snap)
			}
		}
		if !fromFound {
			return "", fmt.Errorf("未找到源下载器: %s", cfg.FromDownloader)
		}
		if !toFound {
			return "", fmt.Errorf("未找到目标下载器: %s", cfg.ToDownloader)
		}
		if cfg.FromType == "" {
			for _, snap := range snaps {
				if snap.Name == cfg.FromDownloader {
					cfg.FromType = snap.Type
					break
				}
			}
		}
		if cfg.ToType == "" {
			for _, snap := range snaps {
				if snap.Name == cfg.ToDownloader {
					cfg.ToType = snap.Type
					break
				}
			}
		}
	} else {
		var err error
		fromDL, err = downloader.New(downloader.Config{Type: cfg.FromType, Host: cfg.FromHost, Username: cfg.FromUser, Password: cfg.FromPass})
		if err != nil {
			return "", fmt.Errorf("初始化源下载器失败: %w", err)
		}
		toDL, err = downloader.New(downloader.Config{Type: cfg.ToType, Host: cfg.ToHost, Username: cfg.ToUser, Password: cfg.ToPass})
		if err != nil {
			return "", fmt.Errorf("初始化目标下载器失败: %w", err)
		}
		srcList, err = fromDL.ListTorrents(ctx)
		if err != nil {
			return "", fmt.Errorf("获取源下载器种子失败: %w", err)
		}
		dstList, err = toDL.ListTorrents(ctx)
		if err != nil {
			return "", fmt.Errorf("获取目标下载器种子失败: %w", err)
		}
	}
	dstHashes := map[string]bool{}
	dstSeedStates := map[string]torrentState{}
	for _, t := range dstList {
		h := strings.ToLower(strings.TrimSpace(t.Hash))
		dstHashes[h] = true
		dstSeedStates[h] = torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
	}

	// V3 check_queue parity: only remove source after the target task is verified complete.
	removedPending, removedHashes := p.reconcilePendingRemovals(ctx, host, cfg, dstSeedStates, fromDL)

	incSet := toLowerSet(webui.SplitCSV(cfg.IncludeLabels))
	incCats := toLowerSet(webui.SplitCSV(cfg.IncludeCategory))
	noSet := toLowerSet(webui.SplitCSV(cfg.NoLabels))
	noPaths := webui.SplitLines(cfg.NoPaths)
	addTags := webui.SplitCSV(cfg.AddTorrentTags)
	mappings, mapErr := compilePathMappings(cfg.FromPath, cfg.ToPath)
	if mapErr != nil {
		return "", mapErr
	}
	useHostTransfer := host != nil && cfg.FromDownloader != "" && cfg.ToDownloader != ""

	transferred, dupRemoved, skippedExists, failed := 0, 0, 0, 0
	var detailRows [][]string
	for _, t := range srcList {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		st := torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
		if !st.readyToSeed() {
			continue
		}
		// V3 excluded(): brush/streaming sources are always outside the transfer workflow.
		if hasAnyTag(t.Tags, map[string]bool{"刷流": true}) {
			continue
		}
		if matchesExcludePath(t.SavePath, noPaths) {
			continue
		}
		if hasAnyTag(t.Tags, noSet) {
			continue
		}
		if len(incCats) > 0 && !incCats[strings.ToLower(strings.TrimSpace(t.Category))] {
			continue
		}
		if len(t.Tags) == 0 {
			if !cfg.TransferEmptyLabel || len(incSet) > 0 {
				continue
			}
		} else if len(incSet) > 0 && !hasAllTags(t.Tags, incSet) {
			continue
		}

		// Already in target downloader
		hashKey := strings.ToLower(strings.TrimSpace(t.Hash))
		if removedHashes[hashKey] {
			// Source was just removed by pending-verification reconciliation; the source snapshot is stale.
			continue
		}
		if dstHashes[hashKey] {
			target := dstSeedStates[hashKey]
			if target.readyToSeed() && cfg.DeleteDuplicate {
				if derr := p.deleteSourceOrHost(ctx, host, cfg, fromDL, t.Hash); derr == nil {
					dupRemoved++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "已去重删除源", Detail: "目标下载器已存在且完整"})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 去重删源", "目标下载器已存在且完整"})
				} else {
					failed++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "去重删源失败", Detail: derr.Error()})
				}
			} else if !target.readyToSeed() {
				// V3 skip_duplicate: incomplete target is skipped as waiting_target/target_error, not a hard failure.
				status := "目标未就绪"
				if target.errored {
					status = "目标异常"
				}
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: status, Detail: "目标下载器已存在，等待校验完成后处理"})
			}
			continue
		}

		hash := strings.ToLower(strings.TrimSpace(t.Hash))
		if !validTorrentHash(hash) {
			failed++
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "无效 torrent hash"})
			continue
		}

		// V3 paths: every mapping must match; otherwise fail this item rather than silently reusing an unmapped path.
		savePath := t.SavePath
		if len(mappings) > 0 {
			var matched *pathMapping
			for i := range mappings {
				if isUnderPath(savePath, mappings[i].From) {
					matched = &mappings[i]
					break
				}
			}
			if matched == nil {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "保存目录未命中路径映射: " + savePath})
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 失败", "保存目录未命中路径映射"})
				continue
			}
			savePath = applyPathMapping(savePath, *matched)
		}

		// V3 exports via host; direct-client fallback still needs the local .torrent file.
		var tBytes []byte
		if !useHostTransfer {
			tPath := filepath.Join(cfg.FromTorrentPath, hash+".torrent")
			fi, serr := os.Stat(tPath)
			if serr != nil || fi.Size() > maxTorrentBytes {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "种子文件不存在或超过大小限制"})
				continue
			}
			rb, rerr := os.ReadFile(tPath)
			if rerr != nil {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "未找到种子文件: " + tPath})
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 失败", "未找到 .torrent 文件"})
				continue
			}
			tBytes = rb
		}

		tags := addTags
		if cfg.RemainOldTag {
			tags = mergeTags(t.Tags, addTags)
		}
		category := ""
		if cfg.RemainOldCat {
			category = t.Category
		}
		alreadyExists, aerr := p.transferViaHostOrClient(ctx, host, cfg, toDL, downloader.AddOptions{
			TorrentBytes: tBytes,
			FileName:     hash + ".torrent",
			SavePath:     savePath,
			Category:     category,
			Tags:         tags,
			Paused:       !cfg.AutoStart,
			SkipChecking: cfg.SkipVerify,
		})
		if aerr != nil {
			failed++
			detailErr := redactErrorText(aerr.Error())
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移失败", Detail: detailErr})
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 转移失败", webui.MDCell(detailErr, 24)})
			continue
		}
		if alreadyExists {
			// V3 submit_one(): target already has the hash -> duplicate/skipped, never count as added or queue source removal.
			skippedExists++
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "目标已存在", Detail: "宿主回执已存在，跳过转移"})
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 已存在", "目标下载器已存在"})
			continue
		}

		dstHashes[hashKey] = true
		if cfg.SkipVerify {
			dstSeedStates[hashKey] = torrentState{progress: 1, state: "seeding"}
		} else {
			dstSeedStates[hashKey] = torrentState{progress: 0, state: "checking"}
		}
		transferred++
		detail := "已转移至目标下载器"
		if cfg.DeleteSource {
			// V3 queue(): keep the source until the target passes verification, then remove it.
			p.addPendingRemoval(ctx, pendingRemoval{
				Hash:             hash,
				Name:             t.Name,
				SourceDownloader: cfg.FromDownloader,
				TargetDownloader: cfg.ToDownloader,
				AutoStart:        cfg.AutoStart,
				CreatedAt:        time.Now().Format("2006-01-02 15:04:05"),
			})
			detail = "已转移，等待目标校验完成后删除源任务"
		}
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移成功", Detail: detail})
		detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "✅ 转移成功", webui.MDCell(detail, 24)})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.mu.Unlock()

	msg := fmt.Sprintf("转移做种完成：成功 %d 个，去重删源 %d 个，已存在跳过 %d 个，校验后删源 %d 个，失败 %d 个", transferred, dupRemoved, skippedExists, removedPending, failed)
	if cfg.Notify && host != nil && (transferred > 0 || dupRemoved > 0 || skippedExists > 0 || removedPending > 0 || failed > 0) {
		title := "🚚 自动转移做种完成"
		if failed > 0 {
			title = "⚠️ 自动转移做种完成（存在失败）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 成功转移", "♻️ 去重删源", "❌ 失败"},
			[][]string{{
				fmt.Sprintf("**%d 个**", transferred),
				fmt.Sprintf("%d 个", dupRemoved),
				fmt.Sprintf("%d 个", failed),
			}},
		))
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"种子名称", "动作", "详情"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		fromLabel := chooseDownloaderLabel(cfg.FromDownloader, cfg.FromType)
		toLabel := chooseDownloaderLabel(cfg.ToDownloader, cfg.ToType)
		sb.WriteString(fmt.Sprintf("\n⏰ %s · 方向 `%s → %s`", nowStr, fromLabel, toLabel))
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "下载器",
			Title: title,
			Text:  sb.String(),
		})
	}
	return msg, nil
}

func (p *Plugin) record(ctx context.Context, item HistoryItem) {
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	cp := append([]HistoryItem(nil), p.history...)
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, cp)
	}
}

func toLowerSet(items []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range items {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			m[k] = true
		}
	}
	return m
}

func hasAnyTag(tags []string, set map[string]bool) bool {
	for _, t := range tags {
		if set[strings.ToLower(strings.TrimSpace(t))] {
			return true
		}
	}
	return false
}

func hasAllTags(tags []string, set map[string]bool) bool {
	seen := toLowerSet(tags)
	for tag := range set {
		if !seen[tag] {
			return false
		}
	}
	return true
}

func mergeTags(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, t := range list {
			if s := strings.TrimSpace(t); s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func torrentsFromSnapshot(snap pluginsdk.DownloaderSnapshot) []downloader.Torrent {
	out := make([]downloader.Torrent, 0, len(snap.Torrents))
	for _, m := range snap.Torrents {
		out = append(out, downloader.Torrent{
			Hash:       toStringAny(m["hash"]),
			Name:       toStringAny(m["name"]),
			SavePath:   firstString(m, "save_path", "savePath", "download_dir"),
			State:      toStringAny(m["state"]),
			Progress:   percentAny(m["progress"]),
			Category:   toStringAny(m["category"]),
			Tags:       tagsAny(m["tags"]),
			AmountLeft: int64(floatAny(m["amount_left"])),
			Errored:    boolAny(m["errored"]),
		})
	}
	return out
}

func (p *Plugin) deleteSourceOrHost(ctx context.Context, host *pluginsdk.HostClient, cfg Config, fallback interface {
	DeleteTorrents(context.Context, []string, bool) error
}, hash string) error {
	if host != nil && cfg.FromDownloader != "" {
		ok, msg, err := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{Downloader: cfg.FromDownloader, Hash: hash, DeleteFiles: false})
		if err != nil {
			return err
		}
		if !ok {
			if msg == "" {
				msg = "宿主未删除种子"
			}
			return errors.New(msg)
		}
		return nil
	}
	if fallback == nil {
		return errors.New("缺少可用源下载器")
	}
	return fallback.DeleteTorrents(ctx, []string{hash}, false)
}

func toStringAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(toStringAny(m[k])); s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}
func tagsAny(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, toStringAny(e))
		}
		return out
	case string:
		return webui.SplitCSV(x)
	}
	return nil
}
func floatAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		var f float64
		_, _ = fmt.Sscanf(strings.TrimSpace(x), "%f", &f)
		return f
	}
	return 0
}

func boolAny(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		l := strings.ToLower(strings.TrimSpace(x))
		return l == "true" || l == "1" || l == "yes"
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

func percentAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		if x > 1 {
			return x / 100
		}
		return x
	case int:
		if x > 1 {
			return float64(x) / 100
		}
		return float64(x)
	case string:
		var f float64
		fmt.Sscanf(x, "%f", &f)
		if f > 1 {
			f /= 100
		}
		return f
	}
	return 0
}

type torrentState struct {
	progress   float64
	state      string
	amountLeft int64
	errored    bool
}

// V3 complete(): 100% progress, zero left, not errored, not checking, and not Transmission status 1/2.
func (s torrentState) readyToSeed() bool {
	state := strings.ToLower(strings.TrimSpace(s.state))
	return s.progress >= 0.999 && s.amountLeft == 0 && !s.errored &&
		state != "1" && state != "2" && state != "error" && state != "missingfiles" &&
		!strings.HasPrefix(state, "check")
}

// V3 excluded(): nopaths are directory prefixes (boundary-safe), not arbitrary substrings.
func matchesExcludePath(savePath string, excludes []string) bool {
	if strings.TrimSpace(savePath) == "" {
		return false
	}
	for _, ex := range excludes {
		if strings.TrimSpace(ex) != "" && isUnderPath(savePath, ex) {
			return true
		}
	}
	return false
}

func isUnderPath(p, prefix string) bool {
	p = path.Clean(strings.TrimSpace(p))
	prefix = path.Clean(strings.TrimSpace(prefix))
	if p == "." || prefix == "." || strings.TrimSpace(p) == "" || strings.TrimSpace(prefix) == "" {
		return false
	}
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

type pathMapping struct {
	From string
	To   string
}

// V3 compile_paths(): newline pairs, equal counts, longest source prefix first.
func compilePathMappings(oldRaw, newRaw string) ([]pathMapping, error) {
	olds := webui.SplitLines(oldRaw)
	news := webui.SplitLines(newRaw)
	if len(olds) == 0 && len(news) == 0 {
		return nil, nil
	}
	if len(olds) != len(news) {
		return nil, fmt.Errorf("源目录和目标目录映射行数不一致")
	}
	out := make([]pathMapping, 0, len(olds))
	for i := range olds {
		out = append(out, pathMapping{From: path.Clean(olds[i]), To: path.Clean(news[i])})
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].From) > len(out[j].From) })
	return out, nil
}

func applyPathMapping(savePath string, m pathMapping) string {
	clean := path.Clean(strings.TrimSpace(savePath))
	if clean == m.From {
		return m.To
	}
	rel := strings.TrimPrefix(clean, m.From+"/")
	if m.To == "/" {
		return "/" + rel
	}
	return m.To + "/" + rel
}

func (p *Plugin) addPendingRemoval(ctx context.Context, pr pendingRemoval) {
	p.mu.Lock()
	if p.pendingRemovals == nil {
		p.pendingRemovals = map[string]pendingRemoval{}
	}
	key := strings.ToLower(strings.TrimSpace(pr.Hash)) + "|" + pr.SourceDownloader + "|" + pr.TargetDownloader
	p.pendingRemovals[key] = pr
	cp := make(map[string]pendingRemoval, len(p.pendingRemovals))
	for k, v := range p.pendingRemovals {
		cp[k] = v
	}
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvPendingRemovals, cp)
	}
}

func (p *Plugin) removePendingRemoval(ctx context.Context, key string) {
	p.mu.Lock()
	delete(p.pendingRemovals, key)
	cp := make(map[string]pendingRemoval, len(p.pendingRemovals))
	for k, v := range p.pendingRemovals {
		cp[k] = v
	}
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvPendingRemovals, cp)
	}
}

func (p *Plugin) reconcilePendingRemovals(ctx context.Context, host *pluginsdk.HostClient, cfg Config, dstStates map[string]torrentState, fallback interface {
	DeleteTorrents(context.Context, []string, bool) error
}) (int, map[string]bool) {
	removedHashes := map[string]bool{}
	p.mu.RLock()
	if len(p.pendingRemovals) == 0 {
		p.mu.RUnlock()
		return 0, removedHashes
	}
	snapshot := make(map[string]pendingRemoval, len(p.pendingRemovals))
	for k, v := range p.pendingRemovals {
		snapshot[k] = v
	}
	p.mu.RUnlock()

	removed := 0
	for key, pr := range snapshot {
		hashKey := strings.ToLower(strings.TrimSpace(pr.Hash))
		st, ok := dstStates[hashKey]
		if !ok || !st.readyToSeed() {
			continue
		}
		target := pr.TargetDownloader
		if target == "" {
			target = cfg.ToDownloader
		}
		source := pr.SourceDownloader
		if source == "" {
			source = cfg.FromDownloader
		}
		if host != nil && target != "" && pr.AutoStart {
			res, serr := host.ControlTorrents(ctx, pluginsdk.ControlTorrentsRequest{
				Downloader: target, Hashes: []string{pr.Hash}, Action: "start",
			})
			if serr != nil || (res != nil && !res.Success) {
				// V3 _finalize_checked_seed: start failure must keep the source and retry next run.
				continue
			}
		}
		var derr error
		if host != nil && source != "" {
			okDel, msg, err := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{Downloader: source, Hash: pr.Hash, DeleteFiles: false})
			if err != nil {
				derr = err
			} else if !okDel {
				if msg == "" {
					msg = "宿主未删除种子"
				}
				derr = errors.New(msg)
			}
		} else if fallback != nil {
			derr = fallback.DeleteTorrents(ctx, []string{pr.Hash}, false)
		} else {
			continue
		}
		if derr != nil {
			// Keep pending for the next run when the source cannot be removed yet.
			continue
		}
		p.removePendingRemoval(ctx, key)
		removed++
		removedHashes[hashKey] = true
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "校验完成删除源", Detail: "目标下载器校验通过并开始做种，已删除源任务（保留数据文件）"})
	}
	return removed, removedHashes
}

func (p *Plugin) transferViaHostOrClient(ctx context.Context, host *pluginsdk.HostClient, cfg Config, fallback interface {
	AddTorrent(context.Context, downloader.AddOptions) error
}, opts downloader.AddOptions) (bool, error) {
	if host == nil || cfg.FromDownloader == "" || cfg.ToDownloader == "" {
		if fallback == nil {
			return false, errors.New("缺少可用目标下载器")
		}
		return false, fallback.AddTorrent(ctx, opts)
	}
	// V3 queue(): skip_checking is only honored for qBittorrent; Transmission always rechecks.
	recheck := !opts.SkipChecking || !isQBitType(cfg.ToType)
	resp, err := host.TransferTorrent(ctx, pluginsdk.TransferTorrentRequest{
		SourceDownloader: cfg.FromDownloader,
		TargetDownloader: cfg.ToDownloader,
		Hash:             strings.TrimSuffix(opts.FileName, ".torrent"),
		SavePath:         opts.SavePath,
		Paused:           opts.Paused,
		SkipChecking:     opts.SkipChecking,
		Recheck:          recheck,
		Tags:             opts.Tags,
		Category:         opts.Category,
	})
	if err != nil {
		return false, err
	}
	if resp != nil && resp.AlreadyExists {
		return true, nil
	}
	if resp != nil && !resp.Success {
		msg := resp.Message
		if msg == "" {
			msg = "宿主转种失败"
		}
		return false, fmt.Errorf("宿主转种失败: %s", msg)
	}
	return false, nil
}

// V3 error_text(): URLs may contain tracker passkeys; never persist them in history.
func redactErrorText(msg string) string {
	re := regexp.MustCompile(`https?://\S+`)
	s := re.ReplaceAllString(strings.TrimSpace(msg), "[url]")
	if utf8.RuneCountInString(s) > 240 {
		rs := []rune(s)
		s = string(rs[:240])
	}
	return s
}

func isQBitType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "qb", "qbittorrent":
		return true
	}
	return false
}

func chooseDownloaderLabel(name, typ string) string {
	if strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if strings.TrimSpace(typ) != "" {
		return strings.TrimSpace(typ)
	}
	return "未知下载器"
}

func validTorrentHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func sameDownloader(c Config) bool {
	from, to := strings.TrimRight(strings.TrimSpace(c.FromHost), "/"), strings.TrimRight(strings.TrimSpace(c.ToHost), "/")
	return from != "" && to != "" && strings.EqualFold(strings.TrimSpace(c.FromType), strings.TrimSpace(c.ToType)) && strings.EqualFold(from, to)
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "TorrentTransfer 退出异常: %v\n", err)
		os.Exit(1)
	}
}
