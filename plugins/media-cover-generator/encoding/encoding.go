// Package encoding implements MediaCoverGenerator's independent, disk-backed
// animation encoder and the atomic "latest cover" output file.
//
// The encoder mirrors upstream encoding.py:
//
//   - Frame images are streamed to a private temporary directory as 24-bit BMP
//     files (%05d.bmp), never held in memory as a whole animation.
//   - ffmpeg reads that numbered BMP sequence at framerate FrameCount/Seconds.
//   - GIF is encoded in two passes (palettegen + paletteuse); WebP uses
//     libwebp_anim; APNG uses the apng encoder.
//   - A process-wide non-blocking gate allows only one encoding at a time.
//   - The ffmpeg binary is never searched on PATH: an explicit FFmpegPath wins,
//     then MP_PLUGIN_BIN_FFMPEG, then /usr/bin/ffmpeg.
//   - Output is validated (magic, dimensions, animation structure, frame
//     counts) and limited to 20 MiB. GIF display frames that are identical to
//     the previous one are coalesced, preserving the total delay, like
//     upstream gif_frames.py.
//   - The temporary directory created for this encode is the only recursive
//     cleanup target; unrelated files in TempDir are never touched.
//
// All errors are reported in Chinese, with the upstream wording for timeout,
// encoder failure and the 20 MiB upload limit.
package encoding

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// MaxUploadBytes is the host media gateway's per-cover upload limit,
	// mirrored from upstream encoding.py (20 MiB).
	MaxUploadBytes int64 = 20 * 1024 * 1024
	// DefaultTimeout bounds the ffmpeg phase when Options.Timeout is unset.
	DefaultTimeout = 900 * time.Second

	minFrameCount   = 2
	maxFrameCount   = 500
	minSeconds      = 2
	maxSeconds      = 60
	maxWidth        = 1920
	maxHeight       = 1080
	defaultGIFColor = 192
	maxGIFColor     = 256

	// freeSpaceHeadroom is the additional free space upstream requires before
	// writing frames (width*height*3*frame_count + 256 MiB).
	freeSpaceHeadroom = 256 * 1024 * 1024
)

// Options configures one animation encode.
type Options struct {
	Width, Height int
	Format        string // gif|webp|apng
	GIFColors     int    // 192 (default) or 256; other values behave like 192, as upstream
	Seconds       int
	FrameCount    int
	FFmpegPath    string // optional; empty auto-detects (env then /usr/bin/ffmpeg)
	TempDir       string // parent for the private per-encode directory; empty means os.TempDir()
	Timeout       time.Duration
	MaxBytes      int64 // output ceiling; <=0 means 20 MiB, values above 20 MiB are clamped
}

// encodeGate is the process-wide encoding gate. A second concurrent encode
// fails immediately instead of queueing.
var encodeGate sync.Mutex

// errOverUploadLimit is the upstream message for an oversized animation.
var errOverUploadLimit = errors.New("动图超过宿主 20 MiB 上传上限，请降低分辨率、帧率或缩短时长（WebP 也受此限制）")

// encodeContextError carries the upstream-style Chinese message while still
// unwrapping to the standard context error, so callers can use errors.Is.
type encodeContextError struct {
	message string
	cause   error
}

func (e *encodeContextError) Error() string { return e.message }
func (e *encodeContextError) Unwrap() error { return e.cause }

// contextEncodeError classifies a cancelled/timed-out encode. parent is the
// caller's context; a parent cancellation is reported as "已取消", while an
// encode timeout (own Timeout or a parent deadline) uses the upstream timeout
// message.
func contextEncodeError(parent context.Context, cause error) error {
	if parent != nil {
		if errors.Is(parent.Err(), context.Canceled) {
			return &encodeContextError{message: "动态编码已取消，临时帧已清理", cause: context.Canceled}
		}
		if errors.Is(parent.Err(), context.DeadlineExceeded) {
			return &encodeContextError{message: "动态编码超时，临时帧已清理", cause: context.DeadlineExceeded}
		}
	}
	if cause != nil && errors.Is(cause, context.Canceled) {
		return &encodeContextError{message: "动态编码已取消，临时帧已清理", cause: context.Canceled}
	}
	return &encodeContextError{message: "动态编码超时，临时帧已清理", cause: context.DeadlineExceeded}
}

