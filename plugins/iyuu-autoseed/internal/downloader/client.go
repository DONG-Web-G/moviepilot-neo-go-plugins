package downloader

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config configures a direct qBittorrent or Transmission connection.
type Config struct {
	Type     string `json:"type"` // qbittorrent | transmission
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Torrent represents a normalized torrent entry.
type Torrent struct {
	Hash string `json:"hash"`
	// AltHashes 为宿主快照投影的其它 info_hash 身份（infohash_v1 / infohash_v2），
	// 仅用于跨下载器 Hybrid 查重；向宿主发起 Add/Control/Delete 仍优先传主 Hash。
	AltHashes   []string `json:"alt_hashes,omitempty"`
	Name        string   `json:"name"`
	SavePath    string   `json:"save_path"`
	ContentPath string   `json:"content_path"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
	Size        int64    `json:"size"`
	Progress    float64  `json:"progress"`
	State       string   `json:"state"`
	Tracker     string   `json:"tracker"`
	Trackers    []string `json:"trackers"`
	AddedOn     int64    `json:"added_on"`
	SeedingSec  int64    `json:"seeding_sec"`
	// 上游 2.47 __qb_recheck_complete / 拆包排除所需的完整性字段（宿主快照提供时填充）。
	AmountLeft       int64 `json:"amount_left,omitempty"`
	HasAmountLeft    bool  `json:"-"`
	PiecesNum        int64 `json:"pieces_num,omitempty"`
	PiecesHave       int64 `json:"pieces_have,omitempty"`
	HasPieces        bool  `json:"-"`
	CompletedBool    bool  `json:"-"`
	HasCompletedBool bool  `json:"-"`
	TotalSizeBytes   int64 `json:"total_size,omitempty"`
	// #632 downloader.file_selection.v1：selected_size（已勾选文件字节数）与 has_unwanted_files（存在未勾选的非零字节文件）。
	// 上游 2.47 auto_seed 对 qB 源按 total_size != completed 排除拆包（部分勾选）种子；宿主 completed 是布尔完成态，
	// 无法直接比较字节数，改用 HasUnwantedFiles（或 selected_size < total_size）还原该判定。
	SelectedSizeBytes     int64 `json:"selected_size,omitempty"`
	HasSelectedSize       bool  `json:"-"`
	HasUnwantedFiles      bool  `json:"has_unwanted_files,omitempty"`
	HasUnwantedFilesKnown bool  `json:"-"`
}

// AddOptions specifies how to add a torrent to a downloader.
type AddOptions struct {
	TorrentBytes []byte
	FileName     string
	URL          string
	SavePath     string
	Category     string
	Tags         []string
	Paused       bool
	SkipChecking bool
	ForceStart   bool
	// InfoHash 可选：用于 qBittorrent 返回 "Fails." 时探测种子是否已存在（区分重复与真正失败）。
	InfoHash string
}

// NormalizeType 归一化下载器类型别名；无法识别时返回空串。
func NormalizeType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "qb", "qbittorrent":
		return "qbittorrent"
	case "tr", "transmission":
		return "transmission"
	case "rt", "rtorrent":
		return "rtorrent"
	default:
		return ""
	}
}

// IsQBit 判断配置的下载器类型是否为 qBittorrent（兼容 qb/qbittorrent 及大小写）。
func IsQBit(t string) bool { return NormalizeType(t) == "qbittorrent" }

// IsTransmission 判断配置的下载器类型是否为 Transmission（兼容 tr/transmission 及大小写）。
func IsTransmission(t string) bool { return NormalizeType(t) == "transmission" }

// IsRTorrent 判断配置的下载器类型是否为 rTorrent（宿主导入的 rtorrent 下载器）。
func IsRTorrent(t string) bool { return NormalizeType(t) == "rtorrent" }

// Client is a unified qBittorrent / Transmission downloader client.
// AddTorrent 返回 (added, already)：added=true 表示本次新加入；
// already=true 表示下载器里已存在该种子（未做实际添加）；
// 两者均为 false 且 err==nil 的情况不应出现，实现应以错误返回。
type Client interface {
	ListTorrents(ctx context.Context) ([]Torrent, error)
	AddTorrent(ctx context.Context, opts AddOptions) (added bool, already bool, err error)
	DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error
	// SetTags 追加/设置标签：qBittorrent 为追加(addTags)，Transmission 为替换(torrent-set labels)。
	SetTags(ctx context.Context, hashes []string, tags []string) error
	// RecheckTorrents 请求下载器重新校验指定 info_hash 的种子（qB 5.x skip_checking 失效的补偿路径）。
	RecheckTorrents(ctx context.Context, hashes []string) error
	// StartTorrents 开始已校验完成的种子做种（V3 check_recheck 的 start_torrents）。
	StartTorrents(ctx context.Context, hashes []string) error
}

// maxResponseBytes 单次下载器 API 响应体上限；超过即报错，避免静默截断成不完整列表。
const maxResponseBytes = 32 << 20

// readLimited 读取响应体并检测超限。
func readLimited(r io.Reader, max int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, fmt.Errorf("响应超过 %d 字节上限", max)
	}
	return raw, nil
}

// New creates a Downloader Client from Config.
func New(cfg Config) (Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	if base == "" {
		return nil, errors.New("下载器地址不能为空")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	switch NormalizeType(cfg.Type) {
	case "qbittorrent":
		// 容错：用户可能粘贴了带 /api/v2 后缀的地址
		base = strings.TrimSuffix(base, "/api/v2")
		jar, _ := cookiejar.New(nil)
		return &QBClient{
			baseURL:  base,
			username: cfg.Username,
			password: cfg.Password,
			http:     &http.Client{Jar: jar, Timeout: 30 * time.Second},
		}, nil
	case "transmission":
		// 容错：用户可能粘贴了 WebUI 地址（.../transmission/web/）
		rpc := strings.TrimSuffix(base, "/transmission/web")
		if !strings.HasSuffix(rpc, "/transmission/rpc") {
			rpc += "/transmission/rpc"
		}
		return &TRClient{
			rpcURL:   rpc,
			username: cfg.Username,
			password: cfg.Password,
			http:     &http.Client{Timeout: 30 * time.Second},
		}, nil
	default:
		return nil, fmt.Errorf("不支持的下载器类型: %s", cfg.Type)
	}
}

// ---------------- qBittorrent ----------------

type QBClient struct {
	baseURL  string
	username string
	password string
	http     *http.Client
	mu       sync.Mutex
	loggedIn bool
}

func (q *QBClient) loginLocked(ctx context.Context) error {
	if q.loggedIn {
		return nil
	}
	if q.username == "" && q.password == "" {
		q.loggedIn = true
		return nil
	}
	form := url.Values{"username": {q.username}, "password": {q.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.baseURL+"/")
	resp, err := q.http.Do(req)
	if err != nil {
		return fmt.Errorf("qBittorrent 登录请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if rerr != nil {
		return fmt.Errorf("qBittorrent 登录响应读取失败: %w", rerr)
	}
	trimmed := strings.TrimSpace(string(body))
	if resp.StatusCode >= 400 || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("qBittorrent 登录失败 (%d): %s", resp.StatusCode, trimmed)
	}
	// qB 登录成功固定返回 "Ok."；部分版本 204 无 body。其余（含空 body、Fails.、HTML 页面）一律失败。
	lower := strings.ToLower(trimmed)
	if resp.StatusCode != http.StatusNoContent && lower != "ok" && lower != "ok." {
		return fmt.Errorf("qBittorrent 登录失败: 非预期响应 %q", truncateBody(trimmed))
	}
	q.loggedIn = true
	return nil
}

func truncateBody(s string) string {
	if len(s) <= 200 {
		return s
	}
	return s[:200] + "…"
}

func (q *QBClient) do(ctx context.Context, method, path, ct string, body []byte) ([]byte, int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if err := q.loginLocked(ctx); err != nil {
			return nil, 0, err
		}
		var rdr io.Reader
		if len(body) > 0 {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, q.baseURL+path, rdr)
		if err != nil {
			return nil, 0, err
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Referer", q.baseURL+"/")
		resp, err := q.http.Do(req)
		if err != nil {
			return nil, 0, fmt.Errorf("qBittorrent 请求 %s 失败: %w", path, err)
		}
		raw, rerr := readLimited(resp.Body, maxResponseBytes)
		resp.Body.Close()
		if rerr != nil {
			return nil, resp.StatusCode, fmt.Errorf("读取 qBittorrent 响应 %s 失败: %w", path, rerr)
		}
		if resp.StatusCode == http.StatusForbidden && attempt == 0 {
			q.loggedIn = false
			continue
		}
		return raw, resp.StatusCode, nil
	}
	return nil, http.StatusForbidden, errors.New("qBittorrent 认证失败")
}

func (q *QBClient) ListTorrents(ctx context.Context) ([]Torrent, error) {
	raw, code, err := q.do(ctx, http.MethodGet, "/api/v2/torrents/info", "", nil)
	if err != nil {
		return nil, err
	}
	if code >= 400 {
		return nil, fmt.Errorf("qBittorrent 获取种子列表失败 (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	var rows []struct {
		Hash        string  `json:"hash"`
		Name        string  `json:"name"`
		SavePath    string  `json:"save_path"`
		Category    string  `json:"category"`
		Tags        string  `json:"tags"`
		Size        int64   `json:"size"`
		Progress    float64 `json:"progress"`
		State       string  `json:"state"`
		Tracker     string  `json:"tracker"`
		AddedOn     int64   `json:"added_on"`
		SeedingTime int64   `json:"seeding_time"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(rows))
	for _, r := range rows {
		var tags []string
		for _, t := range strings.Split(r.Tags, ",") {
			if st := strings.TrimSpace(t); st != "" {
				tags = append(tags, st)
			}
		}
		out = append(out, Torrent{
			Hash:       strings.ToLower(strings.TrimSpace(r.Hash)),
			Name:       r.Name,
			SavePath:   r.SavePath,
			Category:   r.Category,
			Tags:       tags,
			Size:       r.Size,
			Progress:   r.Progress,
			State:      r.State,
			Tracker:    r.Tracker,
			AddedOn:    r.AddedOn,
			SeedingSec: r.SeedingTime,
		})
	}
	return out, nil
}

