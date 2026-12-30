package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"path/filepath"
	"strings"
	"sync"
	"time"

	coverenc "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/encoding"
	coverrender "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/render"
)

const (
	previewJobTTL          = 2 * time.Minute
	previewRenderTimeout   = 15 * time.Minute
	previewSampleTitle     = "电影典藏"
	previewSampleItemCount = 128
	previewJPEGQuality     = 94
	previewMaxWidth        = 1920
	previewMaxHeight       = 1080
)

type previewResult struct {
	Width  int
	Height int
	Mime   string
	Data   []byte
}

type previewJob struct {
	ID      string
	status  string // rendering | complete | failed
	result  *previewResult
	errMsg  string
	created time.Time
	done    chan struct{}
	cancel  context.CancelFunc
}

type previewManager struct {
	mu      sync.Mutex
	jobs    map[string]*previewJob
	dataDir string
	tempDir string
	now     func() time.Time
}

func newPreviewManager() *previewManager {
	return &previewManager{jobs: map[string]*previewJob{}, now: time.Now}
}

func (m *previewManager) setDirs(dataDir, tempDir string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.dataDir, m.tempDir = dataDir, tempDir
	m.mu.Unlock()
}

func (m *previewManager) dirs() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dataDir, m.tempDir
}

func newPreviewID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (m *previewManager) pruneLocked() {
	now := m.now()
	for id, job := range m.jobs {
		if job.status != "rendering" && job.created.Add(previewJobTTL).Before(now) {
			delete(m.jobs, id)
		}
	}
}

// start 启动一个预览任务；同一时刻只允许一个渲染中的预览（对应上游 Semaphore(1)）。
func (m *previewManager) start(render func(context.Context) (*previewResult, error)) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	for _, job := range m.jobs {
		if job.status == "rendering" {
			return "", errors.New("已有预览正在生成，请稍后重试")
		}
	}
	id, err := newPreviewID()
	if err != nil {
		return "", fmt.Errorf("生成预览标识失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), previewRenderTimeout)
	job := &previewJob{ID: id, status: "rendering", done: make(chan struct{}), cancel: cancel}
	m.jobs[id] = job
	go func() {
		defer cancel()
		var res *previewResult
		var rerr error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					rerr = fmt.Errorf("预览渲染异常: %v", rec)
				}
			}()
			res, rerr = render(ctx)
		}()
		m.mu.Lock()
		job.created = m.now()
		if rerr != nil {
			job.status = "failed"
			job.errMsg = rerr.Error()
		} else if res == nil || len(res.Data) == 0 {
			job.status = "failed"
			job.errMsg = "预览生成失败"
		} else {
			job.status = "complete"
			job.result = res
		}
		close(job.done)
		m.mu.Unlock()
	}()
	return id, nil
}

func (m *previewManager) wait(id string) error {
	m.mu.Lock()
	job := m.jobs[id]
	m.mu.Unlock()
	if job == nil {
		return errors.New("预览已过期，请重新生成")
	}
	<-job.done
	return nil
}

func (m *previewManager) waitContext(ctx context.Context, id string) error {
	m.mu.Lock()
	job := m.jobs[id]
	m.mu.Unlock()
	if job == nil {
		return errors.New("预览已过期，请重新生成")
	}
	select {
	case <-job.done:
		return nil
	case <-ctx.Done():
		return errors.New("预览请求已取消")
	}
}

// status 返回 preview_status 所需元数据；错误返回上游中文文案。
func (m *previewManager) status(id string) (complete bool, width, height int, mime string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	job := m.jobs[id]
	if job == nil {
		return false, 0, 0, "", errors.New("预览已过期，请重新生成")
	}
	switch job.status {
	case "rendering":
		return false, 0, 0, "", nil
	case "failed":
		return false, 0, 0, "", errors.New(job.errMsg)
	default:
		return true, job.result.Width, job.result.Height, job.result.Mime, nil
	}
}

