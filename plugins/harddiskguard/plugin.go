package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type TaskState struct {
	Key, Stage, Name, Downloader, Hash, SavePath, SourcePath, Destination, Detail string
	SeedSeconds                                                                   float64
	UpdatedAt                                                                     string `json:"updated_at"`
}
type RunSummary struct {
	Time                                     string `json:"time"`
	Trigger                                  string `json:"trigger"`
	DryRun                                   bool   `json:"dry_run"`
	Scanned, Waiting, Moved, Skipped, Failed int
	Records                                  []TaskState `json:"records,omitempty"`
	Message                                  string      `json:"message,omitempty"`
}

type Plugin struct {
	mu           sync.RWMutex
	runMu        sync.Mutex
	host         *pluginsdk.HostClient
	cfg          Config
	states       map[string]TaskState
	history      []RunSummary
	lastRun      time.Time
	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

var _ pluginsdk.Plugin = (*Plugin)(nil)
var _ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
var _ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
var _ pluginsdk.CronPlugin = (*Plugin)(nil)

func NewPlugin() *Plugin { return &Plugin{cfg: defaultConfig(), states: map[string]TaskState{}} }

func (p *Plugin) Manifest() pluginsdk.Manifest {
	p.manifestOnce.Do(func() {
		if m, e := pluginsdk.LoadManifestFile("manifest.yaml"); e == nil && m != nil {
			p.manifest = *m
		} else {
			p.manifest = pluginsdk.Manifest{ID: pluginID, StorageNamespace: pluginID, Name: "硬盘守卫", Version: pluginVersion, Binary: "harddiskguard"}
		}
	})
	return p.manifest
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg, err := parseConfigMap(req.Config)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.host = host
	p.cfg = cfg
	p.mu.Unlock()
	p.loadKV(ctx)
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, SidebarNav: p.Manifest().SidebarNav, CronJobs: p.cronJobs()}, nil
}
func (p *Plugin) Stop(context.Context) error { return nil }
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Enabled, p.Manifest().SidebarNav, p.cronJobsLocked(p.cfg)
}
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cronJobsLocked(p.cfg)
}
func (p *Plugin) cronJobsLocked(c Config) []pluginsdk.CronJobSpec {
	if !c.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	return []pluginsdk.CronJobSpec{{ID: jobID, Name: "硬盘守卫保种巡检", Expr: "*/1 * * * *", Action: "/run"}}
}
func (p *Plugin) OnCron(ctx context.Context, id string) error {
	if strings.TrimSpace(id) != jobID {
		return nil
	}
	_, err := p.run(ctx, "scheduled", false)
	return err
}

func (p *Plugin) loadKV(ctx context.Context) {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return
	}
	var st map[string]TaskState
	if ok, _ := h.KVGet(ctx, kvStateKey, &st); ok && st != nil {
		p.mu.Lock()
		p.states = st
		p.mu.Unlock()
	}
	var hist []RunSummary
	if ok, _ := h.KVGet(ctx, kvHistoryKey, &hist); ok {
		p.mu.Lock()
		p.history = hist
		p.mu.Unlock()
	}
	var lr int64
	if ok, _ := h.KVGet(ctx, kvLastRunKey, &lr); ok && lr > 0 {
		p.mu.Lock()
		p.lastRun = time.Unix(lr, 0)
		p.mu.Unlock()
	}
}
func (p *Plugin) flush(ctx context.Context) {
	p.mu.RLock()
	h := p.host
	st := map[string]TaskState{}
	for k, v := range p.states {
		st[k] = v
	}
	hist := append([]RunSummary(nil), p.history...)
	lr := p.lastRun.Unix()
	p.mu.RUnlock()
	if h == nil {
		return
	}
	_ = h.KVSet(ctx, kvStateKey, st)
	_ = h.KVSet(ctx, kvHistoryKey, hist)
	_ = h.KVSet(ctx, kvLastRunKey, lr)
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	switch req.Action {
	case "/state":
		return pluginsdk.OK(p.state())
	case "/config":
		if req.Method == "GET" {
			return pluginsdk.OK(p.cfgMap())
		}
		var m map[string]any
		if err := req.DecodeJSON(&m); err != nil {
			return pluginsdk.Fail("配置格式错误")
		}
		if err := p.saveConfig(ctx, m); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(p.cfgMap(), "配置已保存")
	case "/run":
		s, e := p.run(ctx, "manual", false)
		if e != nil {
			return pluginsdk.Fail(e.Error())
		}
		return pluginsdk.OK(s, "检查完成")
	case "/scan":
		s, e := p.run(ctx, "manual", true)
		if e != nil {
			return pluginsdk.Fail(e.Error())
		}
		return pluginsdk.OK(s, "预演完成")
	case "/clear":
		p.mu.Lock()
		p.history = nil
		p.states = map[string]TaskState{}
		p.mu.Unlock()
		p.flush(ctx)
		return pluginsdk.OK(nil, "运行记录已清空")
	}
	return pluginsdk.Fail("未知操作: " + req.Action)
}

