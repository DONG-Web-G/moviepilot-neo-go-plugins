package encoding

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEncodeAnimatedGIFWithFakeFFmpeg(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)

	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	fixture := buildGIFFixture(t, 320, 180, []gifTestFrame{
		{red, 10, gif.DisposalNone},
		{red, 10, gif.DisposalNone},
		{blue, 10, gif.DisposalNone},
		{blue, 10, gif.DisposalNone},
	})
	outPath := filepath.Join(t.TempDir(), "fixture.gif")
	if err := os.WriteFile(outPath, fixture, 0o644); err != nil {
		t.Fatalf("write fake output fixture: %v", err)
	}
	t.Setenv("MGC_FAKE_OUTPUT", outPath)
	recordPath := filepath.Join(t.TempDir(), "args.log")
	t.Setenv("MGC_FAKE_RECORD", recordPath)

	opts := Options{
		Width: 320, Height: 180, Format: "gif", GIFColors: 192, Seconds: 2, FrameCount: 4,
		FFmpegPath: fake, TempDir: tempRoot, Timeout: 30 * time.Second, MaxBytes: 20 << 20,
	}
	data, err := EncodeAnimated(context.Background(), opts, produceFrames(320, 180, []color.RGBA{red, red, blue, blue}))
	if err != nil {
		t.Fatalf("EncodeAnimated: %v", err)
	}

	decoded, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if len(decoded.Image) != 2 {
		t.Fatalf("result frames = %d, want 2 after identical-frame merge", len(decoded.Image))
	}
	if decoded.Delay[0] != 20 || decoded.Delay[1] != 20 {
		t.Fatalf("result delays = %v, want [20 20]", decoded.Delay)
	}
	if decoded.LoopCount != 0 {
		t.Fatalf("result loop count = %d, want 0", decoded.LoopCount)
	}
	if got := framePixel(t, decoded.Image[0], 160, 90); got.R != 255 || got.G != 0 || got.B != 0 {
		t.Fatalf("first merged frame = %+v, want red", got)
	}
	if got := framePixel(t, decoded.Image[1], 160, 90); got.B != 255 || got.R != 0 || got.G != 0 {
		t.Fatalf("second merged frame = %+v, want blue", got)
	}

	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)

	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("read ffmpeg argument log: %v", err)
	}
	text := string(record)
	fsArg := strconv.FormatInt(MaxUploadBytes+(1<<20), 10)
	for _, want := range []string{
		"-framerate 4/2",
		"-vf palettegen=max_colors=192",
		"palette.png",
		"paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle",
		"-loop 0",
		"-f gif",
		"-threads 2",
		"-fs " + fsArg,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("ffmpeg args missing %q; recorded:\n%s", want, text)
		}
	}
}

