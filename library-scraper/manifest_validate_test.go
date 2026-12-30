package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestLoadManifestValidate(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile 校验失败: %v", err)
	}
	p := &Plugin{}
	code := p.Manifest()
	if m.ID != pluginID || m.Version != code.Version || m.Version != pluginVersion {
		t.Fatalf("manifest 版本/ID 异常: file=%s@%s code=%s@%s", m.ID, m.Version, code.ID, code.Version)
	}
	if m.MinCoreVersion != code.MinCoreVersion {
		t.Fatalf("min_core_version 不一致: file=%q code=%q", m.MinCoreVersion, code.MinCoreVersion)
	}
	if len(m.Events) != 0 {
		t.Fatalf("LibraryScraper 不应订阅事件以免刮削自激: %v", m.Events)
	}
}

func TestHandleActionConfigPreservesEmptyAPITokenAndStatus(t *testing.T) {
	t.Setenv("API_TOKEN", "host-env-token-must-not-leak")
	host := &fakeHost{}
	p := &Plugin{host: host, cfg: defaults()}
	p.cfg.APIToken = "saved-token"
	p.cfg.Cron = "*/10 * * * *"

	post := func(body map[string]any) map[string]any {
		raw, _ := json.Marshal(body)
		ok, msg, data := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
			Action: "/config", Method: http.MethodPost, Body: raw,
		}))
		if !ok {
			t.Fatalf("POST /config 失败: %s", msg)
		}
		return data
	}

	// 声明式 password 输入框留空字符串时保留既有 Token，不覆盖宿主环境变量。
	data := post(map[string]any{"api_token": "", "enabled": true})
	if data["api_token"] != "saved-token" || p.currentConfig().APIToken != "saved-token" {
		t.Fatalf("空字符串不应清空已保存 api_token: %#v", data)
	}
	data = post(map[string]any{"api_token": "   "})
	if data["api_token"] != "saved-token" {
		t.Fatalf("纯空白 api_token 应视为留空保留: %#v", data)
	}
	data = post(map[string]any{"cron": "0 3 * * *"})
	if data["api_token"] != "saved-token" || data["cron"] != "0 3 * * *" {
		t.Fatalf("省略 api_token 的部分更新丢失字段: %#v", data)
	}
	if host.lastSaved()["api_token"] != "saved-token" {
		t.Fatalf("ConfigSave 持久化的 api_token 错误: %#v", host.lastSaved())
	}

	// /status 的 api_token_configured 只反映插件真实配置，不因宿主环境变量误报。
	ok, _, st := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/status", Method: http.MethodGet}))
	if !ok || st["api_token_configured"] != true {
		t.Fatalf("/status api_token_configured 应为 true: %#v", st)
	}
	p.mu.Lock()
	p.cfg.APIToken = ""
	p.mu.Unlock()
	_, _, st = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/status", Method: http.MethodGet}))
	if st["api_token_configured"] != false {
		t.Fatalf("配置未填 token 时 /status 不应被宿主环境变量误导为 true: %#v", st)
	}
}

func TestScrapeLocalMediaWireTagsAndBridgeDeadline(t *testing.T) {
	req := pluginsdk.LocalMediaScrapeRequest{
		Path: "/media/tv/Show/Season 01", Type: "tv", TypeName: "tv",
		MediaSource: "tmdb", MediaID: "12345", TMDBID: 12345,
		EpisodeGroup: "eg-1", Mode: "missing_only",
		Season: intPtr(1), Episode: intPtr(2),
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"path", "type", "type_name", "media_source", "media_id", "tmdbid", "episode_group", "mode", "season", "episode"} {
		if _, ok := wire[key]; !ok {
			t.Fatalf("LocalMediaScrapeRequest 缺少 JSON 字段 %q: %s", key, string(raw))
		}
	}
	// 宿主同时支持 tmdbid 与 tmdb_id 别名，tmdbid 必须能与宿主解码互通。
	back := pluginsdk.LocalMediaScrapeRequest{}
	if err := json.Unmarshal(raw, &back); err != nil || back.TMDBID != 12345 || back.Season == nil || *back.Season != 1 || back.EpisodeGroup != "eg-1" {
		t.Fatalf("LocalMediaScrapeRequest 往返解码失败: %+v err=%v", back, err)
	}

	// 桥刮削必须把带截止时间的 ctx 传给 ScrapeLocalMedia，且响应解析字段一致。
	host := &fakeHost{
		features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true},
		bridgeFn: func(ctx context.Context, r pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Errorf("ScrapeLocalMedia ctx 缺少 deadline: path=%s", r.Path)
			}
			return &pluginsdk.LocalMediaScrapeResponse{
				Success: true, Message: "ok", Path: r.Path,
				WrittenFiles: []string{r.Path + "/movie.nfo"}, PosterDownloaded: true,
			}, nil
		},
	}
	p := &Plugin{host: host, cfg: Config{Mode: "", ScraperPaths: "/media/tv"}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	items := []ScrapeItem{{Path: "/media/tv/Show/Show S01E01.mkv", Type: "tv", Season: intPtr(1), Episode: intPtr(1)}}
	res := p.runScrapeBridge(ctx, items)
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("桥刮削结果解析异常: %+v", res)
	}
	if len(host.bridgeReqs) != 1 || host.bridgeReqs[0].Path != items[0].Path {
		t.Fatalf("桥请求路径丢失: %+v", host.bridgeReqs)
	}
	got := host.bridgeReqs[0]
	if got.Season == nil || *got.Season != 1 || got.Episode == nil || *got.Episode != 1 {
		t.Fatalf("桥请求季集参数丢失: %+v", got)
	}
}
