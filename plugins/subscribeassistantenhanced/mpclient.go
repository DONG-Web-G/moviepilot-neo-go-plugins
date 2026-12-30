package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/subscribeassistantenhanced/internal/webui"
)

// DownloadHistoryRow mirrors MP-Go /api/v1/history/download records.
type DownloadHistoryRow struct {
	ID          int64  `json:"id"`
	SubscribeID int64  `json:"subscribe_id,omitempty"`
	Path        string `json:"path,omitempty"`
	Type        string `json:"type,omitempty"`
	Title       string `json:"title,omitempty"`
	Year        string `json:"year,omitempty"`
	TMDBID      int    `json:"tmdbid,omitempty"`
	// MediaSource/MediaID 为宿主 #537 (history.media_identity.v1) 投影的只读规范媒体身份；
	// 兼容旧 REST 载荷时可能为空，匹配逻辑必须保留 TMDBID/标题回退。
	MediaSource   string `json:"media_source,omitempty"`
	MediaID       string `json:"media_id,omitempty"`
	IMDBID        string `json:"imdbid,omitempty"`
	DoubanID      string `json:"doubanid,omitempty"`
	Seasons       string `json:"seasons,omitempty"`
	Episodes      string `json:"episodes,omitempty"`
	Date          string `json:"date,omitempty"`
	Downloader    string `json:"downloader,omitempty"`
	DownloadHash  string `json:"download_hash,omitempty"`
	TorrentName   string `json:"torrent_name,omitempty"`
	TorrentDesc   string `json:"torrent_description,omitempty"`
	TorrentSite   string `json:"torrent_site,omitempty"`
	EpisodeGroup  string `json:"episode_group,omitempty"`
	Note          any    `json:"note,omitempty"`
	VersionRuleID string `json:"version_rule_id,omitempty"`
}

// HostAPI abstracts all external host / MP REST / TMDB / Downloader calls so tests can inject mocks.
type HostAPI interface {
	ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error)
	GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error)
	UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error
	CreateSubscribe(ctx context.Context, payload map[string]any) (int64, error)
	DeleteSubscribe(ctx context.Context, id int64) error
	ArchiveSubscribeHistory(ctx context.Context, sub *SubscribeRecord) error
	ForceSearchSubscribe(ctx context.Context, id int64) error
	RecomputeSubscribeProgress(ctx context.Context, id int64) error
	GetSubscribeDecisions(ctx context.Context, id int64) (*SubscribeDecisionSummary, error)
	ListSubscribeHistory(ctx context.Context, mtype string, limit int) ([]*SubscribeRecord, error)
	DownloadDirectories(ctx context.Context) ([]DownloadDirectory, error)
	GetDefaultTVSubscribeMode(ctx context.Context) (bestVersion bool, bestVersionFull bool)

	FetchMediaInfo(ctx context.Context, sub *SubscribeRecord) (*MediaInfo, error)
	FetchTMDBEpisodes(ctx context.Context, tmdbID int, season int, episodeGroup string) ([]TMDBEpisode, error)
	CheckMediaExists(ctx context.Context, sub *SubscribeRecord) (exists bool, existingEps []int, missingEps []int, err error)
	RecognizeTitle(ctx context.Context, title, subtitle, mediaType string) (*MediaInfo, error)

	ListDownloadersSnapshot(ctx context.Context) (map[string][]NormalizedTorrent, map[string]error)
	DeleteTorrent(ctx context.Context, downloader, hash string, deleteFiles bool) (bool, error)
	ListDownloadHistory(ctx context.Context, count int) ([]DownloadHistoryRow, error)
	ListTransferHistory(ctx context.Context, title string, count int) ([]TransferHistoryEntry, error)
	DeleteTransferHistory(ctx context.Context, id int64, deleteSrc, deleteDest, deleteSTRM bool) error
	ListLastSearchCandidates(ctx context.Context) ([]DecisionCandidateBrief, error)

	SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error
}

// hostMediaFileDeleter 按存储与文件路径删除旧媒体文件（两阶段订阅清理 Stage 2 使用）。
// 宿主 DeleteTransferHistory 在 Stage 1 已删除历史记录行，Stage 2 不能再用同一 ID 调历史删除接口，
// 必须改用 /host/v1/storage/delete-file 按已保存的目标文件路径幂等删除。文件已不存在视为成功。
type hostMediaFileDeleter interface {
	DeleteMediaFile(ctx context.Context, storage, path string) (bool, error)
}

// hostSubscribeMutationAPI 是宿主受控订阅变更能力（新版 Neo 提供；旧宿主不实现时调用方回退 REST/PUT）。
type hostSubscribeMutationAPI interface {
	HostBackfillSubscribeEpisodes(ctx context.Context, subID int64, episodes []int, markBestSatisfied bool) (bool, error)
	HostMutateBestVersion(ctx context.Context, subID int64, action string, episodes []int, archiveIfComplete bool) (bool, error)
}

// hostSubscribeVersionedMutationAPI 是带版本维度的宿主受控订阅变更能力（v1.0.15 SDK 已包含 version_id 字段）。
// 多版本订阅执行 rollback 时必须透传 version_id，否则宿主空版本语义会作用于全部启用版本，
// 误清其它版本的优先级与显式达标标记。
type hostSubscribeVersionedMutationAPI interface {
	HostBackfillSubscribeEpisodesVersioned(ctx context.Context, subID int64, episodes []int, versionID string, markBestSatisfied bool) (bool, error)
	HostMutateBestVersionVersioned(ctx context.Context, subID int64, action string, episodes []int, versionID string, archiveIfComplete bool) (bool, error)
}

// hostRollbackEpisodesResult 描述受控回退已完成集数的结果：
// Applied=宿主具备能力且调用成功（Changed=false 表示目标集本不在已完成列表，幂等无需回退）。
type hostRollbackEpisodesResult struct {
	Applied bool
	Changed bool
	Removed []int
	Updated *pluginsdk.SubscribeItem
}

// hostSubscribeRollbackAPI 是 Neo main（PR #438，能力标识 subscribe.rollback_episodes.v1）新增的受控已完成集数回退能力；
// 旧宿主（v1.0.15 及以前）不走该接口，调用方按 Applied=false,err=nil 回退既有兼容路径。
type hostSubscribeRollbackAPI interface {
	HostRollbackSubscribeEpisodes(ctx context.Context, subID int64, episodes []int, versionID string) (hostRollbackEpisodesResult, error)
}

// MPClient is the production HostAPI implementation combining HostClient UDS + local MP REST + TMDB NetFetch.
type MPClient struct {
	host    *pluginsdk.HostClient
	httpCli *http.Client
	getCfg  func() Config
	// allowLegacyREST is deliberately false in production.  It is only enabled
	// by isolated unit-test fixtures that exercise the pre-UDS compatibility
	// parser; a running plugin must never fall back to the host's local REST API.
	allowLegacyREST bool
	// taskIDsProvider 返回插件本地任务存在且可能处于暂停(S)/待定(P)的订阅 ID，
	// 用于补齐宿主 /host/v1/subscribes 仅返回 N/R/H 的缺口（v1.0.15 行为）。
	taskIDsProvider func(context.Context) []int64

	cacheMu     sync.RWMutex
	tmdbCache   map[string]cachedEntry
	epCache     map[string]cachedEntry
	lastSearchC []DecisionCandidateBrief
	lastSearchT time.Time

	// hostFeatures 缓存宿主 /host/v1/capabilities 探测结果，避免每次受控回退都重复请求能力端点。
	featureMu       sync.Mutex
	hostFeatures    map[string]bool
	hostFeaturesSet bool
}

type cachedEntry struct {
	val    any
	expire time.Time
}

func NewMPClient(host *pluginsdk.HostClient, getCfg func() Config) *MPClient {
	return &MPClient{
		host:      host,
		httpCli:   &http.Client{Timeout: 25 * time.Second},
		getCfg:    getCfg,
		tmdbCache: map[string]cachedEntry{},
		epCache:   map[string]cachedEntry{},
	}
}

func (c *MPClient) SetHost(host *pluginsdk.HostClient) {
	c.cacheMu.Lock()
	c.host = host
	c.cacheMu.Unlock()
	c.featureMu.Lock()
	c.hostFeatures = nil
	c.hostFeaturesSet = false
	c.featureMu.Unlock()
}

// hostFeature 返回宿主是否宣告指定能力特性；成功探测后缓存结果，探测失败不缓存以便下次重试。
func (c *MPClient) hostFeature(ctx context.Context, feature string) bool {
	h := c.hostClient()
	if h == nil {
		return false
	}
	c.featureMu.Lock()
	defer c.featureMu.Unlock()
	if !c.hostFeaturesSet {
		caps, err := h.GetHostCapabilities(ctx)
		if err != nil || caps == nil {
			return false
		}
		c.hostFeatures = make(map[string]bool, len(caps.Features))
		for _, f := range caps.Features {
			c.hostFeatures[f] = true
		}
		c.hostFeaturesSet = true
	}
	return c.hostFeatures[feature]
}

// SetTaskIDsProvider 注入本地任务订阅 ID 提供器，供 ListAllSubscribes 补查暂停/待定订阅。
func (c *MPClient) SetTaskIDsProvider(fn func(context.Context) []int64) {
	c.cacheMu.Lock()
	c.taskIDsProvider = fn
	c.cacheMu.Unlock()
}

func (c *MPClient) hostClient() *pluginsdk.HostClient {
	c.cacheMu.RLock()
	h := c.host
	c.cacheMu.RUnlock()
	return h
}

func (c *MPClient) apiBaseAndToken() (string, string) {
	cfg := c.getCfg()
	base := strings.TrimRight(nonEmptyOr(cfg.MPAPIURL, defaultMPAPIURL), "/")
	token := strings.TrimSpace(cfg.MPAPIToken)
	return base, token
}

func (c *MPClient) doMP(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	// Production plugins must use the scoped UDS HostClient.  The local REST
	// path is available only to explicit host-less unit-test fixtures and can
	// never be reached by a normal NewPlugin/Init runtime.
	if c.hostClient() != nil || !c.allowLegacyREST {
		return nil, 0, fmt.Errorf("宿主能力桥请求失败：禁止插件直连本机 REST API (%s)", path)
	}
	base, token := c.apiBaseAndToken()
	if token == "" {
		return nil, 0, fmt.Errorf("未配置显式 MP API Token；请改用宿主能力桥")
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-API-KEY", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	rawResp, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if rerr != nil {
		return nil, resp.StatusCode, rerr
	}
	return rawResp, resp.StatusCode, nil
}

