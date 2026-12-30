package encoding

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	ffmpegEnvVar      = "MP_PLUGIN_BIN_FFMPEG"
	defaultFFmpegPath = "/usr/bin/ffmpeg"
	probeTimeout      = 15 * time.Second
)

// DetectFFmpeg returns the absolute path of the ffmpeg binary this plugin
// should use, or "" when none is available. MP_PLUGIN_BIN_FFMPEG wins over
// /usr/bin/ffmpeg. PATH is intentionally never searched (upstream uses the
// image-owned binary only).
func DetectFFmpeg() string {
	if p := strings.TrimSpace(os.Getenv(ffmpegEnvVar)); p != "" {
		if abs, err := validateFFmpegPath(p); err == nil {
			return abs
		}
	}
	if abs, err := validateFFmpegPath(defaultFFmpegPath); err == nil {
		return abs
	}
	return ""
}

// resolveFFmpeg applies the safe resolution order for an encode: an explicit
// Options.FFmpegPath must be usable, then MP_PLUGIN_BIN_FFMPEG, then
// /usr/bin/ffmpeg. It never consults PATH.
func resolveFFmpeg(explicit string) (string, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		abs, err := validateFFmpegPath(p)
		if err != nil {
			return "", fmt.Errorf("指定的 FFmpeg 不可用（%s）：%w", p, err)
		}
		return abs, nil
	}
	if p := strings.TrimSpace(os.Getenv(ffmpegEnvVar)); p != "" {
		if abs, err := validateFFmpegPath(p); err == nil {
			return abs, nil
		}
	}
	if abs, err := validateFFmpegPath(defaultFFmpegPath); err == nil {
		return abs, nil
	}
	return "", errors.New("未找到可用的 FFmpeg：MP_PLUGIN_BIN_FFMPEG 未设置或不可用，且 /usr/bin/ffmpeg 不存在或不可执行")
}

// validateFFmpegPath checks that p names an existing regular, executable file
// and returns its absolute path. It does not search PATH.
func validateFFmpegPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("路径为空")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("文件不存在")
		}
		return "", err
	}
	if st.IsDir() {
		return "", errors.New("目标是目录")
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("不是普通文件")
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
		return "", errors.New("不可执行")
	}
	return abs, nil
}

func unsupportedEncoderError(format string) error {
	switch format {
	case "webp":
		return errors.New("当前 FFmpeg 不支持 libwebp_anim 编码器，无法生成 WebP 动态封面，请改用 GIF/APNG 或更新镜像内 FFmpeg")
	case "apng":
		return errors.New("当前 FFmpeg 不支持 apng 编码器，无法生成 APNG 动态封面，请改用 GIF/WebP 或更新镜像内 FFmpeg")
	default:
		return errors.New("当前 FFmpeg 不支持 gif 编码器，无法生成 GIF 动态封面，请更新镜像内 FFmpeg")
	}
}

// checkEncoderSupport probes `ffmpeg -encoders` (and `-filters` for GIF) so a
// missing encoder/filter produces a specific Chinese error instead of a
// generic ffmpeg failure. Upstream relies on the image's ffmpeg having all of
// them; the host image is expected to provide libwebp_anim, apng and
// palettegen/paletteuse.
// ffmpegSupport records optional capabilities that affect command details.
type ffmpegSupport struct {
	// pngEncoder lets the GIF palette pass write palette.png exactly like
	// upstream. Full ffmpeg builds have it; a stripped build with only the gif
	// encoder does not, and the caller then uses a GIF palette image instead
	// (palettegen's image has at most 256 colors, so this is lossless).
	pngEncoder bool
}

func checkEncoderSupport(ctx context.Context, exe string, opts Options) (ffmpegSupport, error) {
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	encoders, err := probeNames(probeCtx, exe, "-encoders")
	if err != nil {
		return ffmpegSupport{}, probeError(ctx, probeCtx, err)
	}
	required := map[string]string{"gif": "gif", "webp": "libwebp_anim", "apng": "apng"}[opts.Format]
	if required == "" {
		return ffmpegSupport{}, errors.New("不支持的动态格式")
	}
	if !encoders[required] {
		return ffmpegSupport{}, unsupportedEncoderError(opts.Format)
	}
	if opts.Format == "gif" {
		filters, err := probeNames(probeCtx, exe, "-filters")
		if err != nil {
			return ffmpegSupport{}, probeError(ctx, probeCtx, err)
		}
		if !filters["palettegen"] || !filters["paletteuse"] {
			return ffmpegSupport{}, errors.New("当前 FFmpeg 不支持 palettegen/paletteuse 滤镜，无法生成 GIF 动态封面，请更新镜像内 FFmpeg")
		}
	}
	return ffmpegSupport{pngEncoder: encoders["png"]}, nil
}

func probeError(parent, probeCtx context.Context, err error) error {
	if parent.Err() != nil {
		return contextEncodeError(parent, parent.Err())
	}
	if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
		return &encodeContextError{message: "检测 FFmpeg 编码能力超时，请稍后重试", cause: context.DeadlineExceeded}
	}
	return fmt.Errorf("检测 FFmpeg 编码能力失败: %w", err)
}