func (p *Plugin) saveConfig(ctx context.Context, m map[string]any) error {
	c, e := parseConfigMap(m)
	if e != nil {
		return e
	}
	c.RunOnce = false
	p.mu.Lock()
	old := p.cfg
	p.cfg = c
	p.mu.Unlock()
	if p.host != nil {
		if e = p.host.ConfigSave(ctx, c.ToMap()); e != nil {
			p.mu.Lock()
			p.cfg = old
			p.mu.Unlock()
			return e
		}
	}
	p.flush(ctx)
	if mapBool(m, "run_once", false) {
		go func() { _, _ = p.run(context.Background(), "once", true) }()
	}
	return nil
}
func (p *Plugin) cfgMap() map[string]any { p.mu.RLock(); defer p.mu.RUnlock(); return p.cfg.ToMap() }
func (p *Plugin) state() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := map[string]any{"config": p.cfg.ToMap(), "enabled": p.cfg.Enabled, "states": p.history, "tracked": len(p.states), "last_run": ""}
	if !p.lastRun.IsZero() {
		out["last_run"] = p.lastRun.Format("2006-01-02 15:04:05")
	}
	return out
}

func (p *Plugin) run(ctx context.Context, trigger string, forceDry bool) (RunSummary, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	p.mu.RLock()
	c := p.cfg
	h := p.host
	last := p.lastRun
	p.mu.RUnlock()
	if h == nil {
		return RunSummary{}, fmt.Errorf("宿主未初始化")
	}
	if trigger == "scheduled" && !c.Enabled {
		return RunSummary{Message: "插件未启用"}, nil
	}
	if trigger == "scheduled" && time.Since(last) < time.Duration(c.CheckIntervalMin)*time.Minute {
		return RunSummary{Message: "检查间隔未到"}, nil
	}
	dry := c.DryRun || forceDry
	dirs, e := parseDirPairs(c.DirPairs)
	if e != nil {
		return RunSummary{}, e
	}
	snaps, e := h.ListDownloaders(ctx)
	if e != nil {
		return RunSummary{}, e
	}
	sum := RunSummary{Time: time.Now().Format("2006-01-02 15:04:05"), Trigger: trigger, DryRun: dry}
	for _, d := range snaps {
		if !selectedDownloader(c, d.Name) || !strings.EqualFold(d.Type, "qbittorrent") && !strings.EqualFold(d.Type, "transmission") {
			continue
		}
		for _, t := range d.Torrents {
			sum.Scanned++
			hash := anyString(t["hash"])
			if hash == "" {
				continue
			}
			if !anyBool(t["completed"]) && anyFloat(t["progress"]) < 99.99 {
				continue
			}
			if !tagsAllowed(c, anyStrings(t["tags"])) {
				continue
			}
			save := anyString(t["save_path"])
			src := anyString(t["content_path"])
			if src == "" {
				src = filepath.Join(save, anyString(t["name"]))
			}
			pair := matchPair(dirs, save, taskMedia(t))
			if pair == nil {
				continue
			}
			seed := anyFloat(t["seeding_time"])
			if seed <= 0 {
				if on := int64(anyFloat(t["completion_on"])); on > 0 {
					seed = time.Since(time.Unix(on, 0)).Seconds()
				}
			}
			key := strings.ToLower(d.Name + "|" + hash)
			state := TaskState{Key: key, Stage: "waiting", Name: anyString(t["name"]), Downloader: d.Name, Hash: hash, SavePath: save, SourcePath: src, SeedSeconds: seed, UpdatedAt: sum.Time}
			if seed < float64(c.MinSeedHours)*3600 {
				sum.Waiting++
				p.setState(state)
				continue
			}
			dst := filepath.Join(pair.UploadRoot, filepath.Base(src))
			state.Destination = dst
			if dry {
				state.Stage = "dry_run"
				state.Detail = "预演：将移动到 " + dst
				sum.Skipped++
			} else {
				res, me := h.MoveStorage(ctx, pluginsdk.StorageMoveRequest{Storage: "local", Items: []pluginsdk.StorageMoveItem{{Path: src, Name: filepath.Base(src)}}, TargetPath: pair.UploadRoot, SourceRoot: pair.SeedRoot, DryRun: false, OnConflict: "skip"})
				if me != nil {
					state.Stage = "failed"
					state.Detail = me.Error()
					sum.Failed++
				} else if res.Succeeded > 0 {
					state.Stage = "moved"
					state.Detail = res.Message
					sum.Moved++
				} else {
					state.Stage = "skipped"
					state.Detail = res.Message
					sum.Skipped++
				}
			}
			p.setState(state)
			sum.Records = append(sum.Records, state)
		}
	}
	p.mu.Lock()
	p.lastRun = time.Now()
	p.history = append([]RunSummary{sum}, p.history...)
	if len(p.history) > 100 {
		p.history = p.history[:100]
	}
	p.mu.Unlock()
	p.flush(ctx)
	if sum.Moved > 0 && c.NotificationEnabled && !dry {
		_, _ = h.SendMessage(ctx, pluginsdk.NotifyMessageRequest{MType: "资源下载", Title: "硬盘守卫移动完成", Text: fmt.Sprintf("保种到期后已移动 %d 个任务到 115 上传监控目录。", sum.Moved)})
	}
	return sum, nil
}
func (p *Plugin) setState(s TaskState) { p.mu.Lock(); p.states[s.Key] = s; p.mu.Unlock() }
func selectedDownloader(c Config, n string) bool {
	if len(c.Downloaders) == 0 {
		return true
	}
	for _, x := range c.Downloaders {
		if strings.EqualFold(strings.TrimSpace(x), n) {
			return true
		}
	}
	return false
}
func tagsAllowed(c Config, t []string) bool {
	has := map[string]bool{}
	for _, x := range t {
		has[strings.ToLower(strings.TrimSpace(x))] = true
	}
	if c.RequiredTags != "" {
		for _, x := range strings.Split(c.RequiredTags, ",") {
			if !has[strings.ToLower(strings.TrimSpace(x))] {
				return false
			}
		}
	}
	for _, x := range strings.Split(c.ExcludeTags, ",") {
		if strings.TrimSpace(x) != "" && has[strings.ToLower(strings.TrimSpace(x))] {
			return false
		}
	}
	return true
}
func matchPair(ps []DirPair, save, media string) *DirPair {
	var best *DirPair
	for i := range ps {
		p := &ps[i]
		if p.MediaType != "" && p.MediaType != media {
			continue
		}
		if !pathWithin(save, p.SeedRoot) {
			continue
		}
		if best == nil || len(p.SeedRoot) > len(best.SeedRoot) {
			best = p
		}
	}
	return best
}
func pathWithin(p, r string) bool {
	p = strings.ReplaceAll(filepath.Clean(p), "\\", "/")
	r = strings.TrimRight(strings.ReplaceAll(filepath.Clean(r), "\\", "/"), "/")
	return p == r || strings.HasPrefix(p, r+"/")
}
func taskMedia(t map[string]any) string {
	s := strings.ToLower(anyString(t["media_type"]))
	if s == "movie" || s == "电影" {
		return "movie"
	}
	if s == "tv" || s == "电视剧" {
		return "tv"
	}
	return ""
}
func anyString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func anyFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		var f float64
		fmt.Sscanf(strings.TrimSpace(x), "%f", &f)
		return f
	}
	return 0
}
func anyBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true") || x == "1"
	case float64:
		return x != 0
	}
	return false
}
func anyStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		o := []string{}
		for _, i := range x {
			o = append(o, anyString(i))
		}
		return o
	}
	return nil
}