// A stripped ffmpeg build may have only the gif encoder (no PNG encoder), so
// the palette pass must fall back to a GIF palette image instead of failing.
func TestEncodeAnimatedGIFPaletteFallbackWithoutPNG(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	t.Setenv("MGC_FAKE_ENCODERS", "gif") // gif only: no png, no webp, no apng
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	fixture := buildGIFFixture(t, 64, 36, []gifTestFrame{
		{red, 10, gif.DisposalNone}, {blue, 10, gif.DisposalNone},
	})
	outPath := filepath.Join(t.TempDir(), "fixture.gif")
	if err := os.WriteFile(outPath, fixture, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	t.Setenv("MGC_FAKE_OUTPUT", outPath)
	recordPath := filepath.Join(t.TempDir(), "args.log")
	t.Setenv("MGC_FAKE_RECORD", recordPath)

	opts := Options{
		Width: 64, Height: 36, Format: "gif", GIFColors: 256, Seconds: 2, FrameCount: 2,
		FFmpegPath: fake, TempDir: tempRoot,
	}
	data, err := EncodeAnimated(context.Background(), opts, produceFrames(64, 36, []color.RGBA{red, blue}))
	if err != nil {
		t.Fatalf("EncodeAnimated without a PNG encoder: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("empty GIF result")
	}
	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	text := string(record)
	if !strings.Contains(text, "palette.gif") {
		t.Fatalf("palette fallback did not use palette.gif:\n%s", text)
	}
	if strings.Contains(text, "palette.png") {
		t.Fatalf("palette.png must not be used without a PNG encoder:\n%s", text)
	}
	if !strings.Contains(text, "palettegen=max_colors=256") {
		t.Fatalf("256 colors not passed to palettegen:\n%s", text)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedProduceErrorCleansTemp(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	boom := errors.New("render failed")
	opts := Options{Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2, FFmpegPath: fake, TempDir: tempRoot}

	_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
		if err := emit(0, solidFrame(32, 18, color.RGBA{R: 1, G: 2, B: 3, A: 0xff})); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("produce error = %v, want %v", err, boom)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedEncoderFailures(t *testing.T) {
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	for _, format := range []string{"gif", "webp"} {
		t.Run(format, func(t *testing.T) {
			fake := fakeFFmpeg(t)
			allowDisk(t, 1<<40)
			tempRoot := t.TempDir()
			sentinel := writeSentinel(t, tempRoot)
			t.Setenv("MGC_FAKE_MODE", "fail")
			opts := Options{
				Width: 32, Height: 18, Format: format, Seconds: 2, FrameCount: 2,
				FFmpegPath: fake, TempDir: tempRoot,
			}
			_, err := EncodeAnimated(context.Background(), opts, produceFrames(32, 18, []color.RGBA{red, blue}))
			if err == nil || !strings.Contains(err.Error(), "FFmpeg 编码失败，原有成品未改动") {
				t.Fatalf("encoder failure error = %v", err)
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Fatalf("encoder failure misclassified as context error: %v", err)
			}
			assertOnlySentinel(t, tempRoot, sentinel)
			assertGateFree(t)
		})
	}
}

func TestEncodeAnimatedOutputValidationFailures(t *testing.T) {
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}

	t.Run("missing result", func(t *testing.T) {
		fake := fakeFFmpeg(t)
		allowDisk(t, 1<<40)
		tempRoot := t.TempDir()
		sentinel := writeSentinel(t, tempRoot)
		t.Setenv("MGC_FAKE_MODE", "silent")
		opts := Options{Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2, FFmpegPath: fake, TempDir: tempRoot}
		_, err := EncodeAnimated(context.Background(), opts, produceFrames(32, 18, []color.RGBA{red, blue}))
		if err == nil || !strings.Contains(err.Error(), "未生成编码结果") {
			t.Fatalf("missing result error = %v", err)
		}
		assertOnlySentinel(t, tempRoot, sentinel)
		assertGateFree(t)
	})

	t.Run("wrong format output", func(t *testing.T) {
		fake := fakeFFmpeg(t)
		allowDisk(t, 1<<40)
		tempRoot := t.TempDir()
		sentinel := writeSentinel(t, tempRoot)
		outPath := filepath.Join(t.TempDir(), "not-a-gif.bin")
		if err := os.WriteFile(outPath, []byte("definitely not a gif"), 0o644); err != nil {
			t.Fatalf("write bad output: %v", err)
		}
		t.Setenv("MGC_FAKE_OUTPUT", outPath)
		opts := Options{Width: 32, Height: 18, Format: "gif", Seconds: 2, FrameCount: 2, FFmpegPath: fake, TempDir: tempRoot}
		_, err := EncodeAnimated(context.Background(), opts, produceFrames(32, 18, []color.RGBA{red, blue}))
		if err == nil || !strings.Contains(err.Error(), "GIF") {
			t.Fatalf("wrong-format output error = %v", err)
		}
		assertOnlySentinel(t, tempRoot, sentinel)
		assertGateFree(t)
	})

	t.Run("over output limit", func(t *testing.T) {
		fake := fakeFFmpeg(t)
		allowDisk(t, 1<<40)
		tempRoot := t.TempDir()
		sentinel := writeSentinel(t, tempRoot)
		fixture := buildGIFFixture(t, 320, 180, []gifTestFrame{
			{red, 10, gif.DisposalNone}, {red, 10, gif.DisposalNone},
			{blue, 10, gif.DisposalNone}, {blue, 10, gif.DisposalNone},
		})
		outPath := filepath.Join(t.TempDir(), "fixture.gif")
		if err := os.WriteFile(outPath, fixture, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		t.Setenv("MGC_FAKE_OUTPUT", outPath)
		opts := Options{
			Width: 320, Height: 180, Format: "gif", Seconds: 2, FrameCount: 4,
			FFmpegPath: fake, TempDir: tempRoot, MaxBytes: 10,
		}
		_, err := EncodeAnimated(context.Background(), opts, produceFrames(320, 180, []color.RGBA{red, red, blue, blue}))
		if err == nil || !strings.Contains(err.Error(), "动图超过宿主 20 MiB 上传上限") {
			t.Fatalf("oversize output error = %v", err)
		}
		assertOnlySentinel(t, tempRoot, sentinel)
		assertGateFree(t)
	})
}

func TestEncodeAnimatedTimeout(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	t.Setenv("MGC_FAKE_MODE", "sleep")
	opts := Options{
		Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2,
		FFmpegPath: fake, TempDir: tempRoot, Timeout: 250 * time.Millisecond,
	}
	start := time.Now()
	_, err := EncodeAnimated(context.Background(), opts, produceFrames(32, 18, []color.RGBA{
		{R: 1, G: 2, B: 3, A: 0xff}, {R: 4, G: 5, B: 6, A: 0xff},
	}))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("sleeping encoder should time out")
	}
	if !strings.Contains(err.Error(), "动态编码超时") {
		t.Fatalf("timeout error = %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error should unwrap to context.DeadlineExceeded: %v", err)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("timeout took %s; ffmpeg was not stopped promptly", elapsed)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedCanceledByParent(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	t.Setenv("MGC_FAKE_MODE", "sleep")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(350 * time.Millisecond)
		cancel()
	}()
	opts := Options{
		Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2,
		FFmpegPath: fake, TempDir: tempRoot, Timeout: 30 * time.Second,
	}
	_, err := EncodeAnimated(ctx, opts, produceFrames(32, 18, []color.RGBA{
		{R: 1, G: 2, B: 3, A: 0xff}, {R: 4, G: 5, B: 6, A: 0xff},
	}))
	if err == nil {
		t.Fatalf("cancelled encode should fail")
	}
	if !strings.Contains(err.Error(), "已取消") {
		t.Fatalf("cancel error = %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error should unwrap to context.Canceled: %v", err)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedParentDeadline(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 1<<40)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	t.Setenv("MGC_FAKE_MODE", "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	opts := Options{
		Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2,
		FFmpegPath: fake, TempDir: tempRoot, Timeout: 30 * time.Second,
	}
	_, err := EncodeAnimated(ctx, opts, produceFrames(32, 18, []color.RGBA{
		{R: 1, G: 2, B: 3, A: 0xff}, {R: 4, G: 5, B: 6, A: 0xff},
	}))
	if err == nil || !strings.Contains(err.Error(), "动态编码超时") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("parent deadline error = %v", err)
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedDiskSpacePrecheck(t *testing.T) {
	fake := fakeFFmpeg(t)
	allowDisk(t, 0)
	tempRoot := t.TempDir()
	sentinel := writeSentinel(t, tempRoot)
	opts := Options{
		Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2,
		FFmpegPath: fake, TempDir: tempRoot,
	}
	called := false
	_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
		called = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "剩余空间不足") {
		t.Fatalf("disk space error = %v", err)
	}
	if called {
		t.Fatalf("produce must not run when free space is insufficient")
	}
	assertOnlySentinel(t, tempRoot, sentinel)
	assertGateFree(t)
}

func TestEncodeAnimatedUnsupportedEncoder(t *testing.T) {
	cases := []struct {
		name     string
		format   string
		encoders string
		filters  string
		want     string
	}{
		{"webp without libwebp_anim", "webp", "gif", "", "libwebp_anim"},
		{"apng without apng encoder", "apng", "gif", "", "apng"},
		{"gif without paletteuse", "gif", "gif", "palettegen", "palettegen/paletteuse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeFFmpeg(t)
			allowDisk(t, 1<<40)
			t.Setenv("MGC_FAKE_ENCODERS", tc.encoders)
			if tc.filters != "" {
				t.Setenv("MGC_FAKE_FILTERS", tc.filters)
			}
			called := false
			opts := Options{
				Width: 32, Height: 18, Format: tc.format, Seconds: 2, FrameCount: 2,
				FFmpegPath: fake, TempDir: t.TempDir(),
			}
			_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
				called = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unsupported encoder error = %v, want mention of %q", err, tc.want)
			}
			if called {
				t.Fatalf("produce must not run when the encoder is unsupported")
			}
			assertGateFree(t)
		})
	}
}

func TestDiskFreeBytes(t *testing.T) {
	free, err := freeDiskBytes(t.TempDir())
	if err != nil {
		t.Skipf("free disk query unavailable: %v", err)
	}
	if free <= 0 {
		t.Fatalf("freeDiskBytes returned %d; expected a positive value", free)
	}
}