func validateOptions(opts Options) error {
	switch opts.Format {
	case "gif", "webp", "apng":
	default:
		return errors.New("不支持的动态格式")
	}
	if opts.FrameCount < minFrameCount || opts.FrameCount > maxFrameCount ||
		opts.Width < 1 || opts.Width > maxWidth || opts.Height < 1 || opts.Height > maxHeight {
		// Upstream: "动态封面最多 1080p、500 帧".
		return errors.New("动态封面最多 1080p、500 帧")
	}
	if opts.Seconds < minSeconds || opts.Seconds > maxSeconds {
		return errors.New("动态封面时长必须在 2-60 秒之间")
	}
	return nil
}

func effectiveMaxBytes(maxBytes int64) int64 {
	if maxBytes <= 0 || maxBytes > MaxUploadBytes {
		return MaxUploadBytes
	}
	return maxBytes
}

func gifColorCount(colors int) int {
	if colors == maxGIFColor {
		return maxGIFColor
	}
	return defaultGIFColor
}

// EncodeAnimated encodes the frames produced by produce into an animated
// GIF/WebP/APNG.
//
// produce is called exactly once with an emit callback; it must emit every
// frame index 0..FrameCount-1 with an image of Width x Height pixels. Frames
// are written to a private directory as 24-bit BMPs as they arrive. The
// callback may be called in any index order, but every index must be emitted
// exactly once and no extra frames are allowed. Only one encode may run at a
// time.
func EncodeAnimated(ctx context.Context, opts Options, produce func(emit func(index int, img image.Image) error) error) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	if produce == nil {
		return nil, errors.New("缺少动画帧生成回调")
	}
	if !encodeGate.TryLock() {
		return nil, errors.New("已有封面正在编码，请等待完成后重试")
	}
	defer encodeGate.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, contextEncodeError(ctx, err)
	}

	exe, err := resolveFFmpeg(opts.FFmpegPath)
	if err != nil {
		return nil, err
	}
	support, err := checkEncoderSupport(ctx, exe, opts)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, contextEncodeError(ctx, err)
	}

	tempRoot := strings.TrimSpace(opts.TempDir)
	if tempRoot == "" {
		tempRoot = os.TempDir()
	}
	tempRoot, err = filepath.Abs(tempRoot)
	if err != nil {
		return nil, fmt.Errorf("解析封面临时目录失败: %w", err)
	}
	if err := os.MkdirAll(tempRoot, 0o755); err != nil {
		return nil, fmt.Errorf("创建封面临时目录失败: %w", err)
	}
	// MkdirTemp creates an exclusive directory owned by this encode. It is the
	// only path this function ever removes recursively.
	workDir, err := os.MkdirTemp(tempRoot, "encode-")
	if err != nil {
		return nil, fmt.Errorf("创建动画临时目录失败: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	if err := checkFreeSpace(tempRoot, opts); err != nil {
		return nil, err
	}

	identical, err := writeFrames(workDir, opts, ctx, produce)
	if err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	encCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxBytes := effectiveMaxBytes(opts.MaxBytes)
	// Upstream passes MAX_FILE_BYTES + 1 MiB to -fs, then enforces the real
	// 20 MiB limit after reading the result.
	fsLimit := maxBytes + (1 << 20)

	palettePath := ""
	if opts.Format == "gif" {
		// Upstream writes the palette as palette.png. A stripped ffmpeg build
		// may have no PNG encoder (only the gif encoder needed for output);
		// palettegen's image has at most 256 colors, so writing it as a GIF is
		// lossless and paletteuse can read it. Full builds keep upstream's
		// palette.png.
		paletteName := "palette.png"
		if !support.pngEncoder {
			paletteName = "palette.gif"
		}
		palettePath = filepath.Join(workDir, paletteName)
		if err := runFFmpeg(encCtx, ctx, exe, opts.Format, gifPaletteArgs(workDir, palettePath, opts), workDir); err != nil {
			return nil, err
		}
	}
	outputPath := filepath.Join(workDir, "encoded.bin")
	if err := runFFmpeg(encCtx, ctx, exe, opts.Format, encodeArgs(workDir, outputPath, opts, fsLimit, palettePath), workDir); err != nil {
		return nil, err
	}
	if err := encCtx.Err(); err != nil {
		return nil, contextEncodeError(ctx, err)
	}

	data, err := os.ReadFile(outputPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("FFmpeg 未生成编码结果，原有成品未改动")
		}
		return nil, fmt.Errorf("读取编码结果失败: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, errOverUploadLimit
	}
	if err := validateEncodedOutput(opts, data, identical); err != nil {
		return nil, err
	}

	// Upstream coalesces identical adjacent GIF display frames after its
	// Pillow validation, preserving the summed delay. The merged result is
	// then structurally validated again (frame count may legitimately shrink).
	if opts.Format == "gif" {
		merged, mergeErr := mergeIdenticalGIFFrames(data)
		if mergeErr != nil {
			return nil, fmt.Errorf("GIF 相同帧合并失败: %w", mergeErr)
		}
		if err := validateGIFOutput(merged, opts.Width, opts.Height, 1, opts.FrameCount); err != nil {
			return nil, err
		}
		data = merged
	}
	if int64(len(data)) > maxBytes {
		return nil, errOverUploadLimit
	}
	return data, nil
}