func (c *MPClient) ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
	// 优先宿主 UDS 订阅桥（Neo v1.0.15 SubscribeItem 已含完整字段，且不依赖本机 REST Token/端口）。
	if h := c.hostClient(); h != nil {
		if items, herr := h.ListAllSubscribes(ctx, ""); herr == nil {
			out := make([]*SubscribeRecord, 0, len(items))
			seen := make(map[int64]bool, len(items))
			for _, it := range items {
				if rec := subscribeRecordFromHostItem(it); rec != nil && rec.ID > 0 {
					out = append(out, rec)
					seen[rec.ID] = true
				}
			}
			// 宿主 v1.0.15 的 /host/v1/subscribes 只返回活跃态 N/R/H，暂停(S)/待定(P)订阅不会出现；
			// 对插件本地仍持有任务（暂停记录/待定保护）的订阅逐条回查补齐，避免后续误判“订阅消失”清空任务。
			c.cacheMu.RLock()
			provider := c.taskIDsProvider
			c.cacheMu.RUnlock()
			if provider != nil {
				for _, id := range provider(ctx) {
					if id <= 0 || seen[id] {
						continue
					}
					if it, gerr := h.GetSubscribe(ctx, id); gerr == nil && it != nil && it.ID != 0 {
						if rec := subscribeRecordFromHostItem(*it); rec != nil {
							out = append(out, rec)
							seen[id] = true
						}
					}
				}
			}
			return filterNilSubscribes(out), nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/subscribe", nil)
	if err == nil && code == http.StatusOK {
		var list []*SubscribeRecord
		if json.Unmarshal(raw, &list) == nil && list != nil {
			return filterNilSubscribes(list), nil
		}
		var env struct {
			Data []*SubscribeRecord `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Data != nil {
			return filterNilSubscribes(env.Data), nil
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("获取订阅列表失败 (HTTP %d)", code)
}

func (c *MPClient) GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error) {
	if id <= 0 {
		return nil, nil
	}
	// Neo v1.0.15 提供受控单条订阅读取（含完整字段），优先宿主 UDS 能力桥。
	if h := c.hostClient(); h != nil {
		if it, herr := h.GetSubscribe(ctx, id); herr == nil && it != nil && it.ID != 0 {
			return subscribeRecordFromHostItem(*it), nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d", id), nil)
	if err == nil && code == http.StatusNotFound {
		return nil, nil
	}
	if err == nil && code >= 200 && code < 300 {
		var rec SubscribeRecord
		if uerr := json.Unmarshal(raw, &rec); uerr == nil && rec.ID != 0 {
			return &rec, nil
		}
		// 兼容 {"success":true,"data":{...}} 包装响应，避免把有效订阅误判为不存在。
		var env struct {
			Data *SubscribeRecord `json:"data"`
		}
		if uerr := json.Unmarshal(raw, &env); uerr == nil && env.Data != nil && env.Data.ID != 0 {
			return env.Data, nil
		}
	}
	// REST 不可用或返回异常时回退宿主 subscribe:read 列表接口，按 ID 读取。
	if h := c.hostClient(); h != nil {
		if items, herr := h.ListSubscribes(ctx, ""); herr == nil {
			for _, it := range items {
				if it.ID == id {
					return subscribeRecordFromHostItem(it), nil
				}
			}
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if code >= 200 && code < 300 {
		return nil, fmt.Errorf("GET /api/v1/subscribe/%d 响应缺少订阅记录", id)
	}
	return nil, fmt.Errorf("GET /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
}

func (c *MPClient) UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	var hostErr error
	if h := c.hostClient(); h != nil {
		req, supported, unsupported := updateSubscribeRequestFromPatch(id, patch)
		if supported > 0 {
			res, herr := h.UpdateSubscribe(ctx, req)
			switch {
			case herr == nil && res != nil && res.Success:
				if len(unsupported) == 0 {
					return nil
				}
				// 白名单配置字段已由宿主受控接口生效；受保护运行态字段（episode_priority/current_priority/
				// completed_episodes 等）尝试旧 REST 兼容路径，新宿主严格 422 拒绝时保留已成功的配置变更。
				if rerr := c.updateSubscribeViaREST(ctx, id, patch); rerr != nil {
					return fmt.Errorf("宿主已更新受支持字段，但受保护字段回退失败: %w", rerr)
				}
				return nil
			case herr != nil:
				hostErr = herr
			case res != nil && strings.TrimSpace(res.Message) != "":
				hostErr = fmt.Errorf("%s", strings.TrimSpace(res.Message))
			}
		}
	}
	if err := c.updateSubscribeViaREST(ctx, id, patch); err == nil {
		return nil
	} else if hostErr != nil {
		return fmt.Errorf("宿主更新订阅失败: %v；本机 API 回退失败: %v", hostErr, err)
	} else {
		return err
	}
}

func (c *MPClient) updateSubscribeViaREST(ctx context.Context, id int64, patch map[string]any) error {
	payload := make(map[string]any, len(patch)+1)
	for k, v := range patch {
		payload[k] = v
	}
	payload["id"] = id
	raw, code, err := c.doMP(ctx, http.MethodPut, fmt.Sprintf("/api/v1/subscribe/%d", id), payload)
	if err == nil && code >= 200 && code < 300 {
		if aerr := mpAPIResponseError(raw); aerr == nil {
			return nil
		}
	}
	// REST 不可用/失败时，仅状态切换可回退宿主能力桥 SetSubscribeState（subscribe:write），
	// 避免无本机 API Token 时暂停/恢复完全失效。
	if len(patch) == 1 {
		if st, ok := patch["state"].(string); ok {
			st = strings.ToUpper(strings.TrimSpace(st))
			if st == "S" || st == "R" {
				if h := c.hostClient(); h != nil {
					if res, herr := h.SetSubscribeState(ctx, pluginsdk.SetSubscribeStateRequest{IDs: []int64{id}, State: st}); herr == nil && res != nil {
						if _, failed := res.FailedIDs[id]; !failed {
							return nil
						}
					}
				}
			}
		}
	}
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("PUT /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		return fmt.Errorf("PUT /api/v1/subscribe/%d 失败: %w", id, aerr)
	}
	return nil
}

func (c *MPClient) CreateSubscribe(ctx context.Context, payload map[string]any) (int64, error) {
	var hostErr error
	if h := c.hostClient(); h != nil {
		if req, ok := addSubscribeRequestFromPayload(payload); ok {
			res, herr := h.CreateSubscribe(ctx, pluginsdk.CreateSubscribeRequest(req))
			switch {
			case herr == nil && res != nil && res.Success && res.SubscribeID > 0:
				// 宿主 AddSubscribeRequest 暂未覆盖 upgrade_min_delta/include_variants/include_variant_types/version_mode，
				// 创建成功后立即通过受控 UpdateSubscribe 补齐（失败不回收已创建订阅，保留已生效部分）。
				if follow := createSubscribeFollowUpPatch(payload); len(follow) > 0 {
					if ureq, supported, _ := updateSubscribeRequestFromPatch(res.SubscribeID, follow); supported > 0 {
						_, _ = h.UpdateSubscribe(ctx, ureq)
					}
				}
				return res.SubscribeID, nil
			case herr == nil && res != nil && strings.TrimSpace(res.Message) != "":
				hostErr = fmt.Errorf("%s", strings.TrimSpace(res.Message))
			case herr == nil:
				hostErr = fmt.Errorf("宿主创建订阅响应缺少订阅 ID")
			default:
				hostErr = herr
			}
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodPost, "/api/v1/subscribe", payload)
	if err != nil {
		if hostErr != nil {
			return 0, fmt.Errorf("宿主创建订阅失败: %v；本机 API 回退失败: %v", hostErr, err)
		}
		return 0, err
	}
	if code < 200 || code >= 300 {
		restErr := fmt.Errorf("POST /api/v1/subscribe 返回 HTTP %d: %s", code, strings.TrimSpace(string(raw)))
		if hostErr != nil {
			return 0, fmt.Errorf("宿主创建订阅失败: %v；%v", hostErr, restErr)
		}
		return 0, restErr
	}
	var resp struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
		ID int64 `json:"id"`
	}
	if json.Unmarshal(raw, &resp) == nil {
		if resp.Data.ID > 0 {
			return resp.Data.ID, nil
		}
		if resp.ID > 0 {
			return resp.ID, nil
		}
		if !resp.Success {
			msg := strings.TrimSpace(resp.Message)
			if msg == "" {
				msg = "添加订阅失败"
			}
			if hostErr != nil {
				return 0, fmt.Errorf("宿主创建订阅失败: %v；%s", hostErr, msg)
			}
			return 0, fmt.Errorf("%s", msg)
		}
		if hostErr != nil {
			return 0, fmt.Errorf("宿主创建订阅失败: %v；添加订阅响应缺少订阅 ID", hostErr)
		}
		return 0, fmt.Errorf("添加订阅响应缺少订阅 ID")
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		if hostErr != nil {
			return 0, fmt.Errorf("宿主创建订阅失败: %v；%v", hostErr, aerr)
		}
		return 0, aerr
	}
	return 0, fmt.Errorf("解析添加订阅响应失败")
}

func (c *MPClient) DeleteSubscribe(ctx context.Context, id int64) error {
	var hostErr error
	if h := c.hostClient(); h != nil {
		if res, herr := h.RemoveSubscribes(ctx, []int64{id}); herr == nil && res != nil {
			if msg, failed := res.FailedIDs[id]; failed {
				low := strings.ToLower(strings.TrimSpace(msg))
				if strings.Contains(msg, "不存在") || strings.Contains(low, "not found") || strings.Contains(low, "no such") {
					return nil
				}
				hostErr = fmt.Errorf("%s", strings.TrimSpace(msg))
			} else {
				return nil
			}
		} else if herr != nil {
			hostErr = herr
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/subscribe/%d", id), nil)
	if err != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主删除订阅失败: %v；本机 API 回退失败: %v", hostErr, err)
		}
		return err
	}
	if code == http.StatusNotFound {
		return nil
	}
	if code < 200 || code >= 300 {
		restErr := fmt.Errorf("DELETE /api/v1/subscribe/%d 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
		if hostErr != nil {
			return fmt.Errorf("宿主删除订阅失败: %v；%v", hostErr, restErr)
		}
		return restErr
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主删除订阅失败: %v；DELETE /api/v1/subscribe/%d 失败: %v", hostErr, id, aerr)
		}
		return fmt.Errorf("DELETE /api/v1/subscribe/%d 失败: %w", id, aerr)
	}
	return nil
}

// buildArchiveSubscribeRequest maps the full subscribe record onto the host
// AddSubscribeHistory DTO so history keeps identity/scope/progress instead of a minimal shell.
func buildArchiveSubscribeRequest(sub *SubscribeRecord) pluginsdk.AddSubscribeRequest {
	if sub == nil {
		return pluginsdk.AddSubscribeRequest{}
	}
	req := pluginsdk.AddSubscribeRequest{
		Title:         sub.Name,
		Year:          sub.Year,
		Type:          sub.Type,
		Keyword:       sub.Keyword,
		IMDBID:        sub.IMDBID,
		DoubanID:      sub.DoubanID,
		Poster:        sub.Poster,
		Backdrop:      sub.Backdrop,
		Description:   sub.Description,
		Downloader:    sub.Downloader,
		SavePath:      sub.SavePath,
		TargetStorage: sub.TargetStorage,
		Quality:       sub.Quality,
		Resolution:    sub.Resolution,
		Effect:        sub.Effect,
		ReleaseGroup:  sub.ReleaseGroup,
		Include:       sub.Include,
		Exclude:       sub.Exclude,
		CustomWords:   sub.CustomWords,
		UserNote:      sub.UserNote,
		Username:      sub.Username,
		Sites:         sub.Sites,
		FilterGroups:  sub.FilterGroups,
		SearchIMDBID:  sub.SearchIMDBID,
		ExistOK:       false,
	}
	if src, id := subscribeMediaIdentity(sub); src != "" && id != "" {
		req.MediaSource = src
		req.MediaID = id
	}
	if eg := subscribeEpisodeGroup(sub); eg != "" {
		req.EpisodeGroup = eg
	}
	if sub.TMDBID > 0 {
		v := sub.TMDBID
		req.TMDBID = &v
	}
	if sub.BangumiID > 0 {
		v := sub.BangumiID
		req.BangumiID = &v
	}
	if sub.Season != nil {
		v := *sub.Season
		req.Season = &v
	}
	if sub.TotalEpisode > 0 {
		v := sub.TotalEpisode
		req.TotalEpisode = &v
	}
	if sub.StartEpisode > 0 {
		v := sub.StartEpisode
		req.StartEpisode = &v
	}
	if sub.Vote > 0 {
		v := sub.Vote
		req.Vote = &v
	}
	if sub.BestVersion {
		req.BestVersion = 1
	}
	req.BestVersionFull = sub.BestVersionFull
	return req
}

func (c *MPClient) ArchiveSubscribeHistory(ctx context.Context, sub *SubscribeRecord) error {
	h := c.hostClient()
	if h == nil || sub == nil {
		return nil
	}
	return h.AddSubscribeHistory(ctx, buildArchiveSubscribeRequest(sub))
}

// mpAPIResponseError 识别主程序 HTTP 200 但 {"success":false} 的业务失败响应，
// 避免把订阅不存在、站点鉴权阻断等失败误判为操作成功。
func mpAPIResponseError(raw []byte) error {
	var env struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &env) != nil || env.Success == nil || *env.Success {
		return nil
	}
	msg := strings.TrimSpace(env.Message)
	if msg == "" {
		msg = "主程序返回操作失败"
	}
	return fmt.Errorf("%s", msg)
}

func (c *MPClient) ForceSearchSubscribe(ctx context.Context, id int64) error {
	var hostErr error
	if h := c.hostClient(); h != nil {
		res, herr := h.ForceSearchSubscribe(ctx, id)
		switch {
		case herr == nil && res != nil && res.Success:
			if strings.EqualFold(strings.TrimSpace(res.Status), "skipped") && strings.TrimSpace(res.Message) != "" {
				// 宿主明确跳过（如并发/冷却）时保持与原 REST 路径一致：不视为传输异常但记录原因由调用方日志体现。
				return nil
			}
			return nil
		case herr == nil && res != nil && strings.TrimSpace(res.Message) != "":
			hostErr = fmt.Errorf("%s", strings.TrimSpace(res.Message))
		case herr != nil:
			hostErr = herr
		default:
			hostErr = fmt.Errorf("宿主强制搜索响应无效")
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodPost, fmt.Sprintf("/api/v1/subscribe/%d/force-search", id), map[string]any{})
	if err != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主强制搜索失败: %v；本机 API 回退失败: %v", hostErr, err)
		}
		return err
	}
	if code < 200 || code >= 300 {
		restErr := fmt.Errorf("POST /api/v1/subscribe/%d/force-search 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
		if hostErr != nil {
			return fmt.Errorf("宿主强制搜索失败: %v；%v", hostErr, restErr)
		}
		return restErr
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主强制搜索失败: %v；POST /api/v1/subscribe/%d/force-search 失败: %v", hostErr, id, aerr)
		}
		return fmt.Errorf("POST /api/v1/subscribe/%d/force-search 失败: %w", id, aerr)
	}
	return nil
}

func (c *MPClient) RecomputeSubscribeProgress(ctx context.Context, id int64) error {
	// 优先使用宿主受控重算（复用宿主媒体库/整理历史，且不依赖本机 API Token）。
	if h := c.hostClient(); h != nil {
		if res, herr := h.RefreshSubscribeProgress(ctx, id); herr == nil && res != nil && res.Success {
			return nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodPost, fmt.Sprintf("/api/v1/subscribe/%d/recompute-progress", id), map[string]any{})
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("POST /api/v1/subscribe/%d/recompute-progress 返回 HTTP %d: %s", id, code, strings.TrimSpace(string(raw)))
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		return fmt.Errorf("POST /api/v1/subscribe/%d/recompute-progress 失败: %w", id, aerr)
	}
	return nil
}

func (c *MPClient) GetSubscribeDecisions(ctx context.Context, id int64) (*SubscribeDecisionSummary, error) {
	if h := c.hostClient(); h != nil {
		if resp, herr := h.GetSubscribeDecisions(ctx, id); herr == nil && resp != nil {
			if summary := subscribeDecisionSummaryFromHost(resp); summary != nil {
				return summary, nil
			}
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/%d/decisions", id), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var env struct {
		Success bool                      `json:"success"`
		Data    *SubscribeDecisionSummary `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Data != nil {
		return env.Data, nil
	}
	var direct SubscribeDecisionSummary
	if err := json.Unmarshal(raw, &direct); err == nil && len(direct.Rounds) > 0 {
		return &direct, nil
	}
	return nil, nil
}

func (c *MPClient) ListSubscribeHistory(ctx context.Context, mtype string, limit int) ([]*SubscribeRecord, error) {
	seg := "tv"
	if normalizeMediaType(mtype) == MediaTypeMovie {
		seg = "movie"
	}
	if limit <= 0 {
		limit = 100
	}
	if h := c.hostClient(); h != nil {
		if page, herr := h.ListSubscribeHistoryPage(ctx, pluginsdk.ListSubscribeHistoryRequest{Type: seg, Page: 1, Count: limit}); herr == nil && page != nil {
			return subscribeRecordsFromHistoryItems(page.Items, mtype), nil
		}
		if items, herr := h.ListSubscribeHistory(ctx, limit); herr == nil {
			return subscribeRecordsFromHistoryItems(items, mtype), nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/subscribe/history/%s?page=1&count=%d", seg, limit), nil)
	if err == nil && code == http.StatusOK {
		var list []*SubscribeRecord
		if json.Unmarshal(raw, &list) == nil {
			return filterNilSubscribes(list), nil
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// subscribeRecordsFromHistoryItems 将宿主归档历史摘要映射为插件内部订阅记录，
// 供轮询发现“订阅已完成并归档”时回退使用。
func subscribeRecordsFromHistoryItems(items []pluginsdk.SubscribeHistoryItem, mtype string) []*SubscribeRecord {
	want := normalizeMediaType(mtype)
	out := make([]*SubscribeRecord, 0, len(items))
	for _, it := range items {
		mt := normalizeMediaType(it.Type)
		if want != MediaTypeUnknown && mt != want {
			continue
		}
		rec := &SubscribeRecord{
			ID:            it.ID,
			Name:          it.Name,
			Year:          it.Year,
			Type:          mt,
			TMDBID:        it.TMDBID,
			Poster:        it.Poster,
			Backdrop:      it.Backdrop,
			Date:          it.Date,
			Username:      it.Username,
			TotalEpisode:  it.TotalEpisode,
			ArchiveReason: strings.TrimSpace(it.ArchiveReason),
		}
		if it.BestVersionTimeoutDays != nil {
			d := *it.BestVersionTimeoutDays
			rec.BestVersionTimeoutDays = &d
		}
		if mt == MediaTypeUnknown {
			rec.Type = strings.TrimSpace(it.Type)
		}
		if mt == MediaTypeTV {
			sn := it.Season
			if sn == 0 {
				sn = 1 // 同 SubscribeItem：DB 默认 0 = S1（非显式特别篇）
			}
			rec.Season = &sn
		}
		if eg := strings.TrimSpace(it.EpisodeGroup); eg != "" {
			rec.EpisodeGroup = &eg
		}
		out = append(out, rec)
	}
	return out
}

func filterNilSubscribes(in []*SubscribeRecord) []*SubscribeRecord {
	out := make([]*SubscribeRecord, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, item)
		}
	}
	return out
}

func (c *MPClient) GetDefaultTVSubscribeMode(ctx context.Context) (bool, bool) {
	if h := c.hostClient(); h != nil {
		if resp, herr := h.GetDefaultTVSubscribeConfig(ctx); herr == nil && resp != nil && resp.Found && resp.Config != nil {
			bv := parseFlexBool(resp.Config, "best_version", false)
			bvf := bv && parseFlexBool(resp.Config, "best_version_full", false)
			return bv, bvf
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/system/setting/DefaultTvSubscribeConfig", nil)
	if err != nil || code != http.StatusOK {
		return false, false
	}
	var env struct {
		Data struct {
			Value map[string]any `json:"value"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data.Value != nil {
		bv := parseFlexBool(env.Data.Value, "best_version", false)
		bvf := bv && parseFlexBool(env.Data.Value, "best_version_full", false)
		return bv, bvf
	}
	return false, false
}

// ---- TMDB / Douban Metadata ----

func (c *MPClient) tmdbGetJSON(ctx context.Context, path string, out any) (int, error) {
	cfg := c.getCfg()
	domain := resolveTMDBDomain(cfg)
	apiKey := resolveTMDBAPIKey(cfg)
	base := normalizeTMDBBase(domain)
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	fullURL := base + path
	headers := map[string]string{"Accept": "application/json"}
	if isTMDBBearerToken(apiKey) {
		headers["Authorization"] = "Bearer " + apiKey
	} else {
		fullURL += sep + "api_key=" + url.QueryEscape(apiKey)
	}

	h := c.hostClient()
	if h != nil {
		resp, err := h.NetFetch(ctx, pluginsdk.NetFetchRequest{
			URL:            fullURL,
			Method:         http.MethodGet,
			Headers:        headers,
			UseProxy:       true,
			TimeoutSeconds: 20,
		})
		if err == nil && resp != nil {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if err := json.Unmarshal([]byte(resp.Body), out); err != nil {
					return resp.StatusCode, err
				}
				return resp.StatusCode, nil
			}
			return resp.StatusCode, fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
		}
		if err != nil {
			return 0, fmt.Errorf("宿主 TMDB 代发失败: %w", err)
		}
		return 0, errors.New("宿主 TMDB 代发返回空响应")
	}

	return 0, errors.New("宿主能力桥未初始化：禁止插件直连 TMDB HTTP")
}

// FetchMediaInfo 对齐上游 _recognize_mediainfo：优先按订阅的规范媒体身份
// （media_source/media_id）经宿主 ConvertMediaIdentity 解析 TMDB；只有无法得到
// 有效 TMDB ID 时才回退到旧的名称匹配与豆瓣信息。
//
// 错误语义保持与宿主元数据契约一致：404/明确未匹配按“无结果”处理；503、真实 5xx、
// 超时、连接失败等按真实故障返回错误，绝不静默降级为无结果。
func (c *MPClient) FetchMediaInfo(ctx context.Context, sub *SubscribeRecord) (*MediaInfo, error) {
	if sub == nil {
		return nil, nil
	}
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeUnknown {
		return nil, nil
	}
	h := c.hostClient()
	source, mediaID := subscribeMediaIdentity(sub)
	sourceKey := normalizeMediaSourceKey(source)
	yearHint := extractYearStr(sub.Year)

	var resolveErrs []error
	tmdbID := 0
	switch {
	case sourceKey == "tmdb":
		if n, err := strconv.Atoi(strings.TrimSpace(mediaID)); err == nil && n > 0 {
			tmdbID = n
		}
		if tmdbID == 0 && sub.TMDBID > 0 {
			// 规范身份缺失/为 0 的 TMDB 订阅回退旧字段（仅同源回退，不跨源）。
			tmdbID = sub.TMDBID
		}
	case sourceKey == "":
		// 旧数据没有规范身份时保留 tmdbid 兼容路径。
		if sub.TMDBID > 0 {
			tmdbID = sub.TMDBID
		}
	default:
		// 非 TMDB 主身份不得使用订阅上遗留的 tmdbid 字段跨源猜测；与上游一致，
		// 先通过宿主受控转换（内置来源支持按季匹配，动态来源走 media.recognize_convert）。
		if h != nil && strings.TrimSpace(mediaID) != "" {
			req := pluginsdk.MediaIdentityConvertRequest{
				Source:       strings.TrimSpace(source),
				MediaID:      strings.TrimSpace(mediaID),
				TargetSource: "tmdb",
				Type:         hostMediaTypeValue(mt),
				Year:         yearHint,
			}
			// 仅在订阅显式携带季号时作为转换提示，不擅自补默认季。
			if sub.Season != nil {
				sn := *sub.Season
				req.Season = &sn
			}
			cand, cerr := h.ConvertMediaIdentity(ctx, req)
			if cerr == nil && cand != nil && cand.TMDBID > 0 {
				tmdbID = cand.TMDBID
			} else if cerr != nil && !isMetadataNoResultError(cerr) {
				resolveErrs = append(resolveErrs, fmt.Errorf("订阅媒体身份转换失败: %w", cerr))
			}
		}
	}

	if tmdbID > 0 {
		mi, err := c.fetchTMDBMediaInfo(ctx, tmdbID, mt, sub, h)
		if mi != nil || err != nil {
			return mi, err
		}
		// TMDB 侧明确无结果时不再用名称匹配到其他条目；若订阅本身带豆瓣身份，
		// 仍按上游语义保留豆瓣元数据兜底（例如豆瓣已收录但 TMDB 暂无条目）。
		if sourceKey == "douban" || strings.TrimSpace(sub.DoubanID) != "" {
			if mi := c.fetchDoubanFallback(ctx, h, sub, mt, sourceKey, mediaID, &resolveErrs); mi != nil {
				return mi, nil
			}
			if len(resolveErrs) > 0 {
				return nil, errors.Join(resolveErrs...)
			}
		}
		return nil, nil
	}

	// 兼容回退：按名称/年份/季号匹配 TMDB（v1.0.16 无身份转换能力或转换未命中时保持旧行为）。
	if h != nil && strings.TrimSpace(sub.Name) != "" {
		req := pluginsdk.TMDBMatchRequest{
			Name:      sub.Name,
			Year:      yearHint,
			MediaType: hostMediaTypeValue(mt),
		}
		if mt == MediaTypeTV {
			sn := subscribeSeasonInt(sub)
			if sn > 0 {
				req.Season = &sn
			}
		}
		matched, err := h.MatchTMDBMetadata(ctx, req)
		if err == nil && matched != nil && matched.TMDBID > 0 {
			mi, ferr := c.fetchTMDBMediaInfo(ctx, matched.TMDBID, mt, sub, h)
			if mi != nil || ferr != nil {
				return mi, ferr
			}
		} else if err != nil && !isMetadataNoResultError(err) {
			resolveErrs = append(resolveErrs, fmt.Errorf("TMDB 名称匹配失败: %w", err))
		}
	}

	if mi := c.fetchDoubanFallback(ctx, h, sub, mt, sourceKey, mediaID, &resolveErrs); mi != nil {
		return mi, nil
	}

	if len(resolveErrs) > 0 {
		return nil, errors.Join(resolveErrs...)
	}
	return nil, nil
}

// fetchDoubanFallback 读取豆瓣元数据用于 release_date / 基础信息兜底。
// v1.0.17 未命中返回 HTTP 200 + DoubanMetadataResponse.Error，下一版本映射为 404/503；
// 必须按状态码与 Error 文本区分“无匹配”（静默）与限流/真实故障（返回错误）。
func (c *MPClient) fetchDoubanFallback(ctx context.Context, h *pluginsdk.HostClient, sub *SubscribeRecord, mt, sourceKey, mediaID string, resolveErrs *[]error) *MediaInfo {
	doubanID := strings.TrimSpace(sub.DoubanID)
	if doubanID == "" && sourceKey == "douban" {
		doubanID = strings.TrimSpace(mediaID)
	}
	if doubanID == "" || h == nil {
		return nil
	}
	dm, derr := h.GetDoubanMetadata(ctx, doubanID, hostMediaTypeValue(mt))
	switch {
	case derr != nil:
		if !isMetadataNoResultError(derr) {
			*resolveErrs = append(*resolveErrs, fmt.Errorf("豆瓣元数据查询失败: %w", derr))
		}
	case dm == nil:
		// 无结果
	case dm.RateLimited:
		msg := strings.TrimSpace(dm.Error)
		if msg == "" {
			msg = "限流"
		}
		*resolveErrs = append(*resolveErrs, fmt.Errorf("豆瓣元数据查询受限: %s", msg))
	case strings.TrimSpace(dm.Error) != "":
		if !metadataNoResultErrorText(dm.Error) {
			*resolveErrs = append(*resolveErrs, fmt.Errorf("豆瓣元数据查询失败: %s", strings.TrimSpace(dm.Error)))
		}
	default:
		if mi := mediaInfoFromDouban(dm, sub, mt); mi != nil &&
			(strings.TrimSpace(mi.Title) != "" || strings.TrimSpace(mi.ReleaseDate) != "" || strings.TrimSpace(mi.DoubanID) != "") {
			return mi
		}
	}
	return nil
}

// fetchTMDBMediaInfo 读取并缓存 TMDB 元数据：优先直连 TMDB（可保留状态/下一集等完整字段），
// 直连不可用或失败时回退宿主 GetTMDBMetadata（v1.0.17 起提供结构化 ReleaseDate；
// 宿主 main #570 起额外提供结构化 Status / NextEpisodeToAir / LastEpisodeToAir / EpisodeType）。
func (c *MPClient) fetchTMDBMediaInfo(ctx context.Context, tmdbID int, mt string, sub *SubscribeRecord, h *pluginsdk.HostClient) (*MediaInfo, error) {
	cacheKey := fmt.Sprintf("tmdb:%s:%d", mt, tmdbID)
	c.cacheMu.RLock()
	if ce, ok := c.tmdbCache[cacheKey]; ok && time.Now().Before(ce.expire) {
		if mi, ok2 := ce.val.(*MediaInfo); ok2 {
			c.cacheMu.RUnlock()
			cp := *mi
			return &cp, nil
		}
	}
	c.cacheMu.RUnlock()

	var directErr error
	if strings.TrimSpace(resolveTMDBAPIKey(c.getCfg())) != "" {
		var mi *MediaInfo
		if mt == MediaTypeTV {
			mi, directErr = c.fetchTMDBTV(ctx, tmdbID)
		} else {
			mi, directErr = c.fetchTMDBMovie(ctx, tmdbID)
		}
		if directErr == nil && mi != nil {
			return c.cacheTMDBMediaInfo(cacheKey, mi, sub), nil
		}
	}

	var hostErr error
	if h != nil {
		hm, herr := h.GetTMDBMetadata(ctx, hostMediaTypeValue(mt), tmdbID, "zh-CN")
		if herr == nil && hm != nil && hm.TMDBID > 0 {
			return c.cacheTMDBMediaInfo(cacheKey, mediaInfoFromHostTMDB(hm, mt), sub), nil
		}
		hostErr = herr
	}

	switch {
	case directErr != nil && !isMetadataNoResultError(directErr):
		return nil, directErr
	case hostErr != nil && !isMetadataNoResultError(hostErr):
		return nil, hostErr
	default:
		return nil, nil
	}
}

func (c *MPClient) cacheTMDBMediaInfo(cacheKey string, mi *MediaInfo, sub *SubscribeRecord) *MediaInfo {
	if mi == nil {
		return nil
	}
	if sub != nil && sub.DoubanID != "" && mi.DoubanID == "" {
		mi.DoubanID = sub.DoubanID
	}
	c.cacheMu.Lock()
	c.tmdbCache[cacheKey] = cachedEntry{val: mi, expire: time.Now().Add(15 * time.Minute)}
	c.cacheMu.Unlock()
	cp := *mi
	return &cp
}

// mediaInfoFromDouban 将宿主豆瓣元数据映射为统一 MediaInfo。
// 注意 release_date 必须是真实上映/开播日期（宿主支持时），不能用 year（如 "2027"）冒充日期。
func mediaInfoFromDouban(dm *pluginsdk.DoubanMetadataResponse, sub *SubscribeRecord, mt string) *MediaInfo {
	if dm == nil {
		return nil
	}
	subName, subYear, subDouban := "", "", ""
	if sub != nil {
		subName, subYear, subDouban = sub.Name, sub.Year, strings.TrimSpace(sub.DoubanID)
	}
	title := firstNonEmpty(dm.Title, subName)
	year := firstNonEmpty(dm.Year, subYear)
	mi := &MediaInfo{
		Type:          mt,
		MediaSource:   "douban",
		MediaID:       firstNonEmpty(strings.TrimSpace(dm.DoubanID), subDouban),
		DoubanID:      firstNonEmpty(strings.TrimSpace(dm.DoubanID), subDouban),
		IMDBID:        strings.TrimSpace(dm.IMDBID),
		Title:         title,
		OriginalTitle: strings.TrimSpace(dm.OriginalTitle),
		Year:          year,
		TitleYear:     formatTitleYearSimple(title, year),
		ReleaseDate:   strings.TrimSpace(dm.ReleaseDate),
		PosterPath:    dm.PosterPath,
		VoteAverage:   dm.VoteAverage,
		Overview:      dm.Overview,
	}
	if len(dm.Genres) > 0 {
		mi.Genres = append([]string(nil), dm.Genres...)
	}
	return mi
}

func (c *MPClient) fetchTMDBTV(ctx context.Context, tmdbID int) (*MediaInfo, error) {
	var raw struct {
		ID               int     `json:"id"`
		Name             string  `json:"name"`
		OriginalName     string  `json:"original_name"`
		Status           string  `json:"status"`
		FirstAirDate     string  `json:"first_air_date"`
		Overview         string  `json:"overview"`
		PosterPath       string  `json:"poster_path"`
		BackdropPath     string  `json:"backdrop_path"`
		VoteAverage      float64 `json:"vote_average"`
		NumberOfEpisodes int     `json:"number_of_episodes"`
		Genres           []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Networks []struct {
			Name string `json:"name"`
		} `json:"networks"`
		Seasons []struct {
			SeasonNumber int    `json:"season_number"`
			AirDate      string `json:"air_date"`
			EpisodeCount int    `json:"episode_count"`
		} `json:"seasons"`
		NextEpisodeToAir *TMDBEpisode `json:"next_episode_to_air"`
		LastEpisodeToAir *TMDBEpisode `json:"last_episode_to_air"`
		EpisodeGroups    struct {
			Results []struct {
				ID   string `json:"id"`
				Type int    `json:"type"`
			} `json:"results"`
		} `json:"episode_groups"`
		AlternativeTitles struct {
			Results []struct {
				Title string `json:"title"`
			} `json:"results"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/tv/%d?language=zh-CN&append_to_response=episode_groups,alternative_titles", tmdbID)
	if _, err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	mi := &MediaInfo{
		Type:             MediaTypeTV,
		MediaSource:      "themoviedb",
		MediaID:          strconv.Itoa(raw.ID),
		TMDBID:           raw.ID,
		Title:            raw.Name,
		OriginalTitle:    raw.OriginalName,
		Year:             extractYearStr(raw.FirstAirDate),
		TitleYear:        formatTitleYearSimple(raw.Name, extractYearStr(raw.FirstAirDate)),
		FirstAirDate:     raw.FirstAirDate,
		Status:           raw.Status,
		Overview:         raw.Overview,
		PosterPath:       raw.PosterPath,
		BackdropPath:     raw.BackdropPath,
		VoteAverage:      raw.VoteAverage,
		NumberOfEpisodes: raw.NumberOfEpisodes,
		NextEpisodeToAir: raw.NextEpisodeToAir,
		LastEpisodeToAir: raw.LastEpisodeToAir,
		TMDBFound:        true,
	}
	for _, g := range raw.Genres {
		if strings.TrimSpace(g.Name) != "" {
			mi.Genres = append(mi.Genres, g.Name)
		}
	}
	for _, n := range raw.Networks {
		if strings.TrimSpace(n.Name) != "" {
			mi.Networks = append(mi.Networks, n.Name)
		}
	}
	for _, s := range raw.Seasons {
		mi.Seasons = append(mi.Seasons, TMDBSeason{
			SeasonNumber: s.SeasonNumber,
			AirDate:      s.AirDate,
			EpisodeCount: s.EpisodeCount,
		})
	}
	for _, eg := range raw.EpisodeGroups.Results {
		if eg.Type == 7 {
			mi.ProductionGrpCnt++
		}
	}
	for _, alt := range raw.AlternativeTitles.Results {
		if t := strings.TrimSpace(alt.Title); t != "" {
			mi.Names = appendUnique(mi.Names, t)
		}
	}
	return mi, nil
}

func (c *MPClient) fetchTMDBMovie(ctx context.Context, tmdbID int) (*MediaInfo, error) {
	var raw struct {
		ID            int     `json:"id"`
		Title         string  `json:"title"`
		OriginalTitle string  `json:"original_title"`
		ReleaseDate   string  `json:"release_date"`
		Status        string  `json:"status"`
		Overview      string  `json:"overview"`
		PosterPath    string  `json:"poster_path"`
		BackdropPath  string  `json:"backdrop_path"`
		VoteAverage   float64 `json:"vote_average"`
		IMDBID        string  `json:"imdb_id"`
		Genres        []struct {
			Name string `json:"name"`
		} `json:"genres"`
		AlternativeTitles struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"`
		} `json:"alternative_titles"`
	}
	path := fmt.Sprintf("/movie/%d?language=zh-CN&append_to_response=alternative_titles", tmdbID)
	if _, err := c.tmdbGetJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	mi := &MediaInfo{
		Type:          MediaTypeMovie,
		MediaSource:   "themoviedb",
		MediaID:       strconv.Itoa(raw.ID),
		TMDBID:        raw.ID,
		IMDBID:        raw.IMDBID,
		Title:         raw.Title,
		OriginalTitle: raw.OriginalTitle,
		Year:          extractYearStr(raw.ReleaseDate),
		TitleYear:     formatTitleYearSimple(raw.Title, extractYearStr(raw.ReleaseDate)),
		ReleaseDate:   raw.ReleaseDate,
		Status:        raw.Status,
		Overview:      raw.Overview,
		PosterPath:    raw.PosterPath,
		BackdropPath:  raw.BackdropPath,
		VoteAverage:   raw.VoteAverage,
		TMDBFound:     true,
	}
	for _, g := range raw.Genres {
		if strings.TrimSpace(g.Name) != "" {
			mi.Genres = append(mi.Genres, g.Name)
		}
	}
	for _, alt := range raw.AlternativeTitles.Titles {
		if t := strings.TrimSpace(alt.Title); t != "" {
			mi.Names = appendUnique(mi.Names, t)
		}
	}
	return mi, nil
}

func (c *MPClient) FetchTMDBEpisodes(ctx context.Context, tmdbID int, season int, episodeGroup string) ([]TMDBEpisode, error) {
	if tmdbID <= 0 || season < 0 {
		return nil, nil
	}
	epGroup := strings.TrimSpace(episodeGroup)
	cacheKey := fmt.Sprintf("ep:%d:%d:%s", tmdbID, season, epGroup)
	c.cacheMu.RLock()
	if ce, ok := c.epCache[cacheKey]; ok && time.Now().Before(ce.expire) {
		if eps, ok2 := ce.val.([]TMDBEpisode); ok2 {
			c.cacheMu.RUnlock()
			return append([]TMDBEpisode(nil), eps...), nil
		}
	}
	c.cacheMu.RUnlock()

	h := c.hostClient()
	var directErr, hostErr error

	// 直连 TMDB 能保留 episode_type（mid_season/finale 信号）等完整字段，仅在显式配置
	// 插件 TMDB 凭据时优先使用；未配置凭据时改走宿主元数据代理（生产默认路径）。
	if strings.TrimSpace(resolveTMDBAPIKey(c.getCfg())) != "" {
		eps, err := c.fetchTMDBEpisodesDirect(ctx, tmdbID, season, epGroup)
		if err == nil {
			return c.cacheTMDBEpisodes(cacheKey, eps), nil
		}
		directErr = err
	}
	// 宿主回退：v1.0.16+ 提供 metadata.tmdb_episodes.v1；v1.0.17 起支持 episode_group。
	// 宿主 main #570 起逐集 DTO 同样提供 episode_type；旧宿主该字段为空时由缺省信号兜底。
	if h != nil {
		eps, err := c.fetchTMDBEpisodesFromHost(ctx, h, tmdbID, season, epGroup)
		if err == nil {
			return c.cacheTMDBEpisodes(cacheKey, eps), nil
		}
		hostErr = err
	}
	switch {
	case directErr != nil && !isMetadataNoResultError(directErr):
		if hostErr != nil && !isMetadataNoResultError(hostErr) && hostErr.Error() != directErr.Error() {
			return nil, errors.Join(directErr, hostErr)
		}
		return nil, directErr
	case hostErr != nil && !isMetadataNoResultError(hostErr):
		return nil, hostErr
	default:
		// 双方均为明确无结果（如季/剧集组不存在）时按无结果返回，不缓存负结果。
		return nil, nil
	}
}

func (c *MPClient) cacheTMDBEpisodes(cacheKey string, eps []TMDBEpisode) []TMDBEpisode {
	c.cacheMu.Lock()
	c.epCache[cacheKey] = cachedEntry{val: eps, expire: time.Now().Add(15 * time.Minute)}
	c.cacheMu.Unlock()
	return append([]TMDBEpisode(nil), eps...)
}

func (c *MPClient) fetchTMDBEpisodesDirect(ctx context.Context, tmdbID int, season int, epGroup string) ([]TMDBEpisode, error) {
	var eps []TMDBEpisode
	if epGroup != "" {
		var grp struct {
			Groups []struct {
				Order    int `json:"order"`
				Episodes []struct {
					SeasonNumber  int    `json:"season_number"`
					EpisodeNumber int    `json:"episode_number"`
					Order         int    `json:"order"`
					AirDate       string `json:"air_date"`
					EpisodeType   string `json:"episode_type"`
					Name          string `json:"name"`
				} `json:"episodes"`
			} `json:"groups"`
		}
		if _, err := c.tmdbGetJSON(ctx, fmt.Sprintf("/tv/episode_group/%s?language=zh-CN", url.PathEscape(epGroup)), &grp); err != nil {
			return nil, err
		}
		for _, g := range grp.Groups {
			if g.Order == season {
				for idx, e := range g.Episodes {
					epNum := e.Order + 1
					if epNum <= 0 {
						epNum = idx + 1
					}
					eps = append(eps, TMDBEpisode{
						SeasonNumber:  season,
						EpisodeNumber: epNum,
						AirDate:       e.AirDate,
						EpisodeType:   e.EpisodeType,
						Name:          e.Name,
					})
				}
				break
			}
		}
	} else {
		var sResp struct {
			Episodes []TMDBEpisode `json:"episodes"`
		}
		if _, err := c.tmdbGetJSON(ctx, fmt.Sprintf("/tv/%d/season/%d?language=zh-CN", tmdbID, season), &sResp); err != nil {
			return nil, err
		}
		eps = sResp.Episodes
	}
	return eps, nil
}

// fetchTMDBEpisodesFromHost 通过宿主 metadata:read 能力桥读取逐集列表。
// 仅在宿主支持剧集组能力时才传递 episode_group，否则返回 ErrUnsupportedCapability
// 让调用方决定是否回退直连。
func (c *MPClient) fetchTMDBEpisodesFromHost(ctx context.Context, h *pluginsdk.HostClient, tmdbID int, season int, epGroup string) ([]TMDBEpisode, error) {
	if h == nil {
		return nil, errors.New("宿主客户端不可用")
	}
	opts := pluginsdk.TMDBTVEpisodesOptions{Season: &season, Language: "zh-CN"}
	if epGroup != "" {
		if !c.hostFeature(ctx, pluginsdk.HostFeatureTMDBEpisodeGroup) {
			return nil, fmt.Errorf("%w: 宿主不支持 TMDB 剧集组查询", pluginsdk.ErrUnsupportedCapability)
		}
		opts.EpisodeGroup = epGroup
	}
	resp, err := h.GetTMDBTVEpisodesWithOptions(ctx, tmdbID, opts)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, nil
	}
	items := resp.Episodes
	if len(items) == 0 {
		for _, s := range resp.Seasons {
			if s.SeasonNumber != season {
				continue
			}
			items = append(items, s.Episodes...)
		}
	}
	eps := make([]TMDBEpisode, 0, len(items))
	for _, it := range items {
		if it.EpisodeNumber <= 0 {
			continue
		}
		seasonNum := it.SeasonNumber
		if seasonNum == 0 && season >= 0 {
			seasonNum = season
		}
		eps = append(eps, TMDBEpisode{
			SeasonNumber:  seasonNum,
			EpisodeNumber: it.EpisodeNumber,
			AirDate:       it.AirDate,
			EpisodeType:   strings.TrimSpace(it.EpisodeType),
			Name:          it.Name,
		})
	}
	return eps, nil
}

func (c *MPClient) CheckMediaExists(ctx context.Context, sub *SubscribeRecord) (bool, []int, []int, error) {
	if sub == nil {
		return false, nil, nil, nil
	}
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeMovie {
		h := c.hostClient()
		if h == nil {
			return false, nil, nil, nil
		}
		resp, err := h.CheckMediaExists(ctx, pluginsdk.MediaExistsRequest{
			Title:  sub.Name,
			Year:   extractYearStr(sub.Year),
			Type:   "电影",
			TMDBID: sub.TMDBID,
		})
		if err != nil || resp == nil {
			return false, nil, nil, err
		}
		return resp.MovieExists, nil, nil, nil
	}

	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return false, nil, nil, nil
	}
	h := c.hostClient()
	if h == nil {
		return false, nil, append([]int(nil), target...), fmt.Errorf("宿主客户端不可用，无法核验媒体库")
	}
	sn := subscribeSeasonInt(sub)
	resp, err := h.CheckMediaLibraryExists(ctx, pluginsdk.MediaLibraryExistsRequest{
		Title:        sub.Name,
		Year:         extractYearStr(sub.Year),
		Type:         "电视剧",
		TMDBID:       sub.TMDBID,
		Season:       &sn,
		TotalEpisode: sub.TotalEpisode,
	})
	if err != nil {
		return false, nil, append([]int(nil), target...), err
	}
	return mediaLibraryTVResult(resp, target)
}

// mediaLibraryTVResult 统一处理宿主媒体库核验结果：
// Verified=false 表示无法确认入库，必须按查询失败处理（上游探测失败按目标集全部缺失），
// 不能把订阅自身 completed_episodes 当成媒体库事实，避免回填/转全集/完成信号误判。
func mediaLibraryTVResult(resp *pluginsdk.MediaLibraryExistsResponse, target []int) (bool, []int, []int, error) {
	if len(target) == 0 {
		return false, nil, nil, nil
	}
	if resp == nil {
		return false, nil, append([]int(nil), target...), fmt.Errorf("媒体库核验返回为空")
	}
	if !resp.Verified {
		reason := strings.TrimSpace(resp.Reason)
		if reason == "" {
			reason = "媒体库未连接且本地快照为空"
		}
		return false, nil, append([]int(nil), target...), fmt.Errorf("媒体库核验不可用：%s", reason)
	}
	existingSet := map[int]bool{}
	if resp.Complete {
		for _, e := range target {
			existingSet[e] = true
		}
	} else {
		for _, e := range resp.ExistingEpisodes {
			if e > 0 {
				existingSet[e] = true
			}
		}
	}
	var existing, missing []int
	for _, e := range target {
		if existingSet[e] {
			existing = append(existing, e)
		} else {
			missing = append(missing, e)
		}
	}
	return len(missing) == 0, existing, missing, nil
}

// errRecognizeDegraded 标识宿主识别元数据降级（#552 Degraded=true）。这种瞬时故障不得写入
// 二次识别缓存，以便恢复后下一次评估重试；其他识别错误仍沿用上游“failed 入缓存”语义。
var errRecognizeDegraded = errors.New("宿主媒体识别降级")

func isRecognizeDegradedError(err error) bool {
	return errors.Is(err, errRecognizeDegraded)
}

func (c *MPClient) RecognizeTitle(ctx context.Context, title, subtitle, mediaType string) (*MediaInfo, error) {
	h := c.hostClient()
	if h == nil {
		return nil, nil
	}
	req := pluginsdk.MediaRecognizeRequest{
		Title:    title,
		Subtitle: subtitle,
	}
	switch normalizeMediaType(mediaType) {
	case MediaTypeTV:
		req.MediaType = "tv"
	case MediaTypeMovie:
		req.MediaType = "movie"
	}
	resp, err := h.RecognizeMedia(ctx, req)
	if err != nil || resp == nil {
		return nil, err
	}
	// v1.0.17 (#552 / media.recognize.identity.v1) 将“元数据瞬时异常”与“确认无匹配”
	// 分开：Degraded=true 时本地解析结果不可当作有效身份，必须按瞬时故障返回错误，
	// 让识别增强按 fail-open 处理，而不是把降级结果缓存成“无结果”或误用本地解析标题。
	if resp.Degraded {
		code := strings.TrimSpace(resp.ErrorCode)
		if code == "" {
			code = "unknown"
		}
		return nil, fmt.Errorf("%w（error_code=%s）", errRecognizeDegraded, code)
	}
	// 未宣告 media.recognize.identity.v1 的旧宿主不会填充 Recognized，保持旧语义；
	// 新宿主上 Recognized=false 表示仅本地解析且确认无匹配，不返回本地解析标题。
	if c.hostFeature(ctx, pluginsdk.HostFeatureMediaRecognizeIdentity) && !resp.Recognized {
		return nil, nil
	}
	tmdbID := resp.TMDBID
	doubanID := strings.TrimSpace(resp.DoubanID)
	mediaSource := normalizeMediaSourceKey(resp.MediaSource)
	mediaID := strings.TrimSpace(resp.MediaID)
	if tmdbID <= 0 && mediaSource == "tmdb" {
		if n, err := strconv.Atoi(mediaID); err == nil && n > 0 {
			tmdbID = n
		}
	}
	if doubanID == "" && mediaSource == "douban" {
		doubanID = mediaID
	}
	if tmdbID <= 0 && doubanID == "" && strings.TrimSpace(resp.Title) == "" {
		return nil, nil
	}
	mi := &MediaInfo{
		Type:      normalizeMediaType(firstNonEmpty(resp.Type, mediaType)),
		TMDBID:    tmdbID,
		DoubanID:  doubanID,
		Title:     resp.Title,
		Year:      resp.Year,
		TitleYear: formatTitleYearSimple(resp.Title, resp.Year),
		TMDBFound: tmdbID > 0,
	}
	if mi.TMDBID > 0 {
		mi.MediaSource = "themoviedb"
		mi.MediaID = strconv.Itoa(mi.TMDBID)
	} else if mi.DoubanID != "" {
		mi.MediaSource = "douban"
		mi.MediaID = mi.DoubanID
	} else if strings.TrimSpace(resp.MediaSource) != "" && mediaID != "" {
		mi.MediaSource = strings.TrimSpace(resp.MediaSource)
		mi.MediaID = mediaID
	}
	return mi, nil
}

func (c *MPClient) ListDownloadersSnapshot(ctx context.Context) (map[string][]NormalizedTorrent, map[string]error) {
	res := map[string][]NormalizedTorrent{}
	errs := map[string]error{}
	h := c.hostClient()
	if h == nil {
		return res, errs
	}
	snaps, err := h.ListDownloaders(ctx)
	if err != nil {
		errs["*"] = err
		return res, errs
	}
	for _, d := range snaps {
		if strings.TrimSpace(d.Error) != "" {
			errs[d.Name] = fmt.Errorf("%s", d.Error)
			continue
		}
		list := make([]NormalizedTorrent, 0, len(d.Torrents))
		for _, raw := range d.Torrents {
			list = append(list, normalizeHostTorrent(d.Name, d.Type, raw))
		}
		res[d.Name] = list
	}
	return res, errs
}

func (c *MPClient) DeleteTorrent(ctx context.Context, downloader, hash string, deleteFiles bool) (bool, error) {
	h := c.hostClient()
	if h != nil {
		ok, msg, err := h.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{
			Downloader:  downloader,
			Hash:        hash,
			DeleteFiles: deleteFiles,
		})
		if err == nil {
			return ok, nil
		}
		// Fallback to REST API if host bridge fails
		if msg != "" {
			_ = msg
		}
	}
	q := url.Values{}
	if downloader != "" {
		q.Set("name", downloader)
	}
	if deleteFiles {
		q.Set("delete_files", "true")
	}
	raw, code, err := c.doMP(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/download/%s?%s", url.PathEscape(hash), q.Encode()), nil)
	if err != nil {
		return false, err
	}
	if code < 200 || code >= 300 {
		return false, fmt.Errorf("DELETE /api/v1/download/%s HTTP %d: %s", hash, code, strings.TrimSpace(string(raw)))
	}
	return true, nil
}

func (c *MPClient) ListDownloadHistory(ctx context.Context, count int) ([]DownloadHistoryRow, error) {
	if count <= 0 {
		count = 200
	}
	if h := c.hostClient(); h != nil {
		if page, herr := h.ListDownloadHistory(ctx, pluginsdk.ListDownloadHistoryRequest{Page: 1, Count: count}); herr == nil && page != nil {
			return downloadHistoryRowsFromHost(page.Items), nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, fmt.Sprintf("/api/v1/history/download?page=1&count=%d", count), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var list []DownloadHistoryRow
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	return nil, nil
}

func (c *MPClient) ListTransferHistory(ctx context.Context, title string, count int) ([]TransferHistoryEntry, error) {
	if count <= 0 {
		count = 100
	}
	if h := c.hostClient(); h != nil {
		// 必须同时传 page/count 走宿主过滤分页路径（ORDER BY id DESC，最新优先）；
		// 仅传 limit 时宿主会按 since_id 游标升序返回最旧的 limit 条，与整理记录页语义相反。
		if page, herr := h.ListTransferHistory(ctx, pluginsdk.ListTransferHistoryRequest{Title: strings.TrimSpace(title), Page: 1, Count: count}); herr == nil && page != nil {
			return transferHistoryEntriesFromHost(page.Items), nil
		}
	}
	q := url.Values{"page": {"1"}, "count": {strconv.Itoa(count)}}
	if strings.TrimSpace(title) != "" {
		q.Set("title", strings.TrimSpace(title))
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/history/transfer?"+q.Encode(), nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			List []TransferHistoryEntry `json:"list"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil {
		return env.Data.List, nil
	}
	return nil, nil
}

func (c *MPClient) DownloadDirectories(ctx context.Context) ([]DownloadDirectory, error) {
	// 优先走宿主目录能力桥（storage:read），不依赖主程序 API Token。
	if h := c.hostClient(); h != nil {
		if dirs, err := h.ListDirectories(ctx); err == nil {
			out := make([]DownloadDirectory, 0, len(dirs))
			for _, d := range dirs {
				dl := strings.TrimSpace(d.DownloadPath)
				if dl == "" {
					continue
				}
				out = append(out, DownloadDirectory{
					Name:         d.Name,
					Storage:      d.Storage,
					DownloadPath: dl,
					SavePath:     dl,
					MediaType:    d.MediaType,
				})
			}
			if len(out) > 0 {
				return out, nil
			}
		}
	}
	// 回退主程序 /api/v1/download/paths（包含 save_path 字段）。
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/download/paths", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v1/download/paths HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var dirs []DownloadDirectory
	if json.Unmarshal(raw, &dirs) == nil {
		return dirs, nil
	}
	var env struct {
		Success bool                `json:"success"`
		Data    []DownloadDirectory `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil {
		return env.Data, nil
	}
	return nil, nil
}

// errStorageFileDeleteUnsupported 表示宿主未提供 /host/v1/storage/delete-file 端点（非“文件不存在”）。
var errStorageFileDeleteUnsupported = errors.New("宿主不支持受控存储文件删除端点")

func isStorageFileNotFoundError(err error) bool {
	if err == nil || isHostEndpointUnsupportedError(err) {
		return false
	}
	msg := err.Error()
	// pluginsdk hostStatusError 格式为 "宿主返回错误 (404): ..."；网关或路由未配置时 message 不会进入该格式或已被上方排除。
	return strings.Contains(msg, "(404)")
}

func (c *MPClient) DeleteMediaFile(ctx context.Context, storage, path string) (bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return true, nil
	}
	h := c.hostClient()
	if h == nil {
		return false, errors.New("宿主客户端不可用，无法删除旧媒体文件")
	}
	res, err := h.DeleteStorageFile(ctx, pluginsdk.DeleteStorageFileRequest{
		Storage: strings.TrimSpace(storage),
		Path:    path,
	})
	if err != nil {
		if isStorageFileNotFoundError(err) {
			return true, nil // 旧目标文件已被新整理覆盖或外部移除，幂等视为成功
		}
		if isHostEndpointUnsupportedError(err) || (strings.Contains(err.Error(), "(404)") && strings.Contains(strings.ToLower(err.Error()), "not found")) {
			return false, fmt.Errorf("%w: %v", errStorageFileDeleteUnsupported, err)
		}
		return false, err
	}
	if res == nil {
		return false, errors.New("宿主存储文件删除响应为空")
	}
	if !res.Success {
		return false, fmt.Errorf("宿主存储文件删除失败: %s", nonEmptyOr(res.Message, "未知错误"))
	}
	return true, nil
}

func (c *MPClient) DeleteTransferHistory(ctx context.Context, id int64, deleteSrc, deleteDest, deleteSTRM bool) error {
	var hostErr error
	if h := c.hostClient(); h != nil {
		res, herr := h.DeleteTransferHistory(ctx, pluginsdk.DeleteTransferHistoryRequest{
			ID: id, DeleteSrc: deleteSrc, DeleteDest: deleteDest, DeleteSTRM: deleteSTRM,
		})
		switch {
		case herr == nil && res != nil && res.Success:
			return nil
		case herr == nil && res != nil && strings.TrimSpace(res.Message) != "":
			hostErr = fmt.Errorf("%s", strings.TrimSpace(res.Message))
		case herr != nil:
			hostErr = herr
		default:
			hostErr = fmt.Errorf("宿主删除整理历史响应无效")
		}
	}
	q := url.Values{
		"id":         {strconv.FormatInt(id, 10)},
		"deletesrc":  {strconv.FormatBool(deleteSrc)},
		"deletedest": {strconv.FormatBool(deleteDest)},
	}
	raw, code, err := c.doMP(ctx, http.MethodDelete, "/api/v1/history/transfer?"+q.Encode(), nil)
	if err != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主删除整理历史失败: %v；本机 API 回退失败: %v", hostErr, err)
		}
		return err
	}
	if code < 200 || code >= 300 {
		restErr := fmt.Errorf("DELETE /api/v1/history/transfer HTTP %d: %s", code, strings.TrimSpace(string(raw)))
		if hostErr != nil {
			return fmt.Errorf("宿主删除整理历史失败: %v；%v", hostErr, restErr)
		}
		return restErr
	}
	if aerr := mpAPIResponseError(raw); aerr != nil {
		if hostErr != nil {
			return fmt.Errorf("宿主删除整理历史失败: %v；DELETE /api/v1/history/transfer 失败: %v", hostErr, aerr)
		}
		return fmt.Errorf("DELETE /api/v1/history/transfer 失败: %w", aerr)
	}
	return nil
}

func (c *MPClient) ListLastSearchCandidates(ctx context.Context) ([]DecisionCandidateBrief, error) {
	c.cacheMu.RLock()
	if time.Since(c.lastSearchT) < 2*time.Minute && c.lastSearchC != nil {
		out := append([]DecisionCandidateBrief(nil), c.lastSearchC...)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	if h := c.hostClient(); h != nil {
		if resp, herr := h.GetLastSearchResults(ctx); herr == nil && resp != nil {
			out := decisionCandidatesFromHost(resp)
			c.cacheMu.Lock()
			c.lastSearchC = out
			c.lastSearchT = time.Now()
			c.cacheMu.Unlock()
			return out, nil
		}
	}
	raw, code, err := c.doMP(ctx, http.MethodGet, "/api/v1/search/last", nil)
	if err != nil || code != http.StatusOK {
		return nil, err
	}
	var items []struct {
		TorrentInfo struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			SiteName    string `json:"site_name"`
			Enclosure   string `json:"enclosure"`
			PageURL     string `json:"page_url"`
		} `json:"torrent_info"`
		MetaInfo struct {
			EpisodeList []int `json:"episode_list"`
		} `json:"meta_info"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil, nil
	}
	out := make([]DecisionCandidateBrief, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.TorrentInfo.Title) == "" {
			continue
		}
		out = append(out, DecisionCandidateBrief{
			Title:       it.TorrentInfo.Title,
			Description: it.TorrentInfo.Description,
			SiteName:    it.TorrentInfo.SiteName,
			Enclosure:   it.TorrentInfo.Enclosure,
			PageURL:     it.TorrentInfo.PageURL,
			Episodes:    it.MetaInfo.EpisodeList,
		})
	}
	c.cacheMu.Lock()
	c.lastSearchC = out
	c.lastSearchT = time.Now()
	c.cacheMu.Unlock()
	return out, nil
}

// isHostEndpointUnsupportedError 判断 HostClient 错误是否表示旧宿主尚未提供该端点（可回退旧路径），
// 与宿主真实执行失败（如 400/500 / Success=false）区分，避免把真实失败静默吞掉。
func isHostEndpointUnsupportedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, needle := range []string{"接口路径不存在", "路径不存在", "未知路径", "method not allowed", "not implemented", "未实现", "page not found"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// HostBackfillSubscribeEpisodes 调用宿主受控回填能力；旧宿主无此端点时返回 (false,nil) 由调用方回退，
// 新宿主真实失败时返回错误，交由调用方记录审计/提示，不再静默丢弃。
func (c *MPClient) HostBackfillSubscribeEpisodes(ctx context.Context, subID int64, episodes []int, markBestSatisfied bool) (bool, error) {
	return c.HostBackfillSubscribeEpisodesVersioned(ctx, subID, episodes, "", markBestSatisfied)
}

// HostBackfillSubscribeEpisodesVersioned 同 HostBackfillSubscribeEpisodes，并透传多版本订阅目标版本 ID。
func (c *MPClient) HostBackfillSubscribeEpisodesVersioned(ctx context.Context, subID int64, episodes []int, versionID string, markBestSatisfied bool) (bool, error) {
	h := c.hostClient()
	if h == nil {
		return false, nil
	}
	res, err := h.BackfillSubscribeEpisodes(ctx, pluginsdk.BackfillSubscribeEpisodesRequest{
		SubscribeID:       subID,
		Episodes:          episodes,
		VersionID:         strings.TrimSpace(versionID),
		MarkBestSatisfied: markBestSatisfied,
	})
	if err != nil {
		if isHostEndpointUnsupportedError(err) {
			return false, nil
		}
		return false, err
	}
	if res == nil {
		return false, errors.New("宿主回填订阅集数响应为空")
	}
	if !res.Success {
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = "未知错误"
		}
		return false, fmt.Errorf("宿主回填订阅集数失败: %s", msg)
	}
	return true, nil
}

// HostRollbackSubscribeEpisodes 调用宿主受控已完成集数回退（PR #438 / subscribe.rollback_episodes.v1）：
// 先探测宿主能力，旧宿主返回 Applied=false,nil 交由旧兼容路径；新宿主真实失败保留错误不再回退旧逻辑。
func (c *MPClient) HostRollbackSubscribeEpisodes(ctx context.Context, subID int64, episodes []int, versionID string) (hostRollbackEpisodesResult, error) {
	h := c.hostClient()
	if h == nil || !c.hostFeature(ctx, pluginsdk.HostFeatureSubscribeRollbackEpisodes) {
		return hostRollbackEpisodesResult{}, nil
	}
	res, err := h.RollbackSubscribeEpisodes(ctx, pluginsdk.RollbackSubscribeEpisodesRequest{
		SubscribeID: subID,
		Episodes:    append([]int(nil), episodes...),
		VersionID:   strings.TrimSpace(versionID),
	})
	if err != nil {
		if isHostEndpointUnsupportedError(err) || errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
			return hostRollbackEpisodesResult{}, nil
		}
		return hostRollbackEpisodesResult{}, err
	}
	if res == nil {
		return hostRollbackEpisodesResult{}, errors.New("宿主回退订阅集数响应为空")
	}
	if !res.Success {
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = "未知错误"
		}
		return hostRollbackEpisodesResult{}, fmt.Errorf("宿主回退订阅集数失败: %s", msg)
	}
	return hostRollbackEpisodesResult{
		Applied: true,
		Changed: res.Changed,
		Removed: append([]int(nil), res.RemovedEpisodes...),
		Updated: res.Subscribe,
	}, nil
}

// HostMutateBestVersion 调用宿主受控洗版达标/回滚能力；旧宿主无此端点时返回 (false,nil) 由调用方回退，
// 新宿主真实失败时保留错误，便于调用方记录审计并感知优先级状态未变更。
func (c *MPClient) HostMutateBestVersion(ctx context.Context, subID int64, action string, episodes []int, archiveIfComplete bool) (bool, error) {
	return c.HostMutateBestVersionVersioned(ctx, subID, action, episodes, "", archiveIfComplete)
}

// HostMutateBestVersionVersioned 同 HostMutateBestVersion，并透传多版本订阅目标版本 ID。
func (c *MPClient) HostMutateBestVersionVersioned(ctx context.Context, subID int64, action string, episodes []int, versionID string, archiveIfComplete bool) (bool, error) {
	h := c.hostClient()
	if h == nil {
		return false, nil
	}
	res, err := h.MutateSubscribeBestVersion(ctx, pluginsdk.MutateSubscribeBestVersionRequest{
		SubscribeID:       subID,
		Action:            action,
		Episodes:          episodes,
		VersionID:         strings.TrimSpace(versionID),
		ArchiveIfComplete: archiveIfComplete,
	})
	if err != nil {
		if isHostEndpointUnsupportedError(err) {
			return false, nil
		}
		return false, err
	}
	if res == nil {
		return false, errors.New("宿主洗版语义动作响应为空")
	}
	if !res.Success {
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = "未知错误"
		}
		return false, fmt.Errorf("宿主洗版动作 %s 失败: %s", action, msg)
	}
	return true, nil
}

func (c *MPClient) SendNotify(ctx context.Context, req pluginsdk.NotifyMessageRequest) error {
	h := c.hostClient()
	if h == nil {
		return nil
	}
	_, err := h.SendMessage(ctx, req)
	return err
}

// ---- Normalization Helpers ----

func normalizeHostTorrent(dlName, dlType string, raw map[string]any) NormalizedTorrent {
	hash := strings.ToLower(strings.TrimSpace(webui.AsString(raw, "hash", "")))
	state := strings.TrimSpace(webui.AsString(raw, "state", ""))
	rawState := strings.TrimSpace(webui.AsString(raw, "raw_state", ""))
	lowState := strings.ToLower(state)
	lowRawState := strings.ToLower(rawState)
	rawProgress := webui.AsFloat(raw, "progress", 0)
	// MP-Go DownloaderSnapshot reports progress in 0..100; normalize cleanly to 0.0..1.0.
	// 不能再用 >1 才除 100 的启发式：进度恰为 0.5/0.9/1.0（即 0.5%/0.9%/1%）会被误判为 50%/90%/100%。
	progress := rawProgress / 100.0
	if progress < 0 {
		progress = 0
	}
	if progress > 1.0 {
		progress = 1.0
	}
	size := int64(webui.AsFloat(raw, "size", 0))
	targetSize := size
	if v := webui.AsFloat(raw, "target_size", 0); v > 0 {
		targetSize = int64(v)
	} else if v := webui.AsFloat(raw, "size_when_done", 0); v > 0 {
		targetSize = int64(v)
	}
	downloaded := int64(float64(targetSize) * progress)
	if v := webui.AsFloat(raw, "downloaded", -1); v >= 0 {
		downloaded = int64(v)
	}
	compOn := int64(webui.AsFloat(raw, "completion_on", 0))
	seedingSec := int64(webui.AsFloat(raw, "seeding_time", 0))
	if compOn > 0 && seedingSec <= 0 {
		seedingSec = max(0, time.Now().Unix()-compOn)
	}

	var tags []string
	switch tv := raw["tags"].(type) {
	case []any:
		for _, item := range tv {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" && s != "<nil>" {
				tags = append(tags, s)
			}
		}
	case []string:
		for _, s := range tv {
			if st := strings.TrimSpace(s); st != "" {
				tags = append(tags, st)
			}
		}
	case string:
		for _, s := range strings.Split(tv, ",") {
			if st := strings.TrimSpace(s); st != "" {
				tags = append(tags, st)
			}
		}
	}

	var trackerResponses []string
	if msg := strings.TrimSpace(webui.AsString(raw, "tracker_msg", "")); msg != "" {
		trackerResponses = append(trackerResponses, msg)
	}
	if errStr := strings.TrimSpace(webui.AsString(raw, "error_string", "")); errStr != "" && !containsStrFold(trackerResponses, errStr) {
		trackerResponses = append(trackerResponses, errStr)
	}

	// 宿主快照显式给出 completed（内部已处理明确未完成 raw_state 优先与 99.99% 钳位保护）时直接信任；
	// 绝不能用旧 completion_on/seeding_time 或 0.9999 阈值反向覆盖 completed=false，否则 99.99% 卡死任务会被误判完成而移出监控。
	// 仅当旧宿主未透传 completed 字段时才回退 download/torrent.py _completion_status 判定（体积兜底要求达到 100%）。
	completed := false
	hasHostCompleted := false
	if v, ok := raw["completed"]; ok {
		switch x := v.(type) {
		case bool:
			completed = x
			hasHostCompleted = true
		case float64:
			completed = x != 0
			hasHostCompleted = true
		case int:
			completed = x != 0
			hasHostCompleted = true
		}
	}
	if !hasHostCompleted {
		for _, st := range []string{lowState, lowRawState} {
			switch st {
			case "uploading", "stalledup", "checkingup", "pausedup", "stoppedup", "queuedup", "forcedup", "seeding", "seed_pending", "seed pending":
				completed = true
			}
		}
		if !completed && (compOn > 0 || seedingSec > 0) {
			completed = true
		}
		if !completed && size > 0 && progress >= 1.0 {
			completed = true
		}
	}

	// 宿主同样显式透传 queue_waiting（已排除做种排队 queuedUP）；缺失时再按状态集合回退。
	queueWaiting := false
	if qw, ok := raw["queue_waiting"].(bool); ok {
		queueWaiting = qw
	} else {
		for _, st := range []string{lowState, lowRawState} {
			if st == "queueddl" || st == "download pending" || st == "download_pending" || st == "queued" {
				queueWaiting = true
			}
		}
	}

	return NormalizedTorrent{
		Downloader:       dlName,
		DownloaderType:   dlType,
		Hash:             hash,
		Title:            webui.AsString(raw, "name", ""),
		State:            state,
		Progress:         progress,
		TotalSize:        size,
		TargetSize:       targetSize,
		Downloaded:       downloaded,
		Ratio:            webui.AsFloat(raw, "ratio", 0),
		AddOn:            int64(webui.AsFloat(raw, "added_on", 0)),
		CompletionOn:     compOn,
		SeedingTime:      seedingSec,
		Tags:             tags,
		Tracker:          webui.AsString(raw, "tracker", ""),
		TrackerResponses: trackerResponses,
		Completed:        completed,
		QueueWaiting:     queueWaiting,
		SavePath:         webui.AsString(raw, "save_path", ""),
		ContentPath:      webui.AsString(raw, "content_path", ""),
	}
}

func mediaInfoFromHostTMDB(hm *pluginsdk.TMDBMetadataResponse, mt string) *MediaInfo {
	mi := &MediaInfo{
		Type:          mt,
		MediaSource:   "themoviedb",
		MediaID:       strconv.Itoa(hm.TMDBID),
		TMDBID:        hm.TMDBID,
		IMDBID:        hm.IMDBID,
		Title:         hm.Title,
		OriginalTitle: hm.OriginalTitle,
		Year:          hm.Year,
		TitleYear:     formatTitleYearSimple(hm.Title, hm.Year),
		Overview:      hm.Overview,
		PosterPath:    hm.PosterPath,
		BackdropPath:  hm.BackdropPath,
		VoteAverage:   hm.VoteAverage,
		TMDBFound:     true,
	}
	// 宿主 main #570：优先消费结构化 Status / NextEpisodeToAir / LastEpisodeToAir（含 EpisodeType），
	// 无插件 TMDB Key 的 host-only 路径也能获得 E/I 完结信号；旧宿主空值回退 Raw。
	if st := strings.TrimSpace(hm.Status); st != "" {
		mi.Status = st
	}
	if hm.NextEpisodeToAir != nil {
		mi.NextEpisodeToAir = tmdbEpisodeFromHostItem(hm.NextEpisodeToAir)
	}
	if hm.LastEpisodeToAir != nil {
		mi.LastEpisodeToAir = tmdbEpisodeFromHostItem(hm.LastEpisodeToAir)
	}
	// v1.0.17 #534 (metadata.release_date.v1)：优先消费结构化规范日期（YYYY-MM-DD），
	// 仅在旧宿主未投影时回退 Raw 中的原始字段。
	if rd := strings.TrimSpace(hm.ReleaseDate); rd != "" {
		mi.ReleaseDate = rd
	}
	if hm.Raw != nil {
		if mi.Status == "" {
			mi.Status = webui.AsString(hm.Raw, "status", "")
		}
		if mi.NextEpisodeToAir == nil {
			mi.NextEpisodeToAir = tmdbEpisodeFromRawMap(hm.Raw, "next_episode_to_air")
		}
		if mi.LastEpisodeToAir == nil {
			mi.LastEpisodeToAir = tmdbEpisodeFromRawMap(hm.Raw, "last_episode_to_air")
		}
		mi.FirstAirDate = webui.AsString(hm.Raw, "first_air_date", "")
		if mi.ReleaseDate == "" {
			mi.ReleaseDate = webui.AsString(hm.Raw, "release_date", "")
		}
		mi.NumberOfEpisodes = webui.AsInt(hm.Raw, "number_of_episodes", 0)
	}
	if mt == MediaTypeTV && mi.FirstAirDate == "" {
		// 宿主 TMDBMetadataResponse.Seasons 不含逐季 air_date；结构化 ReleaseDate 对剧集
		// 即首播日期，可作为 FirstAirDate 的回退，避免预播暂停判定为“开播日期未知”。
		mi.FirstAirDate = mi.ReleaseDate
	}
	for _, season := range hm.Seasons {
		if season == nil {
			continue
		}
		sn := webui.AsInt(season, "season_number", -1)
		if sn < 0 {
			continue
		}
		mi.Seasons = append(mi.Seasons, TMDBSeason{
			SeasonNumber: sn,
			AirDate:      webui.AsString(season, "air_date", ""),
			EpisodeCount: webui.AsInt(season, "episode_count", 0),
		})
	}
	return mi
}

// tmdbEpisodeFromHostItem 将宿主结构化 TMDBEpisodeItem 映射为插件 TMDBEpisode（#570）。
func tmdbEpisodeFromHostItem(it *pluginsdk.TMDBEpisodeItem) *TMDBEpisode {
	if it == nil {
		return nil
	}
	return &TMDBEpisode{
		SeasonNumber:  it.SeasonNumber,
		EpisodeNumber: it.EpisodeNumber,
		AirDate:       strings.TrimSpace(it.AirDate),
		EpisodeType:   strings.TrimSpace(it.EpisodeType),
		Name:          strings.TrimSpace(it.Name),
	}
}

// tmdbEpisodeFromRawMap 兼容旧宿主：结构化 Next/Last 缺失时从 Raw 原始对象提取；
// 只有 EpisodeType 仍以结构化字段优先（旧宿主 Raw 通常不含 episode_type）。
func tmdbEpisodeFromRawMap(raw map[string]any, key string) *TMDBEpisode {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	ep := &TMDBEpisode{
		SeasonNumber:  webui.AsInt(m, "season_number", 0),
		EpisodeNumber: webui.AsInt(m, "episode_number", 0),
		AirDate:       webui.AsString(m, "air_date", ""),
		EpisodeType:   webui.AsString(m, "episode_type", ""),
		Name:          webui.AsString(m, "name", ""),
	}
	if ep.SeasonNumber == 0 && ep.EpisodeNumber == 0 && ep.AirDate == "" && ep.Name == "" && ep.EpisodeType == "" {
		return nil
	}
	return ep
}

func formatTitleYearSimple(name, year string) string {
	n := strings.TrimSpace(name)
	y := extractYearStr(year)
	if n == "" {
		return ""
	}
	if y != "" && !strings.Contains(n, "("+y+")") && !strings.Contains(n, "（"+y+"）") {
		return fmt.Sprintf("%s (%s)", n, y)
	}
	return n
}

func resolveTMDBDomain(cfg Config) string {
	if d := strings.TrimSpace(cfg.TMDBAPIDomain); d != "" {
		return d
	}
	return defaultTMDBDomain
}

func resolveTMDBAPIKey(cfg Config) string {
	if k := strings.TrimSpace(cfg.TMDBAPIKey); k != "" {
		return k
	}
	return ""
}

func normalizeTMDBBase(domain string) string {
	d := strings.TrimSpace(domain)
	if d == "" {
		d = defaultTMDBDomain
	}
	if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
		d = "https://" + d
	}
	d = strings.TrimRight(d, "/")
	if !strings.HasSuffix(d, "/3") {
		d += "/3"
	}
	return d
}

func isTMDBBearerToken(k string) bool {
	return len(strings.TrimSpace(k)) > 40
}