// probeNames runs `ffmpeg <flag>` and extracts the second column of each data
// line (encoder or filter names). Legend lines like " V..... = Video" are
// skipped because their second field is "=".
func probeNames(ctx context.Context, exe, flag string) (map[string]bool, error) {
	cmd := exec.CommandContext(ctx, exe, "-hide_banner", "-loglevel", "error", flag)
	cmd.Stdin = nil
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr limitedBuffer
	stdout.limit = 4 << 20
	stderr.limit = 64 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%v（%s）", err, truncateText(msg, 300))
		}
		return nil, err
	}
	names := map[string]bool{}
	for _, line := range strings.Split(stdout.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] == "=" {
			continue
		}
		names[fields[1]] = true
	}
	return names, nil
}

func truncateText(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// runFFmpeg executes one ffmpeg pass. A timeout (the encode-wide deadline) is
// reported with the upstream timeout message; a parent cancellation with a
// cancel message; a non-zero exit with the upstream encoder-failure text.
func runFFmpeg(encCtx, parent context.Context, exe, format string, args []string, dir string) error {
	cmd := exec.CommandContext(encCtx, exe, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.WaitDelay = 5 * time.Second
	var stderr limitedBuffer
	stderr.limit = 64 << 10
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		// The process may have finished racing with the deadline; upstream
		// treats an expired timeout as a timeout regardless.
		if encCtx.Err() != nil {
			return contextEncodeError(parent, encCtx.Err())
		}
		return nil
	}
	if encCtx.Err() != nil || parent.Err() != nil {
		return contextEncodeError(parent, err)
	}
	low := strings.ToLower(stderr.String())
	switch {
	case strings.Contains(low, "unknown encoder"):
		return unsupportedEncoderError(format)
	case strings.Contains(low, "no such filter"), strings.Contains(low, "unknown filter"), strings.Contains(low, "filter not found"):
		return errors.New("当前 FFmpeg 不支持 GIF 编码所需的 palettegen/paletteuse 滤镜，请更新镜像内 FFmpeg")
	default:
		return errors.New("FFmpeg 编码失败，原有成品未改动")
	}
}

// limitedBuffer keeps at most limit bytes and silently discards the rest, so a
// noisy or hostile child process cannot exhaust plugin memory.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 {
		if room := b.limit - b.buf.Len(); room > 0 {
			if len(p) > room {
				_, _ = b.buf.Write(p[:room])
			} else {
				_, _ = b.buf.Write(p)
			}
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// commonFFmpegArgs builds the shared input command. All options precede their
// respective inputs/outputs exactly as upstream encoding.py does:
// -framerate FrameCount/Seconds over a numbered %05d.bmp sequence.
func commonFFmpegArgs(workDir string, opts Options) []string {
	return []string{
		"-hide_banner",
		"-loglevel", "error",
		"-nostdin",
		"-y",
		"-threads", "2",
		"-filter_threads", "1",
		"-filter_complex_threads", "1",
		"-framerate", fmt.Sprintf("%d/%d", opts.FrameCount, opts.Seconds),
		"-i", filepath.Join(workDir, "%05d.bmp"),
	}
}

// gifPaletteArgs is the first GIF pass: palettegen writes one palette image.
func gifPaletteArgs(workDir, palettePath string, opts Options) []string {
	return append(commonFFmpegArgs(workDir, opts),
		"-vf", fmt.Sprintf("palettegen=max_colors=%d", gifColorCount(opts.GIFColors)),
		"-frames:v", "1",
		"-threads", "2",
		palettePath,
	)
}

// encodeArgs is the final pass for any supported format. Upstream appends
// "-threads 2 -fs <limit> <output>" after the format-specific options. For
// GIF, palettePath is the palette image produced by the first pass (palette.png
// on full ffmpeg builds, palette.gif on stripped builds without a PNG encoder).
func encodeArgs(workDir, outputPath string, opts Options, fsLimit int64, palettePath string) []string {
	common := commonFFmpegArgs(workDir, opts)
	fsArg := strconv.FormatInt(fsLimit, 10)
	switch opts.Format {
	case "gif":
		return append(common,
			"-i", palettePath,
			"-lavfi", "paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle",
			"-loop", "0",
			"-f", "gif",
			"-threads", "2",
			"-fs", fsArg,
			outputPath,
		)
	case "webp":
		return append(common,
			"-c:v", "libwebp_anim",
			"-quality", "88",
			"-compression_level", "3",
			"-loop", "0",
			"-f", "webp",
			"-threads", "2",
			"-fs", fsArg,
			outputPath,
		)
	default: // apng
		return append(common,
			"-c:v", "apng",
			"-pix_fmt", "rgb24",
			"-plays", "0",
			"-f", "apng",
			"-threads", "2",
			"-fs", fsArg,
			outputPath,
		)
	}
}
