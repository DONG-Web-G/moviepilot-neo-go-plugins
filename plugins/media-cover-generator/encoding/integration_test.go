package encoding

import (
	"bytes"
	"context"
	"image/color"
	"image/gif"
	"os"
	"strings"
	"testing"
	"time"
)

// realFFmpegForTest returns a real ffmpeg binary plus its encoder/filter lists.
// It checks FFMPEG_TEST_BIN first, then the normal detection rules, and skips
// the calling test when no binary is available. Nothing here fails merely
// because ffmpeg is absent.
func realFFmpegForTest(t *testing.T) (string, map[string]bool, map[string]bool) {
	t.Helper()
	candidate := strings.TrimSpace(os.Getenv("FFMPEG_TEST_BIN"))
	if candidate == "" {
		candidate = DetectFFmpeg()
	}
	if candidate == "" {
		t.Skip("未找到可用的 ffmpeg（可设置 FFMPEG_TEST_BIN 或 MP_PLUGIN_BIN_FFMPEG）")
	}
	exe, err := resolveFFmpeg(candidate)
	if err != nil {
		t.Skipf("ffmpeg 不可用: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	encoders, err := probeNames(ctx, exe, "-encoders")
	if err != nil {
		t.Skipf("无法探测 ffmpeg 编码器: %v", err)
	}
	filters, err := probeNames(ctx, exe, "-filters")
	if err != nil {
		filters = map[string]bool{}
	}
	return exe, encoders, filters
}

// TestRealFFmpegGIFIntegration runs the full producer -> BMP -> ffmpeg ->
// validate -> GIF coalescing path. It exercises the 24 frames / 2 seconds
// two-color case from the upstream test: after coalescing there must be two
// frames whose delays sum to 200 centiseconds (2 seconds).
func TestRealFFmpegGIFIntegration(t *testing.T) {
	exe, encoders, filters := realFFmpegForTest(t)
	if !encoders["gif"] {
		t.Skip("ffmpeg 缺少 gif 编码器")
	}
	if !filters["palettegen"] || !filters["paletteuse"] {
		t.Skip("ffmpeg 缺少 palettegen/paletteuse 滤镜")
	}
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)

	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	colors := make([]color.RGBA, 24)
	for i := range colors {
		if i < 12 {
			colors[i] = red
		} else {
			colors[i] = blue
		}
	}
	opts := Options{
		Width: 400, Height: 225, Format: "gif", GIFColors: 192, Seconds: 2, FrameCount: 24,
		FFmpegPath: exe, TempDir: tempRoot, Timeout: 2 * time.Minute, MaxBytes: 20 << 20,
	}
	data, err := EncodeAnimated(context.Background(), opts, produceFrames(400, 225, colors))
	if err != nil {
		t.Fatalf("EncodeAnimated: %v", err)
	}
	decoded, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode GIF result: %v", err)
	}
	t.Logf("GIF result: %d frames, delays=%v, loop=%d, bytes=%d", len(decoded.Image), decoded.Delay, decoded.LoopCount, len(data))
	if len(decoded.Image) != 2 {
		t.Fatalf("coalesced frames = %d, want 2", len(decoded.Image))
	}
	// ffmpeg's GIF muxer distributes 24 frames over 2 seconds as roughly
	// 100+100 centiseconds; older builds round to 100+101. The merge must
	// preserve whatever total the encoder produced (upstream only sums the
	// delays), so allow small encoder rounding while requiring ~2 seconds and
	// two half-second groups.
	total := decoded.Delay[0] + decoded.Delay[1]
	if total < 195 || total > 205 {
		t.Fatalf("total delay = %d centiseconds, want approximately 200 (2 seconds)", total)
	}
	if decoded.Delay[0] < 90 || decoded.Delay[1] < 90 {
		t.Fatalf("frame delays = %v, want two delays of about 100 centiseconds", decoded.Delay)
	}
	if decoded.LoopCount != 0 {
		t.Fatalf("loop count = %d, want 0 (infinite)", decoded.LoopCount)
	}
	if got := framePixel(t, decoded.Image[0], 200, 112); got.R < 245 || got.G > 10 || got.B > 10 {
		t.Fatalf("first frame pixel = %+v, want red", got)
	}
	if got := framePixel(t, decoded.Image[1], 200, 112); got.B < 245 || got.R > 10 || got.G > 10 {
		t.Fatalf("second frame pixel = %+v, want blue", got)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

// TestRealFFmpegWebPAndAPNGIntegration runs when the local ffmpeg has
// libwebp_anim/apng encoders; otherwise each subtest is skipped.
func TestRealFFmpegWebPAndAPNGIntegration(t *testing.T) {
	exe, encoders, _ := realFFmpegForTest(t)
	cases := []struct {
		format  string
		encoder string
	}{
		{"webp", "libwebp_anim"},
		{"apng", "apng"},
	}
	for _, tc := range cases {
		t.Run(tc.format, func(t *testing.T) {
			if !encoders[tc.encoder] {
				t.Skipf("ffmpeg 缺少 %s 编码器", tc.encoder)
			}
			allowDisk(t, 1<<40)
			tempRoot := t.TempDir()
			sentinel := writeSentinel(t, tempRoot)
			colors := make([]color.RGBA, 8)
			for i := range colors {
				colors[i] = color.RGBA{
					R: uint8(30 * i),
					G: uint8(255 - 20*i),
					B: uint8(90 + 10*i),
					A: 0xff,
				}
			}
			opts := Options{
				Width: 320, Height: 180, Format: tc.format, Seconds: 2, FrameCount: 8,
				FFmpegPath: exe, TempDir: tempRoot, Timeout: 2 * time.Minute, MaxBytes: 20 << 20,
			}
			data, err := EncodeAnimated(context.Background(), opts, produceFrames(320, 180, colors))
			if err != nil {
				t.Fatalf("EncodeAnimated(%s): %v", tc.format, err)
			}
			switch tc.format {
			case "webp":
				info, err := parseWebPForValidation(data)
				if err != nil {
					t.Fatalf("validate WebP result: %v", err)
				}
				if !info.hasANIM || len(info.anmfs) < 2 || info.width != 320 || info.height != 180 {
					t.Fatalf("unexpected WebP result structure: anim=%v anmf=%d dims=%dx%d", info.hasANIM, len(info.anmfs), info.width, info.height)
				}
			case "apng":
				if err := validateAPNGOutput(data, 320, 180, false, 8); err != nil {
					t.Fatalf("validate APNG result: %v", err)
				}
			}
			assertOnlySentinel(t, tempRoot, sentinel)
			assertGateFree(t)
		})
	}
}