func (p *Plugin) UISchema(context.Context) (*pluginsdk.UISchema, error) {
	f := []pluginsdk.UIFormField{{Key: "enabled", Label: "启用硬盘守卫", Type: "boolean", Default: false}, {Key: "dry_run", Label: "仅预演不实际移动", Type: "boolean", Default: true, Help: "建议先预演确认路径"}, {Key: "notification_enabled", Label: "移动后发送通知", Type: "boolean"}, {Key: "downloaders", Label: "监控下载器", Type: "multiselect", Default: []string{}}, {Key: "dir_pairs", Label: "目录对应（保种目录 => 115 上传监控目录）", Type: "textarea", ColSpan: 2, Help: "每行：名称 | movie/tv | 保种目录 => 上传目录"}, {Key: "min_seed_hours", Label: "最短保种时间（小时）", Type: "number", Default: 72, Min: floatPtr(1)}, {Key: "check_interval_minutes", Label: "检查间隔（分钟）", Type: "number", Default: 30, Min: floatPtr(5)}, {Key: "required_tags", Label: "仅处理包含标签", Type: "text"}, {Key: "exclude_tags", Label: "排除标签", Type: "text"}, {Key: "run_once", Label: "立即扫描一次", Type: "boolean"}}
	return &pluginsdk.UISchema{SchemaVersion: pluginsdk.UISchemaVersion, PluginID: pluginID, Title: "硬盘守卫", Subtitle: "保种到期后将本地源文件移动到 115 上传监控目录", RenderMode: pluginsdk.RenderModeJSONSchema, HeaderActions: []pluginsdk.UIActionButton{{ID: "run", Label: "立即检查", Variant: "primary", Action: "/run", Method: "POST", RefreshAfter: true}, {ID: "scan", Label: "预演", Variant: "secondary", Action: "/scan", Method: "POST", RefreshAfter: true}}, Tabs: []pluginsdk.UITab{{ID: "config", Label: "配置", Sections: []pluginsdk.UISection{{ID: "notice", Kind: pluginsdk.SectionKindAlert, Tone: "warning", Description: "硬盘守卫只负责受控移动本地文件；不直接上传 115。默认预演，确认目录映射无误后再关闭预演。"}, {ID: "form", Kind: pluginsdk.SectionKindForm, DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST", Fields: f}}}, {ID: "history", Label: "运行记录", Sections: []pluginsdk.UISection{{ID: "table", Kind: pluginsdk.SectionKindDataTable, DataAction: "/state", DataPath: "history", Columns: []pluginsdk.UITableColumn{{Key: "time", Label: "时间"}, {Key: "trigger", Label: "触发"}, {Key: "moved", Label: "移动数"}, {Key: "skipped", Label: "跳过数"}, {Key: "failed", Label: "失败数"}}, EmptyText: "暂无运行记录"}}}}}, nil
}
func floatPtr(v float64) *float64 { return &v }
