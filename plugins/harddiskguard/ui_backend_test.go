package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func uiTestPlugin(h *fakeHost) *Plugin {
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	return p
}

func browseTestHost() *fakeHost {
	h := newFakeHost()
	h.directories = []pluginsdk.DirectoryMapping{{
		Name: "下载", Storage: "local", DownloadPath: "/media/downloads",
		LibraryStorage: "local", LibraryPath: "/media/library", StrmPath: "/media/strm",
	}}
	h.storageEntries = map[string][]pluginsdk.StorageEntry{
		"local|/media/downloads": {
			{Name: "seed", Path: "/media/downloads/seed", IsDir: true},
			{Name: "115", Path: "/media/downloads/115", IsDir: true},
			{Name: "readme.txt", Path: "/media/downloads/readme.txt", IsDir: false},
			{Name: "Alpha", Path: "/media/downloads/Alpha", IsDir: true},
		},
		"local|/media/downloads/seed": {
			{Name: "tv", Path: "/media/downloads/seed/tv", IsDir: true},
			{Name: "movie", Path: "/media/downloads/seed/movie", IsDir: true},
		},
	}
	return h
}

func decodeUIData(t *testing.T, env actionEnvelope) map[string]any {
	t.Helper()
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode data: %v raw=%s", err, string(env.Data))
	}
	return data
}

func TestBrowseDirsUsesHostWhitelistedRoots(t *testing.T) {
	h := browseTestHost()
	p := uiTestPlugin(h)
	ctx := context.Background()

	env := decodeAction(t, p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet}))
	if !env.Success {
		t.Fatalf("root view failed: %s", env.Message)
	}
	root := decodeUIData(t, env)
	if root["root_view"] != true {
		t.Fatalf("expected root view: %#v", root)
	}
	roots, _ := root["roots"].([]any)
	if len(roots) != 3 {
		t.Fatalf("roots=%#v", roots)
	}
	if roots[0].(map[string]any)["path"] != "/media/downloads" || roots[2].(map[string]any)["path"] != "/media/strm" {
		t.Fatalf("roots not sorted/populated: %#v", roots)
	}

	env = decodeAction(t, p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": "/media/downloads"}}))
	if !env.Success {
		t.Fatalf("list failed: %s", env.Message)
	}
	list := decodeUIData(t, env)
	if list["root_view"] != false || list["current"] != "/media/downloads" || list["parent"] != "" {
		t.Fatalf("listing=%#v", list)
	}
	folders, _ := list["folders"].([]any)
	if len(folders) != 3 {
		t.Fatalf("folders should be directory-only and deduped: %#v", folders)
	}
	if folders[0].(map[string]any)["name"] != "115" || folders[1].(map[string]any)["name"] != "Alpha" || folders[2].(map[string]any)["name"] != "seed" {
		t.Fatalf("folders not sorted: %#v", folders)
	}

	env = decodeAction(t, p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/local-folders", Method: http.MethodGet, Query: map[string]string{"path": "/media/downloads/seed"}}))
	if !env.Success {
		t.Fatalf("subdir failed: %s", env.Message)
	}
	sub := decodeUIData(t, env)
	if sub["current"] != "/media/downloads/seed" || sub["parent"] != "/media/downloads" {
		t.Fatalf("subdir=%#v", sub)
	}
}

func TestBrowseDirsFallsBackToRootsForUnsafeOrExternalPaths(t *testing.T) {
	h := browseTestHost()
	p := uiTestPlugin(h)
	ctx := context.Background()
	for _, raw := range []string{"../secret", "relative/path", "/media/downloads/../etc"} {
		env := decodeAction(t, p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": raw}}))
		if !env.Success {
			t.Fatalf("path %q should fall back to roots, got fail: %s", raw, env.Message)
		}
		data := decodeUIData(t, env)
		if data["root_view"] != true {
			t.Fatalf("path %q should not be browsable: %#v", raw, data)
		}
		if notice, _ := data["notice"].(string); !strings.Contains(notice, "根目录") {
			t.Fatalf("path %q missing notice: %#v", raw, data)
		}
	}
	// 宿主对白名单外/不可读路径返回错误（真实宿主为 403）；插件应回退根视图。
	h.storageListErr = errors.New("安全拦截：目标路径不在已配置的本地根目录范围之内")
	env := decodeAction(t, p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": "/etc/passwd"}}))
	if !env.Success {
		t.Fatalf("external path should fall back, got fail: %s", env.Message)
	}
	data := decodeUIData(t, env)
	if data["root_view"] != true {
		t.Fatalf("external path must not be listed: %#v", data)
	}
	if notice, _ := data["notice"].(string); !strings.Contains(notice, "根目录") {
		t.Fatalf("external path missing notice: %#v", data)
	}
}

func TestBrowseDirsTrustsHostResolvedPaths(t *testing.T) {
	h := browseTestHost()
	// 根配置可能是符号链接；宿主 storage/list 返回解析后的真实路径。
	h.storageEntries["local|/mnt/downloads/seed"] = []pluginsdk.StorageEntry{
		{Name: "tv", Path: "/mnt/downloads/seed/tv", IsDir: true},
		{Name: "movie", Path: "/mnt/downloads/seed/movie", IsDir: true},
		{Name: "file.mkv", Path: "/mnt/downloads/seed/file.mkv"},
	}
	p := uiTestPlugin(h)
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": "/mnt/downloads/seed"}}))
	if !env.Success {
		t.Fatalf("resolved path failed: %s", env.Message)
	}
	data := decodeUIData(t, env)
	if data["root_view"] == true || data["current"] != "/mnt/downloads/seed" || data["parent"] != "/mnt/downloads" {
		t.Fatalf("resolved listing=%#v", data)
	}
	folders := data["folders"].([]any)
	if len(folders) != 2 || folders[0].(map[string]any)["name"] != "movie" {
		t.Fatalf("resolved folders=%#v", folders)
	}
}

func TestBrowseDirsFailClosedWithoutStorageBridge(t *testing.T) {
	h := browseTestHost()
	h.caps.Features = []string{pluginsdk.HostFeatureTransferHistoryDelete}
	p := uiTestPlugin(h)
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet}))
	if env.Success {
		t.Fatalf("unsupported host must fail: %#v", env)
	}
	if !strings.Contains(env.Message, "目录") {
		t.Fatalf("unexpected message: %s", env.Message)
	}
}

