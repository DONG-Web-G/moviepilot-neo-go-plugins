package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	coverenc "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/encoding"
	coverhistory "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/history"
	coverrender "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/render"
)

// coverResult 对应上游一次生成的结果结构（同时作为 summary items 与最新状态）。
type coverResult struct {
	LibraryID       string `json:"library_id"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	SHA256          string `json:"sha256,omitempty"`
	Bytes           int64  `json:"bytes,omitempty"`
	SourceImages    int    `json:"source_images,omitempty"`
	SourceSignature string `json:"source_signature,omitempty"`
	ItemCount       int    `json:"item_count,omitempty"`
	Style           string `json:"style,omitempty"`
	Format          string `json:"format,omitempty"`
	Resolution      string `json:"resolution,omitempty"`
	OutputPath      string `json:"output_path,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

type generationError struct {
	LibraryID string `json:"library_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Error     string `json:"error"`
}

type generationSummary struct {
	Status         string              `json:"status,omitempty"`
	Reason         string              `json:"reason,omitempty"`
	ServerID       string              `json:"server_id,omitempty"`
	DryRun         bool                `json:"dry_run"`
	LibraryCount   int                 `json:"library_count"`
	GeneratedCount int                 `json:"generated_count"`
	UpdatedCount   int                 `json:"updated_count"`
	PreviewCount   int                 `json:"preview_count"`
	UnchangedCount int                 `json:"unchanged_count"`
	SkippedCount   int                 `json:"skipped_count"`
	ErrorCount     int                 `json:"error_count"`
	Items          []coverResult       `json:"items"`
	Errors         []generationError   `json:"errors"`
	ServerIDs      []string            `json:"server_ids"`
	CleanupErrors  []map[string]string `json:"cleanup_errors,omitempty"`
}

type generationRun struct {
	plugin        *Plugin
	ctx           context.Context
	cfg           Config
	rawConfig     map[string]any
	host          hostAPI
	state         *stateStore
	cache         *sourceCache
	history       *coverhistory.Store
	dataDir       string
	tempDir       string
	coversRoot    string
	outputDir     string
	fontDir       string
	dryRun        bool
	skipUnchanged bool
	animated      bool
	style         string
	imageFormat   string
	frameCount    int
	serverID      string
	// targetLibraries 非 nil 时只处理其中命中的服务器/媒体库（事件按媒体定位后的结果）。
	targetLibraries map[string]map[string]bool
	results         []coverResult
	errors          []generationError
	cleanupErrs     []map[string]string
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (p *Plugin) runGeneration(ctx context.Context, trigger string, targetLibraries map[string]map[string]bool) (*generationSummary, error) {
	if !p.genMu.TryLock() {
		return nil, errors.New("已有封面生成任务正在运行，请稍后重试")
	}
	defer p.genMu.Unlock()

	cfg := p.currentConfig()
	if trigger == "scheduled" && !cfg.Enabled {
		return &generationSummary{
			Status: "skipped", Reason: "scheduled_generation_disabled",
			ServerIDs: append([]string{}, cfg.SelectedServers...),
			Items:     []coverResult{}, Errors: []generationError{},
		}, nil
	}
	api := p.hostAPI()
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	dataDir, tempDir := p.dataPaths()
	state := p.state
	if state == nil {
		var err error
		state, err = newStateStore(dataDir)
		if err != nil {
			return nil, err
		}
	}
	cache, err := newSourceCache(dataDir)
	if err != nil {
		return nil, fmt.Errorf("初始化图片缓存失败: %w", err)
	}
	coversRoot := filepath.Join(dataDir, "covers")
	outputDir := filepath.Join(coversRoot, "output")
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建封面输出目录失败: %w", err)
	}
	hist, err := coverhistory.Open(coversRoot)
	if err != nil {
		return nil, fmt.Errorf("初始化封面历史失败: %w", err)
	}
	style, animated := cfg.StyleInfo()
	run := &generationRun{
		plugin: p, ctx: ctx, cfg: cfg, rawConfig: cfg.ToMap(), host: api, state: state, cache: cache,
		history: hist, dataDir: dataDir, tempDir: tempDir, coversRoot: coversRoot, outputDir: outputDir,
		fontDir: p.fontDir(), dryRun: cfg.DryRun, skipUnchanged: cfg.SkipUnchanged,
		animated: animated, style: style, imageFormat: cfg.EffectiveFormat(), serverID: "",
		targetLibraries: targetLibraries,
	}
	run.frameCount = 0
	if animated {
		run.frameCount = cfg.FrameCount()
	}
	summary, runErr := run.run()
	// 与上游一致：清理只在真正进入生成流程后执行（no_servers/no_libraries 早退不清理）。
	if summary == nil || summary.Status != "skipped" {
		run.cleanupResources()
	}
	if summary != nil {
		summary.CleanupErrors = run.cleanupErrs
	}
	return summary, runErr
}

func (r *generationRun) run() (*generationSummary, error) {
	requested := dedupeStrings(r.cfg.SelectedServers)
	if len(requested) == 0 {
		return r.skipped("no_servers_selected", requested), nil
	}
	servers, err := r.host.ListMediaServers(r.ctx)
	if err != nil {
		return nil, fmt.Errorf("读取媒体服务器列表失败: %w", err)
	}
	serverByID := map[string]pluginsdk.MediaServerSummary{}
	supported := map[string]bool{}
	for _, s := range servers {
		t := strings.ToLower(strings.TrimSpace(s.Type))
		if t != "emby" && t != "jellyfin" {
			continue
		}
		serverByID[s.ID] = s
		if s.Enabled {
			supported[s.ID] = true
		}
	}
	for _, id := range requested {
		if !supported[id] {
			return nil, errors.New("所选服务器已关闭、删除或类型不受支持，请重新选择已启用的 Emby 或 Jellyfin 服务器")
		}
	}
	selectedTargets, err := r.cfg.SelectedTargets()
	if err != nil {
		return nil, err
	}
	libraries, err := r.planLibraries(requested, selectedTargets, serverByID)
	if err != nil {
		return nil, err
	}
	// 上游 library_count 是扁平化后的媒体库总数，而不是服务器计划数。
	totalLibCount := 0
	for _, plan := range libraries {
		totalLibCount += len(plan.libraries)
	}
	if totalLibCount == 0 {
		return r.skipped("no_libraries", requested), nil
	}
	for _, plan := range libraries {
		r.serverID = plan.serverID
		for _, lib := range plan.libraries {
			r.processLibrary(lib)
		}
	}
	summary := r.summary(totalLibCount, requested)
	generated := summary.GeneratedCount
	if len(r.errors) > 0 && generated == 0 && summary.UnchangedCount == 0 {
		msg := r.errors[0].Error
		if msg == "" {
			msg = "封面生成失败"
		}
		return summary, errors.New(msg)
	}
	return summary, nil
}

type libraryPlan struct {
	serverID  string
	libraries []pluginsdk.MediaServerLibrary
}

func (r *generationRun) planLibraries(requested []string, selectedTargets map[string]map[string]bool, serverByID map[string]pluginsdk.MediaServerSummary) ([]libraryPlan, error) {
	remaining := clampInt(r.cfg.MaxLibraries, 1, 50)
	plans := make([]libraryPlan, 0)
	for _, serverID := range requested {
		if len(selectedTargets) > 0 {
			if _, ok := selectedTargets[serverID]; !ok {
				continue
			}
		}
		if r.targetLibraries != nil && len(r.targetLibraries[serverID]) == 0 {
			continue
		}
		libs, err := r.host.ListMediaServerLibraries(r.ctx, serverID)
		if err != nil {
			name := serverID
			if s, ok := serverByID[serverID]; ok && strings.TrimSpace(s.Name) != "" {
				name = s.Name
			}
			return nil, fmt.Errorf("%s：媒体库读取失败，请检查连接后重试", name)
		}
		chosen, err := r.chooseLibraries(serverID, libs, selectedTargets)
		if err != nil {
			return nil, err
		}
		if remaining <= 0 {
			break
		}
		if len(chosen) > remaining {
			chosen = chosen[:remaining]
		}
		// 上游保留空 chosen 的计划项（不进入媒体库生成，但参与 server_id 顺序）。
		plans = append(plans, libraryPlan{serverID: serverID, libraries: chosen})
		remaining -= len(chosen)
	}
	return plans, nil
}

func (r *generationRun) chooseLibraries(serverID string, libs []pluginsdk.MediaServerLibrary, selectedTargets map[string]map[string]bool) ([]pluginsdk.MediaServerLibrary, error) {
	if r.targetLibraries != nil {
		// 与上游 generation.py:_choose_libraries 的 target_libraries 分支一致：
		// 只保留事件定位到的媒体库，不再按 library_targets 校验其余库（定位阶段已与所选目标求交）。
		// 这里仍与 selectedTargets 求交作为防御，避免直接把未选中的库传入事件目标。
		want := r.targetLibraries[serverID]
		var allowed map[string]bool
		if len(selectedTargets) > 0 {
			allowed = selectedTargets[serverID]
		}
		out := make([]pluginsdk.MediaServerLibrary, 0, len(want))
		for _, lib := range libs {
			if want[lib.ID] && (allowed == nil || allowed[lib.ID]) {
				out = append(out, lib)
			}
		}
		return out, nil
	}
	if selectedTargets != nil && len(selectedTargets) > 0 {
		want := selectedTargets[serverID]
		existing := map[string]bool{}
		for _, lib := range libs {
			existing[lib.ID] = true
		}
		for id := range want {
			if !existing[id] {
				return nil, errors.New("所选媒体库已失效，请重新选择")
			}
		}
		out := make([]pluginsdk.MediaServerLibrary, 0, len(want))
		for _, lib := range libs {
			if want[lib.ID] {
				out = append(out, lib)
			}
		}
		return out, nil
	}
	if r.cfg.libraryTargetsPresent {
		return append([]pluginsdk.MediaServerLibrary(nil), libs...), nil
	}
	// 旧版 _selected_libraries：include_libraries 非空时覆盖 library_ids（而非并集），
	// 另支持旧配置 library_names，并按 max_libraries 做单服务器截断。
	maxLibraries := clampInt(r.cfg.MaxLibraries, 1, 50)
	idList := r.cfg.LibraryIDs
	if len(r.cfg.IncludeLibraries) > 0 {
		idList = r.cfg.IncludeLibraries
	}
	ids := map[string]bool{}
	for _, v := range idList {
		ids[v] = true
	}
	names := map[string]bool{}
	for _, v := range configStringsFromAny(r.cfg.extra["library_names"]) {
		if s := strings.TrimSpace(v); s != "" {
			names[s] = true
		}
	}
	out := make([]pluginsdk.MediaServerLibrary, 0, len(libs))
	for _, lib := range libs {
		if (len(ids) == 0 && len(names) == 0) || ids[lib.ID] || names[lib.Name] {
			out = append(out, lib)
			if len(out) >= maxLibraries {
				break
			}
		}
	}
	return out, nil
}

func (r *generationRun) skipped(reason string, servers []string) *generationSummary {
	if servers == nil {
		servers = []string{}
	}
	return &generationSummary{
		Status: "skipped", Reason: reason, ServerIDs: servers,
		Items: []coverResult{}, Errors: []generationError{},
	}
}

func (r *generationRun) summary(libraryCount int, serverIDs []string) *generationSummary {
	updated := 0
	preview := 0
	unchanged := 0
	skipped := 0
	for _, item := range r.results {
		switch item.Status {
		case "updated":
			updated++
		case "preview":
			preview++
		case "unchanged":
			unchanged++
		case "skipped":
			skipped++
		}
	}
	if r.results == nil {
		r.results = []coverResult{}
	}
	if r.errors == nil {
		r.errors = []generationError{}
	}
	return &generationSummary{
		ServerID: r.serverID, DryRun: r.dryRun, LibraryCount: libraryCount,
		GeneratedCount: updated + preview, UpdatedCount: updated, PreviewCount: preview,
		UnchangedCount: unchanged, SkippedCount: skipped, ErrorCount: len(r.errors), Items: r.results,
		Errors: r.errors, ServerIDs: serverIDs,
	}
}

func (r *generationRun) processLibrary(library pluginsdk.MediaServerLibrary) {
	libID := strings.TrimSpace(library.ID)
	libName := strings.TrimSpace(library.Name)
	if libName == "" {
		libName = "媒体库"
	}
	item, err := r.generateLibrary(library)
	if err != nil {
		r.recordFailure(libID, libName, err)
		return
	}
	if item.Status == "skipped" {
		// 空媒体库或条目均无可用图片：按「跳过」处理，不计失败、不写失败历史，
		// 保留上次封面状态（如存在）并记录 INFO 日志与新状态。
		r.results = append(r.results, item)
		if !r.dryRun {
			_ = r.state.Set(r.serverID, libID, coverRecord{
				Status: "skipped", Name: libName, ItemCount: item.ItemCount,
				Error: item.Detail, UpdatedAt: r.plugin.now().UTC().Format(time.RFC3339),
			})
		}
		pluginsdk.LogInfo(logTag+"跳过媒体库封面生成", map[string]any{
			"server": r.serverID, "library": libName, "reason": item.Reason, "detail": item.Detail,
		})
		return
	}
	r.results = append(r.results, item)
}

func (r *generationRun) recordFailure(libraryID, libraryName string, err error) {
	msg := err.Error()
	if len([]rune(msg)) > 500 {
		msg = string([]rune(msg)[:500])
	}
	r.history.Failure()
	_ = r.state.Set(r.serverID, libraryID, coverRecord{
		Status: "failed", Name: libraryName, Error: msg,
		UpdatedAt: r.plugin.now().UTC().Format(time.RFC3339),
	})
	pluginsdk.LogWarn(logTag+"生成媒体库封面失败", map[string]any{
		"server": r.serverID, "library": libraryName, "error": msg,
	})
	r.errors = append(r.errors, generationError{LibraryID: libraryID, Name: libraryName, Error: msg})
}

func (r *generationRun) generateLibrary(library pluginsdk.MediaServerLibrary) (coverResult, error) {
	libraryID := strings.TrimSpace(library.ID)
	libraryName := strings.TrimSpace(library.Name)
	if libraryName == "" {
		libraryName = "媒体库"
	}
	limit := minInt(50, r.cfg.SourceLimit*3)
	listing, err := r.host.ListMediaServerLibraryItems(r.ctx, r.serverID, libraryID, pluginsdk.MediaServerLibraryItemsQuery{
		Limit:        limit,
		IncludeTypes: r.cfg.ItemTypes(library),
		SortBy:       r.cfg.SortBy,
	})
	if err != nil {
		return coverResult{}, fmt.Errorf("读取媒体库条目失败: %w", err)
	}
	if listing == nil {
		return coverResult{}, errors.New("读取媒体库条目失败")
	}
	if listing.LibraryID != "" && listing.LibraryID != libraryID {
		return coverResult{}, errors.New("封面素材与目标媒体库不一致")
	}
	title, subtitle := r.cfg.Titles(library)
	signature := r.sourceSignature(library, title, subtitle, listing)
	previous, hasPrevious := r.state.Get(r.serverID, libraryID)
	intact := r.previousOutputIntact(previous)
	if signature != "" && hasPrevious && r.skipUnchanged && !r.dryRun && previous.Status == "updated" &&
		previous.SourceSignature == signature && intact {
		return coverResult{LibraryID: libraryID, Name: libraryName, Status: "unchanged"}, nil
	}
	images, failed, err := r.fetchCoverSources(listing.Items)
	if err != nil {
		return coverResult{}, err
	}
	if len(images) == 0 {
		if (failed || previous.SourceImages > 0) && !r.dryRun {
			return coverResult{}, errors.New("未读取到封面素材，保留上次封面")
		}
		// 空媒体库（Emby 仅返回空 Folder 占位、无 Movie/Series 条目）或无任何可用图片：
		// 属于可预期的空数据状态，跳过而不是失败（不计失败次数、不写失败历史）。
		reason, detail := "no_images", "媒体库条目均无可用图片（海报/背景图），已跳过"
		if len(listing.Items) == 0 {
			reason, detail = "empty_library", "媒体库暂无可处理条目（空库），已跳过"
		}
		return coverResult{
			LibraryID: libraryID, Name: libraryName, Status: "skipped",
			Reason: reason, Detail: detail, ItemCount: listing.Total,
		}, nil
	}
	cover, err := r.renderCover(library, title, subtitle, listing.Total, images)
	if err != nil {
		return coverResult{}, err
	}
	digest := sha256Hex(cover)
	unchanged := r.skipUnchanged && hasPrevious && previous.Status == "updated" && previous.SHA256 == digest
	if unchanged && intact && !r.dryRun {
		return coverResult{LibraryID: libraryID, Name: libraryName, Status: "unchanged"}, nil
	}
	suffix := formatSuffix(r.imageFormat)
	outputPath, err := coverenc.SaveLatest(r.outputDir, r.serverID, libraryID, suffix, cover)
	if err != nil {
		return coverResult{}, fmt.Errorf("保存封面成品失败: %w", err)
	}
	if unchanged {
		return coverResult{LibraryID: libraryID, Name: libraryName, Status: "unchanged"}, nil
	}
	result := coverResult{
		LibraryID: libraryID, Name: libraryName,
		Status: map[bool]string{true: "preview", false: "updated"}[r.dryRun],
		SHA256: digest, Bytes: int64(len(cover)), SourceImages: len(images),
		ItemCount: listing.Total, Style: r.resultStyle(), Format: r.imageFormat,
		Resolution: fmt.Sprintf("%dx%d", r.width(), r.height()),
		OutputPath: outputPath,
	}
	if signature != "" && !failed && len(images) == r.cfg.SourceLimit {
		result.SourceSignature = signature
	}
	if err := r.publishCover(libraryID, libraryName, cover, &result); err != nil {
		return coverResult{}, err
	}
	return result, nil
}

func (r *generationRun) resultStyle() string {
	if r.animated {
		return r.cfg.CoverStyleBase
	}
	return r.style
}

func (r *generationRun) width() int {
	w, _, _ := r.cfg.OutputSize()
	return w
}

func (r *generationRun) height() int {
	_, h, _ := r.cfg.OutputSize()
	return h
}

func formatSuffix(format string) string {
	switch format {
	case "jpeg":
		return "jpg"
	case "apng":
		return "png"
	case "gif":
		return "gif"
	case "webp":
		return "webp"
	default:
		return "jpg"
	}
}

func mimeForFormat(format string) string {
	switch format {
	case "jpeg":
		return "image/jpeg"
	case "apng":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	default:
		return "image/jpeg"
	}
}

func (r *generationRun) sourceSignature(library pluginsdk.MediaServerLibrary, title, subtitle string, listing *pluginsdk.MediaServerLibraryItemsResponse) string {
	if listing == nil {
		return ""
	}
	tags := make([][]any, 0, len(listing.Items))
	anyImage := false
	for _, item := range listing.Items {
		primary := ""
		if item.HasPrimary {
			primary = item.PrimaryTag
			if primary == "" {
				return ""
			}
		}
		backdrop := ""
		if item.BackdropCount > 0 {
			backdrop = item.BackdropTag
			if backdrop == "" {
				return ""
			}
		}
		if primary != "" || backdrop != "" {
			anyImage = true
		}
		tags = append(tags, []any{item.ID, primary, backdrop})
	}
	if !anyImage {
		return ""
	}
	// 上游 inputs 中的 self.config 是 ArtworkGenerationRun 构造时改写后的配置：
	// style 为内部渲染样式、show_count 取 show_item_count、use_primary 覆盖 image_sources，
	// include_libraries 非空时覆盖并排序 library_ids。
	sigCfg := r.cfg.ToMap()
	if len(r.cfg.IncludeLibraries) > 0 {
		ids := append([]string(nil), r.cfg.IncludeLibraries...)
		sort.Strings(ids)
		sigCfg["library_ids"] = ids
	}
	sigCfg["style"] = r.style
	sigCfg["show_count"] = r.cfg.ShowItemCount
	if r.cfg.UsePrimary {
		sigCfg["image_sources"] = []string{"Primary", "Backdrop"}
	}
	inputs := []any{
		r.serverID, library.ID, []string{title, subtitle}, listing.Total,
		sigCfg, tags, pluginVersion,
	}
	return sha256Hex([]byte(stableJSON(inputs)))
}

func configStringsFromAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) != "" {
			return []string{v}
		}
	}
	return nil
}

type fetchOutcome struct {
	data   []byte
	failed bool
}

func (r *generationRun) fetchCoverSources(items []pluginsdk.MediaServerLibraryItem) (images [][]byte, failed bool, err error) {
	limit := clampInt(r.cfg.SourceLimit, 1, 12)
	unique := make([]pluginsdk.MediaServerLibraryItem, 0, len(items))
	seenItems := map[string]bool{}
	for _, item := range items {
		if strings.TrimSpace(item.ID) == "" || seenItems[item.ID] {
			continue
		}
		seenItems[item.ID] = true
		unique = append(unique, item)
	}
	if len(unique) > limit*3 {
		unique = unique[:limit*3]
	}
	sources := r.cfg.EffectiveImageSources()
	seenBytes := map[string]bool{}
	images = make([][]byte, 0, limit)
	candidates := unique
	for len(candidates) > 0 && len(images) < limit {
		size := minInt(4, limit-len(images))
		if size > len(candidates) {
			size = len(candidates)
		}
		batch := candidates[:size]
		candidates = candidates[size:]
		outcomes := make([]fetchOutcome, len(batch))
		var wg sync.WaitGroup
		for i, item := range batch {
			wg.Add(1)
			go func(idx int, it pluginsdk.MediaServerLibraryItem) {
				defer wg.Done()
				outcomes[idx] = r.fetchOneItem(it, sources)
			}(i, item)
		}
		wg.Wait()
		for _, out := range outcomes {
			if out.failed {
				failed = true
			}
			if len(out.data) == 0 {
				continue
			}
			hash := sha256Hex(out.data)
			if seenBytes[hash] {
				continue
			}
			seenBytes[hash] = true
			images = append(images, out.data)
			if len(images) >= limit {
				break
			}
		}
	}
	return images, failed, nil
}

func (r *generationRun) fetchOneItem(item pluginsdk.MediaServerLibraryItem, sources []string) fetchOutcome {
	out := fetchOutcome{}
	for _, imageType := range sources {
		if imageType == "Backdrop" && item.BackdropCount == 0 {
			continue
		}
		if imageType == "Primary" && !item.HasPrimary {
			continue
		}
		tag := ""
		switch imageType {
		case "Primary":
			tag = item.PrimaryTag
		case "Backdrop":
			tag = item.BackdropTag
		}
		data, err := r.fetchImage(item.ID, imageType, tag)
		if err != nil {
			out.failed = true
			pluginsdk.LogDebug(logTag+"读取媒体服务器图片失败", map[string]any{
				"server": r.serverID, "item": item.ID, "type": imageType, "error": err.Error(),
			})
			continue
		}
		if len(data) == 0 {
			out.failed = true
			continue
		}
		out.data = data
		return out
	}
	return out
}

func (r *generationRun) fetchImage(itemID, imageType, tag string) ([]byte, error) {
	key := ""
	if tag != "" && !r.cfg.CleanImages {
		key = sourceCacheKey(r.serverID, itemID, imageType, tag)
		if data, ok := r.cache.read(key); ok {
			return data, nil
		}
	}
	resp, err := r.host.GetMediaServerItemImage(r.ctx, r.serverID, itemID, pluginsdk.MediaServerItemImageQuery{
		Type: imageType, Tag: tag,
	})
	if err != nil && pluginsdk.IsResponseTooLarge(err) {
		// IsResponseTooLarge 只可能来自这一步 GetMediaServerItemImage 的响应体超限（宿主单图 8 MiB 或客户端读取上限），
		// 与 SetMediaServerLibraryPrimaryImage 的上传 413 无关。首次请求 MaxWidth=0 为原图，重试设置正数 max_width
		// 是让 Emby/Jellyfin 等比缩小；若较宽首档仍超限则按严格递减阶梯继续降宽（有界，最多 len(ladder) 次）。
		// max_width 仅降低素材传输体积，不改变上游素材选取、顺序与构图比例；失败仍返回错误且不写负缓存。
		for _, maxWidth := range maxWidthRetryLadder(r.width()) {
			if r.ctx != nil && r.ctx.Err() != nil {
				return nil, r.ctx.Err()
			}
			pluginsdk.LogDebug(logTag+"原图响应超过安全读取上限，按 max_width 等比缩图重试", map[string]any{
				"server": r.serverID, "item": itemID, "type": imageType, "max_width": maxWidth,
			})
			var retryResp *pluginsdk.MediaServerItemImageResponse
			retryResp, err = r.host.GetMediaServerItemImage(r.ctx, r.serverID, itemID, pluginsdk.MediaServerItemImageQuery{
				Type: imageType, Tag: tag, MaxWidth: maxWidth,
			})
			if err == nil {
				resp = retryResp
				break
			}
			if !pluginsdk.IsResponseTooLarge(err) {
				// 权限/参数/超时等非超限错误立即返回，不消耗剩余缩图档位。
				break
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if resp == nil || len(resp.Data) == 0 {
		return nil, errors.New("图片响应为空")
	}
	if len(resp.Data) > int(pluginsdk.MaxMediaServerItemImageBytes) {
		return nil, errors.New("图片超过 8 MiB 安全上限")
	}
	if key != "" {
		if err := r.cache.write(key, resp.Data); err != nil {
			pluginsdk.LogDebug(logTag+"封面图片缓存写入失败", map[string]any{"error": err.Error()})
		}
	}
	return resp.Data, nil
}

func (r *generationRun) renderCover(library pluginsdk.MediaServerLibrary, title, subtitle string, itemCount int, images [][]byte) ([]byte, error) {
	width, height, animated := r.cfg.OutputSize()
	quality := r.cfg.JPEGQuality
	opts := buildRenderOptions(r.cfg, title, subtitle, itemCount, width, height, r.fontDir, quality)
	if animated {
		opts.AnimationFormat = r.imageFormat
	}
	renderer, err := coverrender.New(opts)
	if err != nil {
		return nil, err
	}
	if !animated {
		img, err := renderer.RenderStatic(images)
		if err != nil {
			return nil, err
		}
		return encodeJPEG(img, quality)
	}
	encOpts := coverenc.Options{
		Width: width, Height: height, Format: r.imageFormat,
		GIFColors: r.cfg.AnimationColors, Seconds: r.cfg.AnimationDuration,
		FrameCount: r.frameCount, FFmpegPath: coverenc.DetectFFmpeg(),
		TempDir: r.tempDir, Timeout: 15 * time.Minute, MaxBytes: 20 << 20,
	}
	return coverenc.EncodeAnimated(r.ctx, encOpts, func(emit func(int, image.Image) error) error {
		return renderer.RenderAnimated(r.ctx, images, emit)
	})
}

func (r *generationRun) previousOutputIntact(rec coverRecord) bool {
	if rec.OutputPath == "" || rec.Bytes <= 0 {
		return false
	}
	absOut, err1 := filepath.Abs(r.outputDir)
	absPath, err2 := filepath.Abs(rec.OutputPath)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absOut, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	info, err := os.Lstat(absPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	return info.Size() == rec.Bytes
}

func (r *generationRun) publishCover(libraryID, libraryName string, cover []byte, result *coverResult) error {
	if !r.dryRun {
		resp, err := uploadPrimaryImageWithFallback(r.ctx, r.host, r.serverID, libraryID, cover, mimeForFormat(r.imageFormat))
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
	}
	rec := coverRecord{
		Status: result.Status, OutputPath: result.OutputPath, SHA256: result.SHA256,
		Bytes: result.Bytes, SourceImages: result.SourceImages, SourceSignature: result.SourceSignature,
		ItemCount: result.ItemCount, Name: libraryName, Style: result.Style, Format: result.Format,
		Resolution: result.Resolution, UpdatedAt: r.plugin.now().UTC().Format(time.RFC3339),
	}
	if err := r.state.Set(r.serverID, libraryID, rec); err != nil {
		pluginsdk.LogWarn(logTag+"保存封面状态失败", map[string]any{"error": err.Error()})
	}
	row := coverhistory.Row{
		ServerID: r.serverID, Suffix: formatSuffix(r.imageFormat), Status: result.Status,
		Style: result.Style, Format: result.Format, LibraryID: libraryID, Name: libraryName,
		SourceImages: result.SourceImages, ItemCount: result.ItemCount,
	}
	if _, err := r.history.Add(row, cover, r.cfg.SaveRecentCovers, r.cfg.CoversHistoryLimitPerLibrary); err != nil {
		pluginsdk.LogWarn(logTag+"写入封面历史失败", map[string]any{"error": err.Error()})
		r.cleanupErrs = append(r.cleanupErrs, map[string]string{"setting": "history", "error": err.Error()})
	}
	return nil
}

func (r *generationRun) cleanupResources() {
	if r.cfg.CleanImages {
		if err := r.cache.clear(); err != nil {
			r.cleanupErrs = append(r.cleanupErrs, map[string]string{"setting": "clean_images", "error": err.Error()})
		}
	}
	if r.cfg.CleanFonts {
		// 本项目内置 Noto CJK 字体；仅清理用户目录中的同名缓存（若存在），不删除用户自带可选字体。
		p := filepath.Join(r.fontDir, "NotoSansCJKsc-Regular.otf")
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.cleanupErrs = append(r.cleanupErrs, map[string]string{"setting": "clean_fonts", "error": err.Error()})
		}
	}
}
