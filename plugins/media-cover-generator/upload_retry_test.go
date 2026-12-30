package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestMaxWidthRetryLadderStrictlyDecreasing(t *testing.T) {
	for _, rw := range []int{0, 800, 1280, 1920, 3840} {
		ladder := maxWidthRetryLadder(rw)
		if len(ladder) == 0 {
			t.Fatalf("renderWidth=%d ladder 为空", rw)
		}
		for i, w := range ladder {
			if w <= 0 || w > 4096 {
				t.Fatalf("renderWidth=%d 非法档位 %d", rw, w)
			}
			if i > 0 && w >= ladder[i-1] {
				t.Fatalf("renderWidth=%d ladder 未严格递减: %v", rw, ladder)
			}
		}
	}
	got := maxWidthRetryLadder(1920)
	if len(got) != 3 || got[0] != 3840 || got[1] != 1920 || got[2] != 960 {
		t.Fatalf("1080p ladder 不符合预期: %v", got)
	}
}

type ladderImageHost struct {
	*fakeHost
	mu              sync.Mutex
	queries         []pluginsdk.MediaServerItemImageQuery
	successMaxWidth int // 正整数：MaxWidth <= successMaxWidth 成功，其余报 ErrResponseTooLarge；<=0 时全部超限
	errAtWidth      map[int]error
	payload         []byte
}

func (h *ladderImageHost) GetMediaServerItemImage(_ context.Context, _, _ string, q pluginsdk.MediaServerItemImageQuery) (*pluginsdk.MediaServerItemImageResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queries = append(h.queries, q)
	if err, ok := h.errAtWidth[q.MaxWidth]; ok {
		return nil, err
	}
	if h.successMaxWidth <= 0 || q.MaxWidth == 0 || q.MaxWidth > h.successMaxWidth {
		return nil, fmt.Errorf("宿主图片响应超限: %w", pluginsdk.ErrResponseTooLarge)
	}
	return &pluginsdk.MediaServerItemImageResponse{Data: append([]byte(nil), h.payload...), ContentType: "image/jpeg"}, nil
}

func TestFetchImageMultiStepLadderAndNonSizeErrorStops(t *testing.T) {
	img := testJPEG(t, testColorYellow, 32, 18)
	cfg := defaultConfig()
	cfg.Resolution = "1080p"
	cfg.CleanImages = false

	// 首档 3840 仍超限，下一档 1920 成功。
	cache, err := newSourceCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &ladderImageHost{fakeHost: newFakeHost(), successMaxWidth: 1920, payload: img}
	r := &generationRun{ctx: context.Background(), cfg: cfg, host: h, cache: cache, serverID: "s1"}
	got, err := r.fetchImage("item-1", "Backdrop", "tag-a")
	if err != nil || !bytes.Equal(got, img) {
		t.Fatalf("阶梯重试应成功: err=%v", err)
	}
	widths := []int{}
	for _, q := range h.queries {
		widths = append(widths, q.MaxWidth)
	}
	if len(widths) != 3 || widths[0] != 0 || widths[1] != 3840 || widths[2] != 1920 {
		t.Fatalf("max_width 序列不符合预期: %v", widths)
	}

	// 重试中出现非超限错误（如 403 权限）必须立即停止，不消耗后续档位。
	h2 := &ladderImageHost{
		fakeHost: newFakeHost(), successMaxWidth: 10,
		errAtWidth: map[int]error{3840: errors.New("权限不足 (403)")}, payload: img,
	}
	cache2, _ := newSourceCache(t.TempDir())
	r2 := &generationRun{ctx: context.Background(), cfg: cfg, host: h2, cache: cache2, serverID: "s1"}
	if _, err := r2.fetchImage("item-2", "Primary", "tag-b"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("应返回非超限错误: %v", err)
	}
	if len(h2.queries) != 2 || h2.queries[1].MaxWidth != 3840 {
		t.Fatalf("非超限错误不应继续重试后续宽度: %+v", h2.queries)
	}

	// 全部档位均超限时返回 ErrResponseTooLarge 且不写负缓存。
	h3 := &ladderImageHost{fakeHost: newFakeHost(), successMaxWidth: 0, payload: img}
	cache3, _ := newSourceCache(t.TempDir())
	r3 := &generationRun{ctx: context.Background(), cfg: cfg, host: h3, cache: cache3, serverID: "s1"}
	if _, err := r3.fetchImage("item-3", "Thumb", "tag-c"); !errors.Is(err, pluginsdk.ErrResponseTooLarge) {
		t.Fatalf("全部超限应返回 ErrResponseTooLarge: %v", err)
	}
	if len(h3.queries) != 1+len(maxWidthRetryLadder(r3.width())) {
		t.Fatalf("重试次数应有界: %d", len(h3.queries))
	}
	if _, ok := cache3.read(sourceCacheKey("s1", "item-3", "Thumb", "tag-c")); ok {
		t.Fatal("失败不应写入缓存")
	}
}

func noisyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(rng.Intn(256))
		img.Pix[i+1] = uint8(rng.Intn(256))
		img.Pix[i+2] = uint8(rng.Intn(256))
		img.Pix[i+3] = 255
	}
	raw, err := encodeJPEG(img, 100)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestShrinkJPEGForUploadLimitCandidates(t *testing.T) {
	raw := noisyJPEG(t, 640, 360)
	limit := int64(len(raw)) * 3 / 5
	out := shrinkJPEGForUploadLimit(raw, limit, 4)
	if len(out) == 0 || len(out) > 4 {
		t.Fatalf("候选数量异常: %d", len(out))
	}
	last := len(raw)
	for i, b := range out {
		if int64(len(b)) > limit || len(b) >= last {
			t.Fatalf("候选 %d 未满足体积约束: %d (limit=%d prev=%d)", i, len(b), limit, last)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width <= 0 {
			t.Fatalf("候选 %d 不是有效 JPEG: %v", i, err)
		}
		last = len(b)
	}
	if got := shrinkJPEGForUploadLimit([]byte("not-jpeg"), limit, 4); got != nil {
		t.Fatal("非 JPEG 不应产生重编码候选")
	}
}

// startPrimaryImageUDSMock 在本地 Unix Socket 上模拟宿主 HTTP 接口，使 SDK 产生真实的 IsHostStatus / IsResponseTooLarge 错误。
func startPrimaryImageUDSMock(t *testing.T, handler http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mgc-uds")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatalf("listen unix socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
	})
	return sock
}

