package main

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPreviewManagerLifecycle(t *testing.T) {
	m := newPreviewManager()
	block := make(chan struct{})
	id, err := m.start(func(ctx context.Context) (*previewResult, error) {
		<-block
		return &previewResult{Width: 10, Height: 20, Mime: "image/jpeg", Data: []byte("jpeg-data")}, nil
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	complete, _, _, _, err := m.status(id)
	if err != nil || complete {
		t.Fatalf("status while running: complete=%v err=%v", complete, err)
	}
	if _, err := m.start(func(context.Context) (*previewResult, error) { return nil, nil }); err == nil || !strings.Contains(err.Error(), "已有预览正在生成") {
		t.Fatalf("busy error not returned: %v", err)
	}
	if _, _, err := m.image(id); err == nil {
		t.Fatalf("image while running should fail")
	}
	close(block)
	if err := m.waitContext(context.Background(), id); err != nil {
		t.Fatalf("wait: %v", err)
	}
	complete, w, h, mimeType, err := m.status(id)
	if err != nil || !complete || w != 10 || h != 20 || mimeType != "image/jpeg" {
		t.Fatalf("status after completion: complete=%v w=%d h=%d mime=%s err=%v", complete, w, h, mimeType, err)
	}
	data, mimeType, err := m.image(id)
	if err != nil || string(data) != "jpeg-data" || mimeType != "image/jpeg" {
		t.Fatalf("image: %q %s %v", data, mimeType, err)
	}
}

func TestPreviewManagerFailureAndExpiry(t *testing.T) {
	m := newPreviewManager()
	id, err := m.start(func(context.Context) (*previewResult, error) { return nil, errors.New("render boom") })
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := m.waitContext(context.Background(), id); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if _, _, _, _, err := m.status(id); err == nil || !strings.Contains(err.Error(), "render boom") {
		t.Fatalf("failed preview status: %v", err)
	}
	if _, err := m.start(func(context.Context) (*previewResult, error) { return nil, errors.New("second") }); err != nil {
		t.Fatalf("second start should be allowed after failure: %v", err)
	}
	m.cancelAll()
	if _, _, _, _, err := m.status("missing"); err == nil || !strings.Contains(err.Error(), "预览已过期") {
		t.Fatalf("missing preview should expire: %v", err)
	}
}

func TestProxyPreviewStaticAsync(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()
	p := initTestPlugin(t, host, map[string]any{})
	cfg := map[string]any{
		"cover_style_base": "single", "resolution": "custom", "custom_width": 320, "custom_height": 180,
		"title_config": "测试=测试|TEST", "zh_font_size": 60, "en_font_size": 28, "background_grain": 0,
	}
	rec, env := callProxy(t, p, http.MethodPost, "/preview", map[string]any{"config": cfg, "async": true})
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("preview start: %d %s", rec.Code, rec.Body.String())
	}
	id, _ := env.Data["preview_id"].(string)
	if id == "" || env.Data["status"] != "rendering" {
		t.Fatalf("preview start data: %#v", env.Data)
	}
	deadline := time.Now().Add(20 * time.Second)
	var statusData map[string]any
	for {
		rec, env = callProxy(t, p, http.MethodGet, "/preview_status?id="+id, nil)
		if rec.Code != http.StatusOK || !env.Success {
			t.Fatalf("preview status: %d %s", rec.Code, rec.Body.String())
		}
		statusData = env.Data
		if statusData["status"] == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("preview timeout: %#v", statusData)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if statusData["mime"] != "image/jpeg" || int(statusData["width"].(float64)) != 320 || int(statusData["height"].(float64)) != 180 {
		t.Fatalf("preview complete metadata: %#v", statusData)
	}
	rec, _ = callProxy(t, p, http.MethodGet, "/preview_image?id="+id, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("preview image: %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	img, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("preview not jpeg: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 320 || b.Dy() != 180 {
		t.Fatalf("preview dimensions %dx%d", b.Dx(), b.Dy())
	}
	// 过期/不存在 id
	rec, env = callProxy(t, p, http.MethodGet, "/preview_status?id=deadbeef", nil)
	if rec.Code != http.StatusBadRequest || env.Success {
		t.Fatalf("unknown preview status: %d %s", rec.Code, rec.Body.String())
	}
}