// writeFrames calls produce and writes every emitted frame to dir as a 24-bit
// BMP. It enforces exactly opts.FrameCount frames of Width x Height and
// reports whether all input frames were pixel-identical (upstream uses this to
// tolerate encoders that collapse equal frames).
func writeFrames(dir string, opts Options, ctx context.Context, produce func(emit func(index int, img image.Image) error) error) (bool, error) {
	var (
		mu          sync.Mutex
		written     = make([]bool, opts.FrameCount)
		count       int
		finished    bool
		haveFirst   bool
		firstDigest [sha256.Size]byte
		identical   = true
	)
	rgb := make([]byte, opts.Width*opts.Height*3)

	emit := func(index int, img image.Image) error {
		if err := ctx.Err(); err != nil {
			return contextEncodeError(ctx, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return errors.New("动画帧回调已结束")
		}
		if index < 0 || index >= opts.FrameCount {
			return fmt.Errorf("动画帧序号超出范围：%d（期望 0-%d）", index, opts.FrameCount-1)
		}
		if written[index] {
			return fmt.Errorf("动画帧序号重复：%d", index)
		}
		if img == nil {
			return fmt.Errorf("动画帧为空：%d", index)
		}
		b := img.Bounds()
		if b.Dx() != opts.Width || b.Dy() != opts.Height {
			return fmt.Errorf("动画帧数量或尺寸异常：第 %d 帧为 %dx%d，期望 %dx%d", index, b.Dx(), b.Dy(), opts.Width, opts.Height)
		}
		if err := frameToRGB(img, opts.Width, opts.Height, rgb); err != nil {
			return err
		}
		digest := sha256.Sum256(rgb)
		if !haveFirst {
			firstDigest = digest
			haveFirst = true
		} else if digest != firstDigest {
			identical = false
		}
		if err := writeBMP24(filepath.Join(dir, fmt.Sprintf("%05d.bmp", index)), opts.Width, opts.Height, rgb); err != nil {
			return fmt.Errorf("写入动画帧失败: %w", err)
		}
		written[index] = true
		count++
		return nil
	}

	produceErr := produce(emit)
	mu.Lock()
	finished = true
	gotCount := count
	allWritten := true
	for _, ok := range written {
		if !ok {
			allWritten = false
			break
		}
	}
	mu.Unlock()

	if produceErr != nil {
		return false, produceErr
	}
	if err := ctx.Err(); err != nil {
		return false, contextEncodeError(ctx, err)
	}
	if gotCount != opts.FrameCount || !allWritten {
		return false, fmt.Errorf("动画帧生成不完整：已生成 %d/%d 帧", gotCount, opts.FrameCount)
	}
	return identical, nil
}

// validateEncodedOutput validates the raw encoder result before GIF frame
// merging. For non-identical input, the result must be a real animation.
func validateEncodedOutput(opts Options, data []byte, identical bool) error {
	switch opts.Format {
	case "gif":
		minFrames := 1
		if !identical {
			minFrames = 2
		}
		return validateGIFOutput(data, opts.Width, opts.Height, minFrames, opts.FrameCount)
	case "webp":
		return validateWebPOutput(data, opts.Width, opts.Height, identical, opts.FrameCount)
	case "apng":
		return validateAPNGOutput(data, opts.Width, opts.Height, identical, opts.FrameCount)
	default:
		return errors.New("不支持的动态格式")
	}
}

// diskFreeBytes is a test seam; production code uses freeDiskBytes from the
// platform-specific diskspace_*.go files.
var diskFreeBytes = freeDiskBytes

// checkFreeSpace mirrors upstream's preflight disk check: the frame BMPs plus
// 256 MiB of headroom must fit. When the platform cannot report free space the
// check is skipped (ffmpeg will surface a real I/O error if the disk fills).
func checkFreeSpace(dir string, opts Options) error {
	need := int64(opts.Width)*int64(opts.Height)*3*int64(opts.FrameCount) + freeSpaceHeadroom
	free, err := diskFreeBytes(dir)
	if err != nil {
		return nil
	}
	if free < need {
		return errors.New("封面临时目录剩余空间不足，请清理空间或缩短动画")
	}
	return nil
}