func TestBrowseDirsHandlesHostErrorsAndTruncation(t *testing.T) {
	h := browseTestHost()
	h.directoriesErr = errors.New("dirs unavailable")
	p := uiTestPlugin(h)
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet}))
	if env.Success || !strings.Contains(env.Message, "读取宿主本地目录配置失败") {
		t.Fatalf("directory config failure should surface: %+v", env)
	}

	h = browseTestHost()
	h.storageListErr = errors.New("forbidden")
	p = uiTestPlugin(h)
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": "/media/downloads"}}))
	if !env.Success {
		t.Fatalf("host list error should fall back with notice: %s", env.Message)
	}
	data := decodeUIData(t, env)
	if data["root_view"] != true || !strings.Contains(data["notice"].(string), "无法读取") {
		t.Fatalf("fallback=%#v", data)
	}

	h = browseTestHost()
	entries := make([]pluginsdk.StorageEntry, 0, browseDirEntryLimit+2)
	for i := 0; i < browseDirEntryLimit+2; i++ {
		name := "dir-" + strings.Repeat("0", 4) + string(rune('a'+i%26)) + "-" + itoaTest(i)
		entries = append(entries, pluginsdk.StorageEntry{Name: name, Path: "/media/downloads/" + name, IsDir: true})
	}
	h.storageEntries["local|/media/downloads"] = entries
	p = uiTestPlugin(h)
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/browse_dirs", Method: http.MethodGet, Query: map[string]string{"path": "/media/downloads"}}))
	data = decodeUIData(t, env)
	folders := data["folders"].([]any)
	if len(folders) != browseDirEntryLimit || data["truncated"] != true {
		t.Fatalf("truncation mismatch: len=%d truncated=%v", len(folders), data["truncated"])
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestMetaListsSupportedDownloadersAndDegrades(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "qb-main", Type: "qbittorrent"},
		{Name: "tr-main", Type: "Transmission"},
		{Name: "QB-MAIN", Type: "qbittorrent"},
		{Name: "rmt", Type: "rtorrent"},
		{Name: "", Type: "qbittorrent"},
	}
	p := uiTestPlugin(h)
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/meta", Method: http.MethodGet}))
	if !env.Success {
		t.Fatalf("meta failed: %s", env.Message)
	}
	data := decodeUIData(t, env)
	options := data["downloader_options"].([]any)
	if len(options) != 2 {
		t.Fatalf("options=%#v", options)
	}
	if options[0].(map[string]any)["value"] != "qb-main" || options[1].(map[string]any)["value"] != "tr-main" {
		t.Fatalf("options order/values=%#v", options)
	}
	downloaders := data["downloaders"].([]any)
	if len(downloaders) != 2 || downloaders[1].(map[string]any)["type"] != "transmission" {
		t.Fatalf("downloaders=%#v", downloaders)
	}

	h.downloadersErr = errors.New("host down")
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/meta", Method: http.MethodGet}))
	if !env.Success {
		t.Fatalf("meta should degrade to success: %+v", env)
	}
	data = decodeUIData(t, env)
	if !strings.Contains(data["warning"].(string), "读取下载器列表失败") {
		t.Fatalf("missing warning: %#v", data)
	}
	if len(data["downloader_options"].([]any)) != 0 {
		t.Fatalf("options should be empty on failure: %#v", data)
	}
}

