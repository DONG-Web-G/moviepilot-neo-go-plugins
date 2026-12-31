package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type uploadCall struct {
	server      string
	library     string
	contentType string
	size        int
}

type fakeHost struct {
	mu               sync.Mutex
	servers          []pluginsdk.MediaServerSummary
	libraries        map[string][]pluginsdk.MediaServerLibrary
	items            map[string]*pluginsdk.MediaServerLibraryItemsResponse
	images           map[string][]byte
	imageCalls       []string
	uploadCalls      []uploadCall
	listServersErr   error
	libraryErr       map[string]error
	itemsErr         error
	imageErr         map[string]error
	uploadErr        error
	config           map[string]any
	configRev        string
	configRevMissing bool // true 时 ConfigGetWithRevision 返回空修订版本（模拟缺失 CAS 能力）
	configSaveErr    error
	configGetErr     error
	configConflict   bool // true 时 ConfigSaveIfMatch 始终返回 412 版本冲突
	// configConflictsLeft > 0 时前 N 次 ConfigSaveIfMatch 返回 412 冲突，并在冲突时调用 configConflictHook
	// （在 fake 锁内执行，用于模拟其它入口并发推进修订版本与配置内容）。
	configConflictsLeft int
	configConflictHook  func()
	configSaved         map[string]any
	configSaveCalls     int
	configIfMatches     []string

	// media/exists 媒体库定位（#592 / PR #601）测试替身。
	existsFn    func(req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error)
	existsErr   error
	existsCalls []pluginsdk.MediaExistsRequest
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		libraries:  map[string][]pluginsdk.MediaServerLibrary{},
		items:      map[string]*pluginsdk.MediaServerLibraryItemsResponse{},
		images:     map[string][]byte{},
		libraryErr: map[string]error{},
		imageErr:   map[string]error{},
	}
}

func (f *fakeHost) ConfigGet(ctx context.Context) (map[string]any, error) {
	cfg, _, err := f.ConfigGetWithRevision(ctx)
	return cfg, err
}

// ConfigGetWithRevision 模拟宿主 GET /host/v1/config：返回持久化配置与当前修订版本（X-Config-Revision）。
func (f *fakeHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configGetErr != nil {
		return nil, "", f.configGetErr
	}
	rev := ""
	if !f.configRevMissing {
		rev = f.configRev
		if rev == "" {
			rev = "1"
		}
	}
	return cloneMap(f.config), rev, nil
}

// ConfigSaveIfMatch 模拟宿主 PUT /host/v1/config 的 If-Match CAS：修订版本不匹配时返回 412 冲突，
// 与真实宿主一样绝不退化为无条件覆盖；成功时推进修订版本并持久化整表。
func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configSaveCalls++
	f.configIfMatches = append(f.configIfMatches, ifMatch)
	if f.configSaveErr != nil {
		return "", f.configSaveErr
	}
	rev := f.configRev
	if rev == "" {
		rev = "1"
	}
	if f.configConflict || f.configConflictsLeft > 0 {
		if f.configConflictsLeft > 0 {
			f.configConflictsLeft--
		}
		if f.configConflictHook != nil {
			f.configConflictHook()
		}
		return "", &pluginsdk.ConfigConflictError{
			StatusCode:      http.StatusPreconditionFailed,
			CurrentRevision: "moved",
			CurrentETag:     `"moved"`,
			Message:         "插件配置版本冲突，请重新读取最新配置后再保存",
		}
	}
	if strings.TrimSpace(ifMatch) != rev {
		return "", &pluginsdk.ConfigConflictError{
			StatusCode:      http.StatusPreconditionFailed,
			CurrentRevision: rev,
			CurrentETag:     `"` + rev + `"`,
			Message:         "插件配置版本冲突，请重新读取最新配置后再保存",
		}
	}
	f.configSaved = cloneMap(cfg)
	f.config = cloneMap(cfg)
	f.configRev = rev + ".next"
	return f.configRev, nil
}