func (m *previewManager) image(id string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	job := m.jobs[id]
	if job == nil {
		return nil, "", errors.New("预览已过期，请重新生成")
	}
	switch job.status {
	case "rendering":
		return nil, "", errors.New("预览尚未生成完成")
	case "failed":
		return nil, "", errors.New(job.errMsg)
	default:
		return job.result.Data, job.result.Mime, nil
	}
}

func (m *previewManager) cancelAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, job := range m.jobs {
		if job.status == "rendering" {
			job.cancel()
		}
		delete(m.jobs, id)
	}
}

func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: clampInt(quality, 1, 100)}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func previewTitleSubtitle(cfg Config) (string, string) {
	title, subtitle := previewSampleTitle, ""
	lines := strings.Split(cfg.TitleConfig, "\n")
	if len(lines) > 0 && lines[0] != "" {
		if _, value, ok := strings.Cut(lines[0], "="); ok {
			zh, en, _ := strings.Cut(value, "|")
			if s := strings.TrimSpace(zh); s != "" {
				title = s
			}
			if s := strings.TrimSpace(en); s != "" {
				subtitle = s
			}
		}
	}
	return truncateRunes(title, 120), truncateRunes(subtitle, 180)
}

// renderPreview 只用随包样例源图渲染当前设置预览，不读取/写入任何媒体服务器。
func (p *Plugin) renderPreview(ctx context.Context, cfg Config) (*previewResult, error) {
	title, subtitle := previewTitleSubtitle(cfg)
	sources := coverrender.SampleSources()
	if len(sources) > cfg.SourceLimit {
		sources = sources[:cfg.SourceLimit]
	}
	if len(sources) == 0 {
		return nil, errors.New("预览样例图片缺失")
	}
	width, height, animated := cfg.OutputSize()
	factor := 1.0
	if width > previewMaxWidth {
		factor = mathMin(float64(previewMaxWidth)/float64(width), factor)
	}
	if height > previewMaxHeight {
		factor = mathMin(float64(previewMaxHeight)/float64(height), factor)
	}
	if factor < 1 {
		width = maxInt(1, roundToInt(float64(width)*factor))
		height = maxInt(1, roundToInt(float64(height)*factor))
	}
	base := buildRenderOptions(cfg, title, subtitle, previewSampleItemCount, width, height, p.fontDir(), previewJPEGQuality)
	if !animated {
		base.AnimationFormat = "jpeg"
	}
	renderer, err := coverrender.New(base)
	if err != nil {
		return nil, err
	}
	if !animated {
		img, err := renderer.RenderStatic(sources)
		if err != nil {
			return nil, err
		}
		data, err := encodeJPEG(img, previewJPEGQuality)
		if err != nil {
			return nil, fmt.Errorf("预览编码失败: %w", err)
		}
		b := img.Bounds()
		return &previewResult{Width: b.Dx(), Height: b.Dy(), Mime: "image/jpeg", Data: data}, nil
	}
	// 上游预览动态始终输出 WebP，忽略 animation_format 配置。
	duration := clampInt(cfg.AnimationDuration, 2, 60)
	fps := clampInt(cfg.AnimationFPS, 1, 30)
	frameCount := duration * fps
	if frameCount > 500 {
		frameCount = 500
	}
	if frameCount < 2 {
		frameCount = 2
	}
	_, tempDir := p.dataPaths()
	encOpts := coverenc.Options{
		Width: width, Height: height, Format: "webp", GIFColors: cfg.AnimationColors,
		Seconds: duration, FrameCount: frameCount,
		FFmpegPath: coverenc.DetectFFmpeg(), TempDir: tempDir,
		Timeout: 15 * time.Minute, MaxBytes: 20 << 20,
	}
	data, err := coverenc.EncodeAnimated(ctx, encOpts, func(emit func(int, image.Image) error) error {
		return renderer.RenderAnimated(ctx, sources, emit)
	})
	if err != nil {
		return nil, err
	}
	return &previewResult{Width: width, Height: height, Mime: "image/webp", Data: data}, nil
}

func (p *Plugin) previewPaths() (string, string) {
	return p.dataPaths()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func mathMin(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func previewTempDirForTest(tempDir string) string {
	if tempDir == "" {
		return filepath.Join("tmp")
	}
	return tempDir
}
