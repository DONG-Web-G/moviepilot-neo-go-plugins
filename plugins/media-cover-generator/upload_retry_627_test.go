package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestUploadPrimaryImageUpstream413ShrinksPastProxyLimit 验证 #627（PR #628）修复后：
// 上游 Emby/Jellyfin（或前置 Nginx 反向代理）返回的 413 经桥透传为真实 HTTP 413
// （Message 为「封面图片超过大小上限（本地或媒体服务器拒绝）」，code 为空）时，
// 即使原图远小于 20 MiB、但重试前两个纯降质量档仍压不到代理较小上限以下，
// 均匀抽样后的候选也能在有限次数内降到限制以内并成功上传。
func TestUploadPrimaryImageUpstream413ShrinksPastProxyLimit(t *testing.T) {
	orig := noisyJPEG(t, 1600, 900)
	// 上游代理限制设为原图的 1/4（例如 Nginx client_max_body_size 场景 + base64 膨胀），
	// 单靠 q86/q78 同尺寸降质量无法降到该阈值以下，必须等比缩尺寸。
	limit := int64(len(orig)) / 4
	if limit <= 0 {
		t.Fatalf("unexpected test jpeg size: %d", len(orig))
	}

	var mu sync.Mutex
	sizes := []int{}
	sock := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sizes = append(sizes, len(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// 与宿主 PR #628 writeMediaServerLibraryBridgeError 的 ErrMediaServerPrimaryImageTooLarge 分支完全一致：
		// HTTP 413 + code 缺省 + Message 为上传超限提示。
		if int64(len(body)) > limit {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"success":false,"message":"封面图片超过大小上限（本地或媒体服务器拒绝）"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(pluginsdk.SetMediaServerLibraryPrimaryImageResponse{Success: true, Server: "s1", LibraryID: "lib1", SizeBytes: int64(len(body)), Message: "ok"})
	}))
	hc := pluginsdk.NewHostClient(sock, "test-token")
	resp, err := uploadPrimaryImageWithFallback(context.Background(), hc, "s1", "lib1", orig, "image/jpeg")
	if err != nil || resp == nil || !resp.Success {
		t.Fatalf("上游 413 降体积重传应成功: resp=%+v err=%v sizes=%v", resp, err, sizes)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) < 3 || len(sizes) > 5 || sizes[0] != len(orig) {
		t.Fatalf("应首传原图并在 2..4 次重试内收敛: %v", sizes)
	}
	for i := 1; i < len(sizes); i++ {
		if sizes[i] >= sizes[i-1] {
			t.Fatalf("每次重传字节必须严格递减: %v", sizes)
		}
	}
}

// TestUploadPrimaryImageOuter502UpstreamStatusNotRetried 验证 #627 修复后非 413 上游失败：
// 桥返回外层 HTTP 502、Message 带「媒体服务器返回 HTTP <status>」时，绝不能按 413 重传。
func TestUploadPrimaryImageOuter502UpstreamStatusNotRetried(t *testing.T) {
	orig := noisyJPEG(t, 800, 450)
	calls := 0
	sock := startPrimaryImageUDSMock(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"success":false,"message":"更新媒体库主封面失败（媒体服务器返回 HTTP 500）"}`))
	}))
	hc := pluginsdk.NewHostClient(sock, "tok")
	_, err := uploadPrimaryImageWithFallback(context.Background(), hc, "s1", "l1", orig, "image/jpeg")
	if err == nil || !pluginsdk.IsHostStatus(err, http.StatusBadGateway) {
		t.Fatalf("外层 502 应原样返回: %v", err)
	}
	if calls != 1 {
		t.Fatalf("外层 502 上游 500 不应触发 413 重传，实际请求次数=%d", calls)
	}
}

// TestShrinkJPEGForUploadLimitSpreadIncludesScaling 验证候选列表跨越纯降质量与等比缩尺寸。
func TestShrinkJPEGForUploadLimitSpreadIncludesScaling(t *testing.T) {
	raw := noisyJPEG(t, 1200, 675)
	out := shrinkJPEGForUploadLimit(raw, int64(len(raw))*2/3, 4)
	if len(out) < 2 {
		t.Fatalf("候选不足: %d", len(out))
	}
	firstCfg, err1 := jpegConfigOf(out[0])
	lastCfg, err2 := jpegConfigOf(out[len(out)-1])
	if err1 != nil || err2 != nil {
		t.Fatalf("解码候选尺寸失败: %v %v", err1, err2)
	}
	if lastCfg.Width >= firstCfg.Width {
		t.Fatalf("末档候选应已触发等比缩尺寸: first=%dx%d last=%dx%d", firstCfg.Width, firstCfg.Height, lastCfg.Width, lastCfg.Height)
	}
	for _, b := range out {
		if bytes.Equal(b, raw) || !strings.HasPrefix(string(b), string([]byte{0xff, 0xd8})) {
			t.Fatal("候选必须是不同于原图的有效 JPEG")
		}
	}
}

func jpegConfigOf(b []byte) (cfg struct{ Width, Height int }, err error) {
	c, e := jpeg.DecodeConfig(bytes.NewReader(b))
	return struct{ Width, Height int }{c.Width, c.Height}, e
}