func (f *fakeHost) ListMediaServers(context.Context) ([]pluginsdk.MediaServerSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listServersErr != nil {
		return nil, f.listServersErr
	}
	return append([]pluginsdk.MediaServerSummary(nil), f.servers...), nil
}

func (f *fakeHost) ListMediaServerLibraries(_ context.Context, server string) ([]pluginsdk.MediaServerLibrary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.libraryErr[server]; err != nil {
		return nil, err
	}
	return append([]pluginsdk.MediaServerLibrary(nil), f.libraries[server]...), nil
}

func (f *fakeHost) ListMediaServerLibraryItems(_ context.Context, server, libraryID string, _ pluginsdk.MediaServerLibraryItemsQuery) (*pluginsdk.MediaServerLibraryItemsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.itemsErr != nil {
		return nil, f.itemsErr
	}
	key := server + "|" + libraryID
	resp, ok := f.items[key]
	if !ok {
		return nil, errors.New("no items fixture")
	}
	cp := *resp
	cp.Items = append([]pluginsdk.MediaServerLibraryItem(nil), resp.Items...)
	return &cp, nil
}

func imageKey(server, item, imageType string) string {
	return server + "|" + item + "|" + imageType
}

func (f *fakeHost) GetMediaServerItemImage(_ context.Context, server, itemID string, query pluginsdk.MediaServerItemImageQuery) (*pluginsdk.MediaServerItemImageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	imageType := query.Type
	if imageType == "" {
		imageType = "Primary"
	}
	key := imageKey(server, itemID, imageType)
	f.imageCalls = append(f.imageCalls, key)
	if err := f.imageErr[key]; err != nil {
		return nil, err
	}
	data, ok := f.images[key]
	if !ok {
		return nil, errors.New("no image fixture")
	}
	return &pluginsdk.MediaServerItemImageResponse{Data: append([]byte(nil), data...), ContentType: "image/jpeg"}, nil
}

func (f *fakeHost) SetMediaServerLibraryPrimaryImage(_ context.Context, server, libraryID string, data []byte, contentType string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	f.uploadCalls = append(f.uploadCalls, uploadCall{server: server, library: libraryID, contentType: contentType, size: len(data)})
	return &pluginsdk.SetMediaServerLibraryPrimaryImageResponse{
		Success: true, Server: server, LibraryID: libraryID, ContentType: contentType, SizeBytes: int64(len(data)),
	}, nil
}

func (f *fakeHost) uploads() []uploadCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uploadCall(nil), f.uploadCalls...)
}

// CheckMediaExists 返回测试设定的媒体库定位结果；默认未命中。
func (f *fakeHost) CheckMediaExists(_ context.Context, req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
	f.mu.Lock()
	f.existsCalls = append(f.existsCalls, req)
	fn := f.existsFn
	err := f.existsErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.MediaExistsResponse{
		Exists:     false,
		LibraryIDs: []string{},
		Locations:  []pluginsdk.MediaExistsLocation{},
	}, nil
}

func (f *fakeHost) existsRequests() []pluginsdk.MediaExistsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.MediaExistsRequest(nil), f.existsCalls...)
}

func (f *fakeHost) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.imageCalls...)
}

func testFeatures() []string {
	return []string{
		pluginsdk.HostFeatureMediaServerLibraryMedia,
		pluginsdk.HostFeatureMediaServerLibraryArtworkWrite,
	}
}

// testEventFeatures 模拟包含 #592（PR #601）能力的宿主（v1.0.18 之后的 main / 后续正式版）。
func testEventFeatures() []string {
	return append(testFeatures(),
		pluginsdk.HostFeatureEventMediaScrapedDetails,
		pluginsdk.HostFeatureMediaExistsLibraries,
	)
}

func initTestPlugin(t *testing.T, host *fakeHost, cfg map[string]any) *Plugin {
	t.Helper()
	return initTestPluginWithFeatures(t, host, cfg, testFeatures())
}