func (q *QBClient) AddTorrent(ctx context.Context, opts AddOptions) (bool, bool, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if len(opts.TorrentBytes) > 0 {
		fn := opts.FileName
		if fn == "" {
			fn = "upload.torrent"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename=%q`, fn))
		h.Set("Content-Type", "application/x-bittorrent")
		part, err := mw.CreatePart(h)
		if err != nil {
			return false, false, err
		}
		if _, err := part.Write(opts.TorrentBytes); err != nil {
			return false, false, err
		}
	} else if opts.URL != "" {
		_ = mw.WriteField("urls", opts.URL)
	} else {
		return false, false, errors.New("缺少种子内容或 URL")
	}
	if opts.SavePath != "" {
		_ = mw.WriteField("savepath", opts.SavePath)
		_ = mw.WriteField("autoTMM", "false")
	}
	if opts.Category != "" {
		_ = mw.WriteField("category", opts.Category)
	}
	if len(opts.Tags) > 0 {
		_ = mw.WriteField("tags", strings.Join(opts.Tags, ","))
	}
	pausedStr := strconv.FormatBool(opts.Paused)
	_ = mw.WriteField("paused", pausedStr)
	_ = mw.WriteField("stopped", pausedStr)
	if opts.SkipChecking {
		// qB 4.x 有效；5.x 已移除该参数，但保留旧版兼容
		_ = mw.WriteField("skip_checking", "true")
	}
	if opts.ForceStart && !opts.Paused {
		_ = mw.WriteField("forced", "true")
	}
	_ = mw.Close()

	raw, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/add", mw.FormDataContentType(), buf.Bytes())
	if err != nil {
		return false, false, err
	}
	if code == http.StatusConflict {
		return false, true, nil // already exists（WebAPI 2.14.0+ / qB 5.2+）
	}
	body := strings.TrimSpace(string(raw))
	if code >= 400 {
		return false, false, fmt.Errorf("qBittorrent 添加种子失败 (%d): %s", code, truncateBody(body))
	}
	// 只有 "Ok." 才算新增；"Fails." 可能是旧版 qB 的重复种子，也可能是真正的失败。
	if strings.EqualFold(body, "Ok.") {
		return true, false, nil
	}
	if strings.EqualFold(body, "Fails.") {
		if qh := strings.TrimSpace(opts.InfoHash); qh != "" {
			if exists, xerr := q.torrentExists(ctx, qh); xerr == nil && exists {
				return false, true, nil
			}
		}
		return false, false, fmt.Errorf("qBittorrent 添加种子失败: %s", body)
	}
	// 空 body / HTML 登录页 / 反代错误页等一律视为失败，避免假成功写入 doneSet。
	return false, false, fmt.Errorf("qBittorrent 添加种子返回未知响应 (%d): %q", code, truncateBody(body))
}

// torrentExists 通过 /api/v2/torrents/info?hashes= 探测下载器中是否已有指定 info_hash。
func (q *QBClient) torrentExists(ctx context.Context, hash string) (bool, error) {
	raw, code, err := q.do(ctx, http.MethodGet, "/api/v2/torrents/info?hashes="+url.QueryEscape(hash), "", nil)
	if err != nil {
		return false, err
	}
	if code >= 400 {
		return false, fmt.Errorf("qBittorrent 查询种子失败 (%d)", code)
	}
	var rows []struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// RecheckTorrents 调用 /api/v2/torrents/recheck。qB 4.x/5.x 都支持该端点。
func (q *QBClient) RecheckTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{"hashes": {strings.Join(hashes, "|")}}
	_, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/recheck", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 重新校验失败 (%d)", code)
	}
	return nil
}

// StartTorrents 调用 /api/v2/torrents/start。qB 5.x 使用 stop/start，
// 老版本（4.x）只有 pause/resume：start 返回 404/405 时回退 resume，其他错误直接上报。
func (q *QBClient) StartTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{"hashes": {strings.Join(hashes, "|")}}
	raw, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/start", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		// 老版本 qB 4.x 只有 resume
		raw, code, err = q.do(ctx, http.MethodPost, "/api/v2/torrents/resume", "application/x-www-form-urlencoded", []byte(form.Encode()))
		if err != nil {
			return err
		}
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 开始种子失败 (%d): %s", code, truncateBody(strings.TrimSpace(string(raw))))
	}
	return nil
}

func (q *QBClient) DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{
		"hashes":      {strings.Join(hashes, "|")},
		"deleteFiles": {strconv.FormatBool(deleteFiles)},
	}
	raw, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/delete", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 删除种子失败 (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (q *QBClient) SetTags(ctx context.Context, hashes []string, tags []string) error {
	if len(hashes) == 0 || len(tags) == 0 {
		return nil
	}
	form := url.Values{
		"hashes": {strings.Join(hashes, "|")},
		"tags":   {strings.Join(tags, ",")},
	}
	_, code, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/addTags", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return err
	}
	if code >= 400 {
		return fmt.Errorf("qBittorrent 添加标签失败 (%d)", code)
	}
	return nil
}

// ---------------- Transmission ----------------

type TRClient struct {
	rpcURL    string
	username  string
	password  string
	http      *http.Client
	mu        sync.Mutex
	sessionID string
}

func (t *TRClient) rpc(ctx context.Context, method string, args map[string]any, out any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	payload, err := json.Marshal(map[string]any{
		"method":    method,
		"arguments": args,
	})
	if err != nil {
		return fmt.Errorf("Transmission RPC 请求编码失败: %w", err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.rpcURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if t.sessionID != "" {
			req.Header.Set("X-Transmission-Session-Id", t.sessionID)
		}
		if t.username != "" || t.password != "" {
			req.SetBasicAuth(t.username, t.password)
		}
		resp, err := t.http.Do(req)
		if err != nil {
			return fmt.Errorf("Transmission RPC 请求失败: %w", err)
		}
		raw, rerr := readLimited(resp.Body, maxResponseBytes)
		sid := resp.Header.Get("X-Transmission-Session-Id")
		resp.Body.Close()
		if rerr != nil {
			return fmt.Errorf("读取 Transmission RPC 响应失败: %w", rerr)
		}
		if resp.StatusCode == http.StatusConflict && sid != "" && attempt == 0 {
			t.sessionID = sid
			continue
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("Transmission RPC %s HTTP %d: %s", method, resp.StatusCode, truncateBody(strings.TrimSpace(string(raw))))
		}
		var env struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("Transmission RPC %s 响应解析失败: %w", method, err)
		}
		if env.Result != "success" {
			return fmt.Errorf("Transmission RPC 错误: %s", env.Result)
		}
		if out != nil {
			if len(env.Arguments) == 0 || string(env.Arguments) == "null" {
				return fmt.Errorf("Transmission RPC %s 响应缺少 arguments", method)
			}
			if err := json.Unmarshal(env.Arguments, out); err != nil {
				return fmt.Errorf("Transmission RPC %s arguments 解析失败: %w", method, err)
			}
		}
		return nil
	}
	return errors.New("Transmission Session 握手失败")
}

func (t *TRClient) ListTorrents(ctx context.Context) ([]Torrent, error) {
	var res struct {
		Torrents []struct {
			ID          int64    `json:"id"`
			HashString  string   `json:"hashString"`
			Name        string   `json:"name"`
			DownloadDir string   `json:"downloadDir"`
			Labels      []string `json:"labels"`
			TotalSize   int64    `json:"totalSize"`
			PercentDone float64  `json:"percentDone"`
			Status      int      `json:"status"`
			AddedDate   int64    `json:"addedDate"`
			SecondsSeed int64    `json:"secondsSeeding"`
			Trackers    []struct {
				Announce string `json:"announce"`
			} `json:"trackers"`
		} `json:"torrents"`
	}
	err := t.rpc(ctx, "torrent-get", map[string]any{
		"fields": []string{"id", "hashString", "name", "downloadDir", "labels", "totalSize", "percentDone", "status", "addedDate", "secondsSeeding", "trackers"},
	}, &res)
	if err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(res.Torrents))
	for _, r := range res.Torrents {
		var trs []string
		for _, tr := range r.Trackers {
			if tr.Announce != "" {
				trs = append(trs, tr.Announce)
			}
		}
		firstTr := ""
		if len(trs) > 0 {
			firstTr = trs[0]
		}
		state := "stopped"
		switch r.Status {
		case 1, 2:
			state = "checking"
		case 3, 4:
			state = "downloading"
		case 5, 6:
			state = "seeding"
		}
		out = append(out, Torrent{
			Hash:       strings.ToLower(strings.TrimSpace(r.HashString)),
			Name:       r.Name,
			SavePath:   r.DownloadDir,
			Tags:       r.Labels,
			Size:       r.TotalSize,
			Progress:   r.PercentDone,
			State:      state,
			Tracker:    firstTr,
			Trackers:   trs,
			AddedOn:    r.AddedDate,
			SeedingSec: r.SecondsSeed,
		})
	}
	return out, nil
}

func (t *TRClient) AddTorrent(ctx context.Context, opts AddOptions) (bool, bool, error) {
	args := map[string]any{
		"paused": opts.Paused,
	}
	if len(opts.TorrentBytes) > 0 {
		args["metainfo"] = base64.StdEncoding.EncodeToString(opts.TorrentBytes)
	} else if opts.URL != "" {
		args["filename"] = opts.URL
	} else {
		return false, false, errors.New("缺少种子内容或 URL")
	}
	if opts.SavePath != "" {
		args["download-dir"] = opts.SavePath
	}
	// 说明：Transmission 不支持 skip_checking；torrent-add 的 labels 参数仅 RPC v17+ 支持，
	// 为兼容 TR 3.x（RPC v16）统一在添加成功后用 torrent-set(labels) 设置标签，避免重复发送。
	_ = opts.SkipChecking
	var addRes struct {
		TorrentAdded *struct {
			ID int64 `json:"id"`
		} `json:"torrent-added"`
		TorrentDuplicate *struct {
			ID int64 `json:"id"`
		} `json:"torrent-duplicate"`
	}
	if err := t.rpc(ctx, "torrent-add", args, &addRes); err != nil {
		return false, false, err
	}
	if addRes.TorrentDuplicate != nil {
		return false, true, nil
	}
	if addRes.TorrentAdded != nil {
		if len(opts.Tags) > 0 {
			// 标签设置失败不影响"已添加"事实；返回错误会让上层误记为失败并缓存。
			_ = t.rpc(ctx, "torrent-set", map[string]any{
				"ids":    []int64{addRes.TorrentAdded.ID},
				"labels": opts.Tags,
			}, nil)
		}
		return true, false, nil
	}
	return false, false, errors.New("Transmission torrent-add 未返回 torrent-added/torrent-duplicate")
}

// RecheckTorrents 调用 Transmission 的 torrent-verify；TR 添加后本来就会自动校验，
// 这里仅用于显式重新校验（如用户手动要求）。
func (t *TRClient) RecheckTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-verify", map[string]any{"ids": hashes}, nil)
}

// StartTorrents 调用 Transmission 的 torrent-start。
func (t *TRClient) StartTorrents(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-start", map[string]any{"ids": hashes}, nil)
}

func (t *TRClient) DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) error {
	if len(hashes) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-remove", map[string]any{
		"ids":               hashes,
		"delete-local-data": deleteFiles,
	}, nil)
}

func (t *TRClient) SetTags(ctx context.Context, hashes []string, tags []string) error {
	if len(hashes) == 0 || len(tags) == 0 {
		return nil
	}
	return t.rpc(ctx, "torrent-set", map[string]any{
		"ids":    hashes,
		"labels": tags,
	}, nil)
}