func TestStateExposesMoveRecordsAndAliases(t *testing.T) {
	h := newFakeHost()
	p := uiTestPlugin(h)
	p.cfg = defaultConfig()
	p.states = map[string]TaskState{
		"qb|wait": {Key: "qb|wait", Name: "Waiting.Show", Stage: stageWaiting, Downloader: "qb", SavePath: "/seed/tv/Waiting.Show", Hash: "wait", SeedSeconds: 3600, MediaType: "tv"},
		"qb|mv":   {Key: "qb|mv", Name: "Moved.Show", Stage: stageMoved, Downloader: "qb", SavePath: "/seed/tv", SourcePath: "/seed/tv/Moved.Show", Hash: "mv", Destination: "/upload/tv/Moved.Show", MovedAt: "2026-12-29 12:00:00", UpdatedAt: "2026-12-29 11:00:00", Detail: "已移动到 /upload/tv/Moved.Show", ParentChecked: true, ParentRemoved: true, SeedSeconds: 7200},
	}
	p.history = []RunSummary{{
		Time: "2026-12-29 12:10:00", Trigger: "manual", DryRun: false, Moved: 1,
		Records: []TaskState{
			{Key: "qb|mv", Name: "Moved.Show", Stage: stageMoved, Downloader: "qb", Destination: "/upload/tv/Moved.Show", Detail: "已移动到 /upload/tv/Moved.Show", MovedAt: "2026-12-29 12:00:00", Hash: "mv", ParentChecked: true, ParentRemoved: true, SeedSeconds: 7200},
			{Key: "qb|dry", Name: "Dry.Show", Stage: stageDry, Downloader: "qb", Destination: "/upload/tv/Dry.Show"},
			{Key: "tr|mv2", Name: "Second.Show", Stage: stageMoved, Downloader: "", Destination: "/upload/tv/Second.Show", UpdatedAt: "2026-12-29 12:05:00"},
		},
	}}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/state", nil)))
	if !env.Success {
		t.Fatalf("state failed: %s", env.Message)
	}
	data := decodeUIData(t, env)
	records := data["move_records"].([]any)
	if len(records) != 2 {
		t.Fatalf("move_records should only contain moved records: %#v", records)
	}
	first := records[0].(map[string]any)
	if first["time"] != "2026-12-29 12:00:00" || first["downloader_name"] != "qb" || first["destination"] != "/upload/tv/Moved.Show" || first["parent_text"] != "已清理空源目录" {
		t.Fatalf("first move record=%#v", first)
	}
	second := records[1].(map[string]any)
	if second["time"] != "2026-12-29 12:05:00" || second["downloader_name"] != "tr" {
		t.Fatalf("second move record=%#v", second)
	}
	waiting := data["waiting"].([]any)
	if len(waiting) != 1 || waiting[0].(map[string]any)["downloader_name"] != "qb" || waiting[0].(map[string]any)["hash"] != "wait" {
		t.Fatalf("waiting=%#v", waiting)
	}
	moved := data["moved_tasks"].([]any)
	if len(moved) != 1 || moved[0].(map[string]any)["time"] != "2026-12-29 12:00:00" || moved[0].(map[string]any)["downloader_name"] != "qb" {
		t.Fatalf("moved_tasks=%#v", moved)
	}

	// 清除记录：清空 move_records/history，但保留跟踪状态与清理待办。
	env = decodeAction(t, p.HandleAction(context.Background(), actionRequest("/clear_history", nil)))
	if !env.Success {
		t.Fatalf("clear failed: %s", env.Message)
	}
	clearData := decodeUIData(t, env)
	if clearData["cleared"] != float64(2) || clearData["runs"] != float64(1) {
		t.Fatalf("clear should report moved-record count (2) and run count (1): %#v", clearData)
	}
	env = decodeAction(t, p.HandleAction(context.Background(), actionRequest("/state", nil)))
	data = decodeUIData(t, env)
	if len(data["move_records"].([]any)) != 0 {
		t.Fatalf("move_records not cleared: %#v", data["move_records"])
	}
	if len(data["moved_tasks"].([]any)) != 1 || data["counts"].(map[string]any)["moved"] != float64(1) {
		t.Fatalf("tracking state must survive clear_history: %#v", data["counts"])
	}
}