func initTestPluginWithFeatures(t *testing.T, host *fakeHost, cfg map[string]any, features []string) *Plugin {
	t.Helper()
	if host != nil {
		// 真实宿主下 InitRequest.Config 即宿主持久化的配置；假宿主同步该基线以支持配置 CAS 读取。
		host.mu.Lock()
		if cfg != nil {
			host.config = cloneMap(cfg)
		} else {
			host.config = map[string]any{}
		}
		if host.configRev == "" {
			host.configRev = "1"
		}
		host.mu.Unlock()
	}
	p := NewPlugin()
	req := pluginsdk.InitRequest{
		DataDir:      t.TempDir(),
		TempDir:      t.TempDir(),
		Config:       cfg,
		HostFeatures: append([]string(nil), features...),
	}
	if _, err := p.initWithAPI(context.Background(), host, req); err != nil {
		t.Fatalf("init plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background()) })
	return p
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func fixtureServers() []pluginsdk.MediaServerSummary {
	return []pluginsdk.MediaServerSummary{
		{ID: "s1", Name: "家里 Emby", Type: "emby", Enabled: true},
		{ID: "s2", Name: "Jellyfin", Type: "jellyfin", Enabled: true},
		{ID: "off", Name: "停用", Type: "emby", Enabled: false},
		{ID: "plex", Name: "Plex", Type: "plex", Enabled: true},
	}
}

func libraryFixture(server string) []pluginsdk.MediaServerLibrary {
	return []pluginsdk.MediaServerLibrary{
		{ID: server + "-movies", Name: "电影", CollectionType: "movies", Type: "movies"},
		{ID: server + "-tv", Name: "剧集", CollectionType: "tvshows", Type: "tvshows"},
	}
}

func errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }

func testJPEG(t *testing.T, c color.RGBA, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

var (
	testColorYellow = color.RGBA{R: 230, G: 200, B: 40, A: 255}
)

// setupGenerationFixture 构造一个最小但端到端的假宿主：1 台启用 Emby、1 个电影库、3 条带图条目。
func setupGenerationFixture(t *testing.T, cfg map[string]any) (*fakeHost, *Plugin) {
	t.Helper()
	host := newFakeHost()
	host.servers = fixtureServers()
	host.libraries["s1"] = libraryFixture("s1")
	host.libraries["s2"] = libraryFixture("s2")
	colors := []color.RGBA{
		{R: 200, G: 40, B: 40, A: 255},
		{R: 40, G: 160, B: 90, A: 255},
		{R: 50, G: 80, B: 210, A: 255},
	}
	items := make([]pluginsdk.MediaServerLibraryItem, 0, 3)
	for i, c := range colors {
		id := fmt.Sprintf("item-%d", i+1)
		items = append(items, pluginsdk.MediaServerLibraryItem{
			ID: id, Name: id, HasPrimary: true, PrimaryTag: "ptag-" + id, BackdropCount: 0,
		})
		host.images[imageKey("s1", id, "Primary")] = testJPEG(t, c, 64, 64)
	}
	host.items["s1|s1-movies"] = &pluginsdk.MediaServerLibraryItemsResponse{
		LibraryID: "s1-movies", Total: 3, SortBy: "Random", Items: items,
	}
	base := map[string]any{
		"selected_servers":   []any{"s1"},
		"library_targets":    []any{`["s1","s1-movies"]`},
		"cover_style_base":   styleSingle,
		"resolution":         "custom",
		"custom_width":       320,
		"custom_height":      180,
		"source_limit":       2,
		"jpeg_quality":       80,
		"title_config":       "电影=电影|MOVIES",
		"zh_font_size":       60,
		"en_font_size":       28,
		"background_grain":   0,
		"blur_radius":        8,
		"clean_images":       true,
		"save_recent_covers": true,
		"skip_unchanged":     true,
		"max_libraries":      10,
	}
	for k, v := range cfg {
		base[k] = v
	}
	p := initTestPlugin(t, host, base)
	return host, p
}
