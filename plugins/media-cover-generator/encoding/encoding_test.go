package encoding

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain doubles as a tiny fake ffmpeg when this test binary is invoked with
// MGC_FAKE_FFMPEG=1. EncodeAnimated resolves Options.FFmpegPath, so setting it
// to os.Executable() lets the tests exercise probing, command construction,
// timeouts, failures and cleanup without depending on a real ffmpeg build.
func TestMain(m *testing.M) {
	if os.Getenv("MGC_FAKE_FFMPEG") == "1" {
		os.Exit(fakeFFmpegMain())
	}
	os.Exit(m.Run())
}

func fakeFFmpegMain() int {
	args := os.Args[1:]
	hasArg := func(flag string) bool {
		for _, a := range args {
			if a == flag {
				return true
			}
		}
		return false
	}
	if recPath := os.Getenv("MGC_FAKE_RECORD"); recPath != "" {
		if f, err := os.OpenFile(recPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = fmt.Fprintf(f, "ARGS %s\n", strings.Join(args, " "))
			_ = f.Close()
		}
	}
	namesFromEnv := func(key string, defaults []string) []string {
		raw, ok := os.LookupEnv(key)
		if !ok || strings.TrimSpace(raw) == "" {
			return defaults
		}
		fields := strings.Fields(raw)
		if len(fields) == 1 && fields[0] == "none" {
			return nil
		}
		return fields
	}
	if hasArg("-encoders") {
		fmt.Println("Encoders:")
		fmt.Println(" V..... = Video")
		fmt.Println(" ------")
		for _, name := range namesFromEnv("MGC_FAKE_ENCODERS", []string{"gif", "libwebp_anim", "apng", "png"}) {
			fmt.Printf(" V..... %s                  fake encoder\n", name)
		}
		return 0
	}
	if hasArg("-filters") {
		fmt.Println("Filters:")
		fmt.Println("  T.. = Timeline support")
		for _, name := range namesFromEnv("MGC_FAKE_FILTERS", []string{"palettegen", "paletteuse"}) {
			fmt.Printf(" ... %s        V->V       fake filter\n", name)
		}
		return 0
	}
	switch os.Getenv("MGC_FAKE_MODE") {
	case "fail":
		fmt.Fprintln(os.Stderr, "fake ffmpeg failure")
		return 1
	case "sleep":
		time.Sleep(30 * time.Second)
		return 0
	case "silent":
		return 0
	}
	if output := os.Getenv("MGC_FAKE_OUTPUT"); output != "" {
		data, err := os.ReadFile(output)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(args) == 0 {
			return 1
		}
		if err := os.WriteFile(args[len(args)-1], data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

// fakeFFmpeg returns a usable "ffmpeg" path (the test binary) and enables the
// fake mode for child processes.
func fakeFFmpeg(t *testing.T) string {
	t.Helper()
	t.Setenv("MGC_FAKE_FFMPEG", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

// allowDisk overrides the preflight free-space query so tests are independent
// of the machine's free disk space.
func allowDisk(t *testing.T, free int64) {
	t.Helper()
	old := diskFreeBytes
	diskFreeBytes = func(string) (int64, error) { return free, nil }
	t.Cleanup(func() { diskFreeBytes = old })
}

func assertGateFree(t *testing.T) {
	t.Helper()
	if !encodeGate.TryLock() {
		t.Fatalf("encoding gate is still held")
	}
	encodeGate.Unlock()
}

func solidFrame(width, height int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

func produceFrames(width, height int, colors []color.RGBA) func(emit func(int, image.Image) error) error {
	return func(emit func(int, image.Image) error) error {
		for i, c := range colors {
			if err := emit(i, solidFrame(width, height, c)); err != nil {
				return err
			}
		}
		return nil
	}
}

func tempEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func assertOnlySentinel(t *testing.T, dir, sentinel string) {
	t.Helper()
	got := tempEntries(t, dir)
	if len(got) != 1 || got[0] != sentinel {
		t.Fatalf("temp dir contents = %v, want only the sentinel %q", got, sentinel)
	}
	for _, name := range got {
		if strings.HasPrefix(name, "encode-") {
			t.Fatalf("encode temp directory leaked: %s", name)
		}
	}
}

func writeSentinel(t *testing.T, dir string) string {
	t.Helper()
	name := "user-file.txt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("keep"), 0o644); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	return name
}

func TestOptionsValidation(t *testing.T) {
	fake := fakeFFmpeg(t)
	base := Options{
		Width: 320, Height: 180, Format: "gif", GIFColors: 192, Seconds: 2, FrameCount: 4,
		FFmpegPath: fake, TempDir: t.TempDir(), Timeout: 30 * time.Second, MaxBytes: 20 << 20,
	}
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"empty format", func(o *Options) { o.Format = "" }},
		{"unsupported format", func(o *Options) { o.Format = "png" }},
		{"format case", func(o *Options) { o.Format = "GIF" }},
		{"frame count 1", func(o *Options) { o.FrameCount = 1 }},
		{"frame count 0", func(o *Options) { o.FrameCount = 0 }},
		{"frame count 501", func(o *Options) { o.FrameCount = 501 }},
		{"seconds 1", func(o *Options) { o.Seconds = 1 }},
		{"seconds 0", func(o *Options) { o.Seconds = 0 }},
		{"seconds 61", func(o *Options) { o.Seconds = 61 }},
		{"width 0", func(o *Options) { o.Width = 0 }},
		{"width 1921", func(o *Options) { o.Width = 1921 }},
		{"height 0", func(o *Options) { o.Height = 0 }},
		{"height 1081", func(o *Options) { o.Height = 1081 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := base
			tc.mutate(&opts)
			called := false
			_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
				called = true
				return nil
			})
			if err == nil {
				t.Fatalf("EncodeAnimated should reject invalid options")
			}
			if called {
				t.Fatalf("produce must not run when options are invalid")
			}
			assertGateFree(t)
		})
	}

	// A nil produce callback is rejected after option validation.
	if _, err := EncodeAnimated(context.Background(), base, nil); err == nil {
		t.Fatalf("nil produce callback should fail")
	}
	assertGateFree(t)
}

func TestEffectiveMaxBytesAndColors(t *testing.T) {
	for _, tc := range []struct {
		in, want int64
	}{
		{0, MaxUploadBytes},
		{-1, MaxUploadBytes},
		{123, 123},
		{MaxUploadBytes, MaxUploadBytes},
		{MaxUploadBytes + 1, MaxUploadBytes}, // host hard cap
	} {
		if got := effectiveMaxBytes(tc.in); got != tc.want {
			t.Fatalf("effectiveMaxBytes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct{ in, want int }{
		{0, 192},
		{192, 192},
		{256, 256},
		{128, 192},
		{1000, 192},
	} {
		if got := gifColorCount(tc.in); got != tc.want {
			t.Fatalf("gifColorCount(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestEncodeGateBusy(t *testing.T) {
	fake := fakeFFmpeg(t)
	opts := Options{Width: 32, Height: 18, Format: "gif", Seconds: 2, FrameCount: 2, FFmpegPath: fake, TempDir: t.TempDir()}
	encodeGate.Lock()
	called := false
	_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
		called = true
		return nil
	})
	encodeGate.Unlock()
	if err == nil || !strings.Contains(err.Error(), "已有封面正在编码，请等待完成后重试") {
		t.Fatalf("busy gate error = %v", err)
	}
	if called {
		t.Fatalf("produce must not run while the gate is busy")
	}
	assertGateFree(t)
}

// readBMPHeader parses the fields we assert on. It intentionally checks the
// exact 24-bit uncompressed layout upstream's BMP frames have.
type bmpInfo struct {
	width, height int
	bpp           int
	offset        int
	rowSize       int
	dataSize      int
}

func parseTestBMP(t *testing.T, raw []byte) bmpInfo {
	t.Helper()
	if len(raw) < 54 {
		t.Fatalf("BMP shorter than header: %d", len(raw))
	}
	if string(raw[0:2]) != "BM" {
		t.Fatalf("BMP signature = %q", raw[0:2])
	}
	info := bmpInfo{
		offset:   int(binary.LittleEndian.Uint32(raw[10:14])),
		width:    int(int32(binary.LittleEndian.Uint32(raw[18:22]))),
		height:   int(int32(binary.LittleEndian.Uint32(raw[22:26]))),
		bpp:      int(binary.LittleEndian.Uint16(raw[28:30])),
		dataSize: int(binary.LittleEndian.Uint32(raw[34:38])),
	}
	info.rowSize = (info.width*3 + 3) &^ 3
	if info.bpp != 24 {
		t.Fatalf("BMP bpp = %d, want 24", info.bpp)
	}
	if info.offset != 54 {
		t.Fatalf("BMP pixel offset = %d, want 54", info.offset)
	}
	if info.rowSize*info.height != info.dataSize {
		t.Fatalf("BMP data size = %d, want rowSize*height = %d", info.dataSize, info.rowSize*info.height)
	}
	if len(raw) != info.offset+info.dataSize {
		t.Fatalf("BMP file size = %d, want %d", len(raw), info.offset+info.dataSize)
	}
	return info
}

func TestWriteFramesBMP(t *testing.T) {
	dir := t.TempDir()
	opts := Options{Width: 3, Height: 2, Format: "gif", Seconds: 2, FrameCount: 3}
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	colors := []color.RGBA{red, red, blue}
	identical, err := writeFrames(dir, opts, context.Background(), produceFrames(opts.Width, opts.Height, colors))
	if err != nil {
		t.Fatalf("writeFrames: %v", err)
	}
	if identical {
		t.Fatalf("frames differ; identical must be false")
	}
	for i, c := range colors {
		raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%05d.bmp", i)))
		if err != nil {
			t.Fatalf("read frame %d: %v", i, err)
		}
		info := parseTestBMP(t, raw)
		if info.width != 3 || info.height != 2 {
			t.Fatalf("BMP %d size = %dx%d", i, info.width, info.height)
		}
		// Bottom-up rows: the first pixel row in the file is the bottom row;
		// pixels are BGR. Frame is solid, so both rows are equal.
		for row := 0; row < 2; row++ {
			base := info.offset + row*info.rowSize
			for x := 0; x < 3; x++ {
				p := raw[base+x*3 : base+x*3+3]
				if p[0] != c.B || p[1] != c.G || p[2] != c.R {
					t.Fatalf("frame %d row %d pixel %d BGR = %v, want %v", i, row, x, p, []byte{c.B, c.G, c.R})
				}
			}
			// Scanline padding must be zero (width 3 => 9 bytes + 3 pad).
			for pad := 9; pad < info.rowSize; pad++ {
				if raw[base+pad] != 0 {
					t.Fatalf("frame %d row %d padding byte %d = %d, want 0", i, row, pad, raw[base+pad])
				}
			}
		}
	}

	// Identical frames are detected so the validator can tolerate collapsed
	// animations (upstream's `identical` handling).
	dir2 := t.TempDir()
	opts2 := Options{Width: 2, Height: 2, Format: "webp", Seconds: 2, FrameCount: 4}
	identical, err = writeFrames(dir2, opts2, context.Background(), produceFrames(2, 2, []color.RGBA{red, red, red, red}))
	if err != nil {
		t.Fatalf("writeFrames identical: %v", err)
	}
	if !identical {
		t.Fatalf("all frames identical but identical=false")
	}
	if got := len(tempEntries(t, dir2)); got != 4 {
		t.Fatalf("frame files = %d, want 4", got)
	}
}

func TestWriteFramesStrictErrors(t *testing.T) {
	opts := Options{Width: 3, Height: 2, Format: "gif", Seconds: 2, FrameCount: 3}
	red := color.RGBA{R: 1, G: 2, B: 3, A: 0xff}

	t.Run("incomplete", func(t *testing.T) {
		_, err := writeFrames(t.TempDir(), opts, context.Background(), produceFrames(3, 2, []color.RGBA{red, red}))
		if err == nil || !strings.Contains(err.Error(), "不完整") {
			t.Fatalf("incomplete frames error = %v", err)
		}
	})
	t.Run("wrong size", func(t *testing.T) {
		_, err := writeFrames(t.TempDir(), opts, context.Background(), func(emit func(int, image.Image) error) error {
			return emit(0, solidFrame(2, 2, red))
		})
		if err == nil || !strings.Contains(err.Error(), "尺寸") {
			t.Fatalf("wrong frame size error = %v", err)
		}
	})
	t.Run("duplicate index", func(t *testing.T) {
		_, err := writeFrames(t.TempDir(), opts, context.Background(), func(emit func(int, image.Image) error) error {
			if err := emit(0, solidFrame(3, 2, red)); err != nil {
				return err
			}
			return emit(0, solidFrame(3, 2, red))
		})
		if err == nil || !strings.Contains(err.Error(), "重复") {
			t.Fatalf("duplicate index error = %v", err)
		}
	})
	t.Run("index out of range", func(t *testing.T) {
		_, err := writeFrames(t.TempDir(), opts, context.Background(), func(emit func(int, image.Image) error) error {
			return emit(3, solidFrame(3, 2, red))
		})
		if err == nil || !strings.Contains(err.Error(), "序号") {
			t.Fatalf("out-of-range index error = %v", err)
		}
	})
	t.Run("nil frame", func(t *testing.T) {
		_, err := writeFrames(t.TempDir(), opts, context.Background(), func(emit func(int, image.Image) error) error {
			return emit(0, nil)
		})
		if err == nil || !strings.Contains(err.Error(), "为空") {
			t.Fatalf("nil frame error = %v", err)
		}
	})
	t.Run("produce error propagates", func(t *testing.T) {
		boom := errors.New("render boom")
		_, err := writeFrames(t.TempDir(), opts, context.Background(), func(emit func(int, image.Image) error) error {
			if err := emit(0, solidFrame(3, 2, red)); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("produce error = %v, want %v", err, boom)
		}
	})
	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := writeFrames(t.TempDir(), opts, ctx, produceFrames(3, 2, []color.RGBA{red, red, red}))
		if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "已取消") {
			t.Fatalf("canceled writeFrames error = %v", err)
		}
	})
}

func TestFrameToRGBAlphaDropped(t *testing.T) {
	const width, height = 2, 1

	nrgba := image.NewNRGBA(image.Rect(0, 0, width, height))
	// Straight alpha 0 must still contribute its RGB values, matching Pillow's
	// convert("RGB") (alpha is dropped, not composited).
	nrgba.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 0})
	nrgba.SetNRGBA(1, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	dst := make([]byte, width*height*3)
	if err := frameToRGB(nrgba, width, height, dst); err != nil {
		t.Fatalf("frameToRGB(NRGBA): %v", err)
	}
	want := []byte{10, 20, 30, 200, 100, 50}
	if string(dst) != string(want) {
		t.Fatalf("NRGBA RGB = %v, want %v", dst, want)
	}

	rgba := image.NewRGBA(image.Rect(0, 0, width, height))
	// Premultiplied RGBA (a=128): un-premultiply for straight RGB.
	rgba.SetRGBA(0, 0, color.RGBA{R: 5, G: 10, B: 15, A: 128})
	rgba.SetRGBA(1, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	if err := frameToRGB(rgba, width, height, dst); err != nil {
		t.Fatalf("frameToRGB(RGBA): %v", err)
	}
	wantRGBA := []byte{9, 19, 29, 255, 0, 0}
	if string(dst) != string(wantRGBA) {
		t.Fatalf("RGBA RGB = %v, want %v", dst, wantRGBA)
	}
}

func TestFFmpegArgumentsMatchUpstream(t *testing.T) {
	work := t.TempDir()
	opts := Options{Width: 400, Height: 225, Format: "gif", GIFColors: 192, Seconds: 2, FrameCount: 24}
	palettePath := filepath.Join(work, "palette.png")
	outputPath := filepath.Join(work, "encoded.bin")
	bmpPattern := filepath.Join(work, "%05d.bmp")
	fs := int64(22020096)

	common := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-threads", "2", "-filter_threads", "1", "-filter_complex_threads", "1",
		"-framerate", "24/2", "-i", bmpPattern,
	}
	if got := commonFFmpegArgs(work, opts); !equalStrings(got, common) {
		t.Fatalf("common args =\n%v\nwant\n%v", got, common)
	}

	gifPalette := append(append([]string(nil), common...),
		"-vf", "palettegen=max_colors=192",
		"-frames:v", "1",
		"-threads", "2",
		palettePath,
	)
	if got := gifPaletteArgs(work, palettePath, opts); !equalStrings(got, gifPalette) {
		t.Fatalf("GIF palette args =\n%v\nwant\n%v", got, gifPalette)
	}

	gifEncode := append(append([]string(nil), common...),
		"-i", palettePath,
		"-lavfi", "paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle",
		"-loop", "0",
		"-f", "gif",
		"-threads", "2",
		"-fs", "22020096",
		outputPath,
	)
	if got := encodeArgs(work, outputPath, opts, fs, palettePath); !equalStrings(got, gifEncode) {
		t.Fatalf("GIF encode args =\n%v\nwant\n%v", got, gifEncode)
	}

	opts.Format = "webp"
	webpEncode := append(append([]string(nil), common...),
		"-c:v", "libwebp_anim",
		"-quality", "88",
		"-compression_level", "3",
		"-loop", "0",
		"-f", "webp",
		"-threads", "2",
		"-fs", "22020096",
		outputPath,
	)
	if got := encodeArgs(work, outputPath, opts, fs, palettePath); !equalStrings(got, webpEncode) {
		t.Fatalf("WebP encode args =\n%v\nwant\n%v", got, webpEncode)
	}

	opts.Format = "apng"
	apngEncode := append(append([]string(nil), common...),
		"-c:v", "apng",
		"-pix_fmt", "rgb24",
		"-plays", "0",
		"-f", "apng",
		"-threads", "2",
		"-fs", "22020096",
		outputPath,
	)
	if got := encodeArgs(work, outputPath, opts, fs, palettePath); !equalStrings(got, apngEncode) {
		t.Fatalf("APNG encode args =\n%v\nwant\n%v", got, apngEncode)
	}

	// GIFColors=256 is the only non-default palette size upstream honors.
	opts.Format = "gif"
	opts.GIFColors = 256
	got := gifPaletteArgs(work, palettePath, opts)
	if !containsSubsequence(got, []string{"-vf", "palettegen=max_colors=256"}) {
		t.Fatalf("256-color palette args = %v", got)
	}
	opts.GIFColors = 64
	got = gifPaletteArgs(work, palettePath, opts)
	if !containsSubsequence(got, []string{"-vf", "palettegen=max_colors=192"}) {
		t.Fatalf("non-256 colors should fall back to 192: %v", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsSubsequence(haystack, needle []string) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		ok := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestDetectFFmpeg(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ffmpeg-bin")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	t.Setenv("MP_PLUGIN_BIN_FFMPEG", fake)
	if got := DetectFFmpeg(); got != fake {
		t.Fatalf("DetectFFmpeg with MP_PLUGIN_BIN_FFMPEG = %q, want %q", got, fake)
	}

	// A directory is not an executable; DetectFFmpeg ignores it and falls back
	// to the image-owned path (or "" when it does not exist).
	t.Setenv("MP_PLUGIN_BIN_FFMPEG", dir)
	if got := DetectFFmpeg(); got == dir {
		t.Fatalf("DetectFFmpeg accepted a directory")
	}

	// PATH must not be searched.
	pathDir := t.TempDir()
	pathFFmpeg := filepath.Join(pathDir, "ffmpeg")
	if err := os.WriteFile(pathFFmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write PATH ffmpeg: %v", err)
	}
	t.Setenv("MP_PLUGIN_BIN_FFMPEG", "")
	t.Setenv("PATH", pathDir)
	if got := DetectFFmpeg(); got == pathFFmpeg {
		t.Fatalf("DetectFFmpeg searched PATH and found %q", got)
	}
}

func TestEncodeAnimatedFFmpegResolution(t *testing.T) {
	allowDisk(t, 1<<40)
	base := Options{Width: 32, Height: 18, Format: "webp", Seconds: 2, FrameCount: 2, TempDir: t.TempDir()}

	t.Run("explicit invalid path is reported and does not fall back", func(t *testing.T) {
		t.Setenv("MGC_FAKE_FFMPEG", "1")
		allowDisk(t, 1<<40)
		missing := filepath.Join(t.TempDir(), "missing-ffmpeg")
		opts := base
		opts.FFmpegPath = missing
		called := false
		_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
			called = true
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "指定的 FFmpeg 不可用") || !strings.Contains(err.Error(), missing) {
			t.Fatalf("explicit invalid ffmpeg error = %v", err)
		}
		if called {
			t.Fatalf("produce must not run without a usable ffmpeg")
		}
		assertGateFree(t)
	})

	t.Run("explicit valid path wins over env", func(t *testing.T) {
		exe := fakeFFmpeg(t)
		allowDisk(t, 1<<40)
		t.Setenv("MP_PLUGIN_BIN_FFMPEG", filepath.Join(t.TempDir(), "bogus"))
		opts := base
		opts.FFmpegPath = exe
		boom := errors.New("stop after probe")
		_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("produce error = %v, want sentinel after successful probe", err)
		}
		assertGateFree(t)
	})

	t.Run("env is used when FFmpegPath is empty", func(t *testing.T) {
		exe := fakeFFmpeg(t)
		allowDisk(t, 1<<40)
		t.Setenv("MP_PLUGIN_BIN_FFMPEG", exe)
		opts := base
		opts.FFmpegPath = ""
		boom := errors.New("stop after probe")
		_, err := EncodeAnimated(context.Background(), opts, func(emit func(int, image.Image) error) error {
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("produce error = %v, want sentinel after successful probe", err)
		}
		assertGateFree(t)
	})
}