func TestServeProxyHTTPRoutesAndMethods(t *testing.T) {
	h := browseTestHost()
	p := uiTestPlugin(h)
	p.cfg = defaultConfig()

	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "/state", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("GET /state = %d %s", rec.Code, rec.Body.String())
	}
	var env actionEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.Success {
		t.Fatalf("state envelope: %v %s", err, rec.Body.String())
	}

	rec = do(http.MethodGet, "/meta", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /meta = %d", rec.Code)
	}
	rec = do(http.MethodGet, "/browse_dirs?path="+urlQueryEscape("/media/downloads"), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"current":"/media/downloads"`) {
		t.Fatalf("GET /browse_dirs = %d %s", rec.Code, rec.Body.String())
	}

	rec = do(http.MethodPost, "/config", `{"enabled":false,"dry_run":true,"dir_pairs":""}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("POST /config = %d %s", rec.Code, rec.Body.String())
	}
	if h.savedConfig == nil || h.savedConfig["enabled"] != false || h.savedConfig["min_seed_hours"] != float64(72) {
		t.Fatalf("config not persisted: %#v", h.savedConfig)
	}

	if rec = do(http.MethodGet, "/run", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /run should be rejected: %d", rec.Code)
	}
	if rec = do(http.MethodPost, "/state", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /state should be rejected: %d", rec.Code)
	}
	if rec = do(http.MethodGet, "/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path should 404: %d", rec.Code)
	}
	if len(h.moveCalls) != 0 {
		t.Fatalf("read/proxy tests must not trigger storage moves: %d", len(h.moveCalls))
	}
}

func urlQueryEscape(v string) string {
	var b strings.Builder
	for _, r := range []byte(v) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == '~':
			b.WriteByte(r)
		default:
			b.WriteString("%")
			const hex = "0123456789ABCDEF"
			b.WriteByte(hex[r>>4])
			b.WriteByte(hex[r&0x0f])
		}
	}
	return b.String()
}
