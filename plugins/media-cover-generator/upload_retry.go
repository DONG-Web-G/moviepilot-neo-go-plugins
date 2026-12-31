package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"net/http"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// maxWidthRetryLadder 返回原图拉取响应体超限（ErrResponseTooLarge）时的 max_width 回退序列（严格递减）。
// 首次请求 MaxWidth=0 表示不缩放原图；正数 max_width 是让宿主/媒体服按宽度等比缩小（quality=90），
// 相对 MaxWidth=0 是“引入缩放上限”而非放大。若首档较宽（如 2 倍画布宽）仍超上限，后续档位继续降宽。
func maxWidthRetryLadder(renderWidth int) []int {
	if renderWidth <= 0 {
		renderWidth = 1920
	}
	preferred := []int{
		clampInt(renderWidth*2, 1920, 4096),
		clampInt(renderWidth, 1280, 1920),
		960,
	}
	out := make([]int, 0, len(preferred))
	for _, w := range preferred {
		if w <= 0 || (len(out) > 0 && w >= out[len(out)-1]) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// uploadPrimaryImageWithFallback 上传媒体库主封面，并只对「请求体过大（HTTP 413）」做降体积重试：
//   - 宿主 #627（PR #628）修复后，上传路由对本地请求体超过 20 MiB（MaxMediaServerLibraryPrimaryImageBytes）
//     与上游 Emby/Jellyfin 返回的 HTTP 413 统一返回桥 HTTP 413（APIResponse.Code 为空，文案为
//     「封面图片超过大小上限（本地或媒体服务器拒绝）」），必须用 pluginsdk.IsHostStatus(err, http.StatusRequestEntityTooLarge)
//     精确识别；上游其他非 2xx（如 500/502）桥返回外层 502 并在 Message 附「媒体服务器返回 HTTP <status>」，绝不当作 413 重试；
//   - 反向地，上传的 IsResponseTooLarge 表示“响应体”超过客户端单次读取上限，与请求体大小无关，绝不据此重试；
//   - 仅静态 JPEG 可在不改变格式/动画语义的前提下用标准库降质量/等比缩放重编码；
//     动态格式编码阶段已由 EncodeAnimated 强制 <= 20 MiB，超出时不做有损重编码，直接返回原错误。
func uploadPrimaryImageWithFallback(ctx context.Context, api hostAPI, serverID, libraryID string, data []byte, contentType string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error) {
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	maxBytes := pluginsdk.MaxMediaServerLibraryPrimaryImageBytes
	isJPEG := strings.EqualFold(strings.TrimSpace(contentType), "image/jpeg")

	var shrinkQueue [][]byte
	var shrinkTried bool
	planShrink := func() {
		if shrinkTried {
			return
		}
		shrinkTried = true
		if isJPEG {
			shrinkQueue = shrinkJPEGForUploadLimit(data, maxBytes, 4)
		}
	}

	uploadData := data
	// 超过宿主已知 20 MiB 硬上限时直接先用压缩候选首档，避免先发送必败的大请求体。
	if isJPEG && int64(len(data)) > maxBytes {
		planShrink()
		if len(shrinkQueue) > 0 {
			uploadData = shrinkQueue[0]
			shrinkQueue = shrinkQueue[1:]
		}
	}

	resp, err := api.SetMediaServerLibraryPrimaryImage(ctx, serverID, libraryID, uploadData, contentType)
	attempts := 1
	for err != nil && pluginsdk.IsHostStatus(err, http.StatusRequestEntityTooLarge) {
		if ctx != nil && ctx.Err() != nil {
			return nil, err
		}
		planShrink()
		if len(shrinkQueue) == 0 || attempts >= 5 {
			return nil, err
		}
		nextData := shrinkQueue[0]
		shrinkQueue = shrinkQueue[1:]
		pluginsdk.LogWarn(logTag+"主封面上传收到 413（本地或媒体服务器超限），降质量/等比缩放后重试", map[string]any{
			"server": serverID, "library_id": libraryID,
			"original_bytes": len(uploadData), "retry_bytes": len(nextData), "attempt": attempts + 1,
		})
		uploadData = nextData
		resp, err = api.SetMediaServerLibraryPrimaryImage(ctx, serverID, libraryID, uploadData, contentType)
		attempts++
	}
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// shrinkJPEGForUploadLimit 解码静态 JPEG，生成不超过 limitBytes 且严格递减的候选列表。
// 由于 #627 修复后上游媒体服务器或前置反向代理的 413 上限可能远小于 20 MiB（且上游接收 base64，
// 体积约为原始字节的 4/3），候选不能只做前几个同尺寸降质量档：先从完整「降质量→等比缩尺寸」梯度
// 生成有序候选池，再在候选数超过 maxCount 时均匀抽样，保证首档温和、末档具备足够的缩放幅度，
// 同时所有候选均不超过 limitBytes 且字节数严格递减（单次重试队列长度不超过 maxCount 即可被完整尝试）。
func shrinkJPEGForUploadLimit(data []byte, limitBytes int64, maxCount int) [][]byte {
	if limitBytes <= 0 || maxCount <= 0 {
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil || img == nil {
		return nil
	}
	type plan struct {
		scale   float64
		quality int
	}
	plans := []plan{
		{1, 86}, {1, 78}, {1, 70},
		{0.85, 84}, {0.75, 80}, {0.65, 76},
		{0.5, 74}, {0.4, 70},
	}
	pool := make([][]byte, 0, len(plans))
	lastLen := len(data)
	b := img.Bounds()
	baseW, baseH := b.Dx(), b.Dy()
	for _, p := range plans {
		candidateImg := img
		if p.scale < 1 {
			w := int(math.Round(float64(baseW) * p.scale))
			h := int(math.Round(float64(baseH) * p.scale))
			if w < 1 || h < 1 {
				continue
			}
			candidateImg = scaleImageBilinear(img, w, h)
		}
		enc, err := encodeJPEG(candidateImg, p.quality)
		if err != nil || len(enc) == 0 {
			continue
		}
		if int64(len(enc)) > limitBytes || len(enc) >= lastLen {
			continue
		}
		pool = append(pool, enc)
		lastLen = len(enc)
	}
	if len(pool) <= maxCount {
		return pool
	}
	if maxCount == 1 {
		// 只有一档重试预算时无法同时保留首档与末档：直接选最强缩档（末档），
		// 避免按 maxCount-1==0 做除法产生非有限索引（越界 panic）。
		return [][]byte{pool[len(pool)-1]}
	}
	// 均匀抽样：始终保留首档（index 0）与末档（最强缩放 index len(pool)-1）。
	out := make([][]byte, 0, maxCount)
	prevPicked := len(data)
	for i := 0; i < maxCount; i++ {
		idx := int(math.Round(float64(i) * float64(len(pool)-1) / float64(maxCount-1)))
		if i == maxCount-1 {
			// 末档若与前一次抽样撞车，则向前寻找未选过的更小候选。
			for idx > 0 && len(pool[idx]) >= prevPicked {
				idx--
			}
		}
		if len(pool[idx]) >= prevPicked {
			continue
		}
		out = append(out, pool[idx])
		prevPicked = len(pool[idx])
	}
	return out
}

// scaleImageBilinear 用标准库双线性插值等比缩放到指定宽高（不改变宽高比，由调用方按比例计算目标宽高）。
func scaleImageBilinear(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return dst
	}
	sxScale := float64(sw) / float64(w)
	syScale := float64(sh) / float64(h)
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*syScale - 0.5
		y0 := int(math.Floor(fy))
		dy := fy - float64(y0)
		if y0 < 0 {
			y0, dy = 0, 0
		}
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*sxScale - 0.5
			x0 := int(math.Floor(fx))
			dx := fx - float64(x0)
			if x0 < 0 {
				x0, dx = 0, 0
			}
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			r00, g00, b00, a00 := src.At(b.Min.X+x0, b.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(b.Min.X+x1, b.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(b.Min.X+x0, b.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(b.Min.X+x1, b.Min.Y+y1).RGBA()
			interp := func(v00, v10, v01, v11 uint32) uint8 {
				top := float64(v00)*(1-dx) + float64(v10)*dx
				bot := float64(v01)*(1-dx) + float64(v11)*dx
				val := (top*(1-dy) + bot*dy) / 257.0
				if val < 0 {
					return 0
				}
				if val > 255 {
					return 255
				}
				return uint8(math.Round(val))
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i+0] = interp(r00, r10, r01, r11)
			dst.Pix[i+1] = interp(g00, g10, g01, g11)
			dst.Pix[i+2] = interp(b00, b10, b01, b11)
			dst.Pix[i+3] = interp(a00, a10, a01, a11)
		}
	}
	return dst
}