func TestUploadPrimaryImageWithFallbackRetriesReal413OverBridge(t *testing.T) {
	orig := noisyJPEG(t, 800, 450)
	limit := int64(len(orig)) * 2 / 3

	var mu sync.Mutex
	sizes := []int{}
	sock := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/host/v1/mediaserver/servers/s1/libraries/lib1/primary-image" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sizes = append(sizes, len(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// 与宿主 readLibraryPrimaryImageUpload 一致：HTTP 413 且 code 为空（非 response_too_large）。
		if int64(len(body)) > limit {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"success":false,"message":"请求体超过 20 MiB 上限"}`))
			return
		}
		resp := pluginsdk.SetMediaServerLibraryPrimaryImageResponse{Success: true, Server: "s1", LibraryID: "lib1", SizeBytes: int64(len(body)), Message: "ok"}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	hc := pluginsdk.NewHostClient(sock, "test-token")
	resp, err := uploadPrimaryImageWithFallback(context.Background(), hc, "s1", "lib1", orig, "image/jpeg")
	if err != nil || resp == nil || !resp.Success {
		t.Fatalf("413 后降体积重传应成功: resp=%+v err=%v", resp, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) < 2 || sizes[0] != len(orig) || sizes[len(sizes)-1] > int(limit) {
		t.Fatalf("上传体积变化不符合预期: %v (orig=%d limit=%d)", sizes, len(orig), limit)
	}
}

func TestUploadPrimaryImageWithFallbackErrorClassification(t *testing.T) {
	jpegData := noisyJPEG(t, 160, 90)

	// 1) 上传返回 ErrResponseTooLarge（读响应超限）而非 413：绝不重试上传。
	uh := &fakeUploadHost{err: fmt.Errorf("响应体超限: %w", pluginsdk.ErrResponseTooLarge)}
	if _, err := uploadPrimaryImageWithFallback(context.Background(), uh, "s1", "l1", jpegData, "image/jpeg"); !errors.Is(err, pluginsdk.ErrResponseTooLarge) {
		t.Fatalf("应透传 ErrResponseTooLarge: %v", err)
	}
	if uh.calls != 1 {
		t.Fatalf("非 413 超限不应重试上传，实际调用 %d 次", uh.calls)
	}

	// 2) 真实 HTTP 403（权限不足）不重试。
	sock403 := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"message":"forbidden"}`))
	}))
	if _, err := uploadPrimaryImageWithFallback(context.Background(), pluginsdk.NewHostClient(sock403, "tok"), "s1", "l1", jpegData, "image/jpeg"); err == nil {
		t.Fatal("403 应返回错误")
	} else if pluginsdk.IsHostStatus(err, http.StatusRequestEntityTooLarge) {
		t.Fatalf("403 不应被误判为 413: %v", err)
	}

	// 3) 非 JPEG（如动态 GIF）遇到 413 不做有损静态重编码，直接返回 413。
	gifBytes := []byte("GIF89a-not-really-decoded")
	sock413 := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"success":false,"message":"too large"}`))
	}))
	_, err := uploadPrimaryImageWithFallback(context.Background(), pluginsdk.NewHostClient(sock413, "tok"), "s1", "l1", gifBytes, "image/gif")
	if err == nil || !pluginsdk.IsHostStatus(err, http.StatusRequestEntityTooLarge) {
		t.Fatalf("GIF 413 应原样返回 413 状态: %v", err)
	}

	// 4) 真实 413 持续拒绝时重试次数有界（<=5），且重传字节严格递减。
	count := 0
	sockAlways413 := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		count++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"success":false,"message":"too large"}`))
	}))
	_, err = uploadPrimaryImageWithFallback(context.Background(), pluginsdk.NewHostClient(sockAlways413, "tok"), "s1", "l1", jpegData, "image/jpeg")
	if err == nil || !pluginsdk.IsHostStatus(err, http.StatusRequestEntityTooLarge) {
		t.Fatalf("持续 413 应返回最后 413 错误: %v", err)
	}
	if count < 1 || count > 5 {
		t.Fatalf("持续 413 重试次数应有界 (1..5): %d", count)
	}
}

type fakeUploadHost struct {
	*fakeHost
	err    error
	calls  int
	bodies [][]byte
}

func (f *fakeUploadHost) SetMediaServerLibraryPrimaryImage(_ context.Context, _, _ string, data []byte, _ string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error) {
	f.calls++
	f.bodies = append(f.bodies, append([]byte(nil), data...))
	if f.err != nil {
		return nil, f.err
	}
	return &pluginsdk.SetMediaServerLibraryPrimaryImageResponse{Success: true, SizeBytes: int64(len(data))}, nil
}

func TestMediaExistsRequestPreservesExternalIdentityJSONTags(t *testing.T) {
	req := mediaExistsRequestForTarget(eventMediaTarget{
		MediaSource: "douban", MediaID: "35267215", Title: "测试", Year: "2024", MediaType: "电影", TMDBID: 999,
	})
	if req.MediaSource != "douban" || req.MediaID != "35267215" {
		t.Fatalf("外部身份必须原样透传: %+v", req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, key := range []string{"media_source", "media_id", "tmdb_id", "type", "media_type"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("MediaExistsRequest 缺少 JSON 字段 %q: %s", key, string(raw))
		}
	}
}
