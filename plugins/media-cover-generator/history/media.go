package history

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"

	"github.com/disintegration/imaging"
	"golang.org/x/image/webp"
)

const (
	thumbnailWidth       = 640
	thumbnailHeight      = 360
	thumbnailJPEGQuality = 85

	// Decoding limits: the plugin itself can produce static covers up to
	// 7680x4320 (about 33M pixels) and animated covers up to 1920x1080. The
	// limits leave room for legacy images while preventing decompression
	// bombs from exhausting the plugin process. Upstream Pillow applies its
	// own decompression-bomb limit as well.
	maxImageSide   = 32768
	maxImagePixels = 80_000_000
)

var (
	pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	gif87a       = []byte("GIF87a")
	gif89a       = []byte("GIF89a")
)

// coverInfo is the result of inspecting the first frame of a cover.
type coverInfo struct {
	Width    int
	Height   int
	Animated bool
}

// validateMediaMagic checks the container signature implied by a history file
// suffix. It does not decode pixels.
func validateMediaMagic(suffix string, data []byte) error {
	switch suffix {
	case "jpg":
		if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
			return errors.New("JPEG 签名无效")
		}
	case "png":
		if !bytes.HasPrefix(data, pngSignature) {
			return errors.New("PNG 签名无效")
		}
	case "gif":
		if !bytes.HasPrefix(data, gif87a) && !bytes.HasPrefix(data, gif89a) {
			return errors.New("GIF 签名无效")
		}
	case "webp":
		if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return errors.New("WebP 签名无效")
		}
	default:
		return errors.New("未知的封面文件后缀")
	}
	return nil
}

func checkImageSize(width, height int) error {
	if width <= 0 || height <= 0 || width > maxImageSide || height > maxImageSide ||
		int64(width)*int64(height) > maxImagePixels {
		return fmt.Errorf("封面图片尺寸超出安全范围（%dx%d）", width, height)
	}
	return nil
}

// inspectCover validates that data matches the declared format, decodes the
// first frame for dimensions/thumbnail use and determines the animation flag.
func inspectCover(format string, data []byte) (coverInfo, image.Image, error) {
	suffix, ok := formatSuffix[format]
	if !ok {
		return coverInfo{}, nil, fmt.Errorf("不支持的封面格式：%q", format)
	}
	if err := validateMediaMagic(suffix, data); err != nil {
		return coverInfo{}, nil, fmt.Errorf("封面数据与声明格式不符（%s）", format)
	}
	switch format {
	case "jpeg":
		return inspectJPEG(data)
	case "apng":
		return inspectPNG(data)
	case "gif":
		return inspectGIF(data)
	case "webp":
		return inspectWebP(data)
	}
	return coverInfo{}, nil, fmt.Errorf("不支持的封面格式：%q", format)
}

func jpegConfig(data []byte) (image.Config, error) {
	return jpeg.DecodeConfig(bytes.NewReader(data))
}

func inspectJPEG(data []byte) (coverInfo, image.Image, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("JPEG 封面数据损坏：%w", err)
	}
	if err := checkImageSize(cfg.Width, cfg.Height); err != nil {
		return coverInfo{}, nil, err
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("JPEG 封面数据损坏：%w", err)
	}
	return coverInfo{Width: cfg.Width, Height: cfg.Height, Animated: false}, img, nil
}

func inspectPNG(data []byte) (coverInfo, image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("PNG 封面数据损坏：%w", err)
	}
	if err := checkImageSize(cfg.Width, cfg.Height); err != nil {
		return coverInfo{}, nil, err
	}
	animated, err := scanPNGAnimation(data)
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("PNG 封面数据损坏：%w", err)
	}
	// image/png decodes the default/first image; for APNG that is the first
	// frame, which is exactly what Pillow's convert("RGB") would thumbnail.
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("PNG 封面数据损坏：%w", err)
	}
	return coverInfo{Width: cfg.Width, Height: cfg.Height, Animated: animated}, img, nil
}

// scanPNGAnimation walks PNG chunks and reports whether an acTL (APNG
// animation control) chunk is present. Chunk structure is validated so a
// truncated or nonsensical APNG is rejected instead of being mislabeled.
func scanPNGAnimation(data []byte) (bool, error) {
	if !bytes.HasPrefix(data, pngSignature) {
		return false, errors.New("PNG 签名无效")
	}
	offset := len(pngSignature)
	animated := false
	for offset+8 <= len(data) {
		length := int64(binary.BigEndian.Uint32(data[offset : offset+4]))
		chunkType := string(data[offset+4 : offset+8])
		end := int64(offset) + 8 + length + 4
		if length < 0 || end > int64(len(data)) {
			return false, errors.New("PNG 数据块被截断")
		}
		switch chunkType {
		case "acTL":
			if length != 8 {
				return false, errors.New("PNG 动画控制块 acTL 长度无效")
			}
			animated = true
		case "IEND":
			return animated, nil
		}
		offset = int(end)
	}
	return false, errors.New("PNG 数据缺少 IEND 结束块")
}

func inspectGIF(data []byte) (coverInfo, image.Image, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("GIF 封面数据损坏：%w", err)
	}
	if err := checkImageSize(cfg.Width, cfg.Height); err != nil {
		return coverInfo{}, nil, err
	}
	frames, err := countGIFFrames(data)
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("GIF 封面数据损坏：%w", err)
	}
	if frames < 1 {
		return coverInfo{}, nil, errors.New("GIF 封面不包含图像帧")
	}
	// image/gif.Decode reads only the first frame (cheap and bounded), unlike
	// gif.DecodeAll which would allocate every frame of a 500-frame animation.
	img, err := gif.Decode(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("GIF 封面数据损坏：%w", err)
	}
	// A GIF's first frame may be a smaller tile inside the logical screen.
	// Pillow's first-frame conversion yields the logical-screen image, so
	// composite onto an empty canvas for the thumbnail.
	if img.Bounds() != image.Rect(0, 0, cfg.Width, cfg.Height) {
		img = compositeFrameOnCanvas(img, cfg.Width, cfg.Height)
	}
	return coverInfo{Width: cfg.Width, Height: cfg.Height, Animated: frames > 1}, img, nil
}

func compositeFrameOnCanvas(frame image.Image, width, height int) image.Image {
	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(dst, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)
	return dst
}

// countGIFFrames walks the GIF block structure without decoding pixel data.
// This mirrors Pillow's lazy n_frames (and avoids the memory blow-up of
// DecodeAll on a large animation). The first frame itself is decoded with
// image/gif in inspectGIF.
func countGIFFrames(data []byte) (int, error) {
	if len(data) < 13 || (!bytes.HasPrefix(data, gif87a) && !bytes.HasPrefix(data, gif89a)) {
		return 0, errors.New("GIF 签名无效")
	}
	offset := 13
	if data[10]&0x80 != 0 {
		offset += 3 * (1 << ((data[10] & 0x07) + 1))
	}
	if offset > len(data) {
		return 0, errors.New("GIF 全局调色板被截断")
	}
	frames := 0
	for {
		if offset >= len(data) {
			return 0, errors.New("GIF 数据缺少结束块")
		}
		switch data[offset] {
		case 0x3b: // trailer
			if frames == 0 {
				return 0, errors.New("GIF 不包含图像帧")
			}
			return frames, nil
		case 0x21: // extension introducer + label, followed by sub-blocks
			if offset+2 > len(data) {
				return 0, errors.New("GIF 扩展块被截断")
			}
			next, err := skipGIFSubBlocks(data, offset+2)
			if err != nil {
				return 0, err
			}
			offset = next
		case 0x2c: // image descriptor
			if offset+10 > len(data) {
				return 0, errors.New("GIF 图像描述符被截断")
			}
			packed := data[offset+9]
			next := offset + 10
			if packed&0x80 != 0 {
				next += 3 * (1 << ((packed & 0x07) + 1))
			}
			if next >= len(data) {
				return 0, errors.New("GIF 局部调色板或图像数据被截断")
			}
			next++ // LZW minimum code size
			next, err := skipGIFSubBlocks(data, next)
			if err != nil {
				return 0, err
			}
			offset = next
			frames++
		default:
			return 0, errors.New("GIF 数据块无效")
		}
	}
}

func skipGIFSubBlocks(data []byte, offset int) (int, error) {
	for {
		if offset >= len(data) {
			return 0, errors.New("GIF 数据子块被截断")
		}
		size := int(data[offset])
		offset++
		if size == 0 {
			return offset, nil
		}
		if offset+size > len(data) {
			return 0, errors.New("GIF 数据子块被截断")
		}
		offset += size
	}
}

// webpFrame is the header and compressed payloads of one ANMF frame.
type webpFrame struct {
	x, y          int
	width, height int
	noBlend       bool
	imageFourCC   string // "VP8 " or "VP8L"
	imagePayload  []byte
	alphaPayload  []byte
	hasAlpha      bool
}

type webpInfo struct {
	width, height int
	animated      bool
	first         *webpFrame
	background    color.RGBA // ANIM background color, BGRA in the file
}

func uint24LE(b []byte) int {
	return int(b[0]) | int(b[1])<<8 | int(b[2])<<16
}

func putUint24LE(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
}

// parseWebP validates the RIFF/WEBP container and returns canvas size,
// animation state and the first ANMF frame. It parses the container itself
// because golang.org/x/image/webp cannot decode animated WebP (but it can
// decode a single frame once re-wrapped, which decodeWebPFirstFrame does).
func parseWebP(data []byte) (*webpInfo, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, errors.New("WebP 容器签名无效")
	}
	riffSize := int64(binary.LittleEndian.Uint32(data[4:8]))
	end := int64(8) + riffSize
	if riffSize < 4 || end > int64(len(data)) {
		return nil, errors.New("WebP 容器长度无效")
	}

	var (
		vp8x       []byte
		hasANIM    bool
		bg         color.RGBA
		frames     []*webpFrame
		staticX    string
		staticData []byte
	)
	offset := int64(12)
	for offset+8 <= end {
		fourcc := string(data[offset : offset+4])
		size := int64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		payloadStart := offset + 8
		payloadEnd := payloadStart + size
		if size < 0 || payloadEnd > end {
			return nil, errors.New("WebP 数据块被截断")
		}
		payload := data[payloadStart:payloadEnd]
		switch fourcc {
		case "VP8X":
			if len(payload) != 10 {
				return nil, errors.New("WebP VP8X 块长度无效")
			}
			vp8x = payload
		case "ANIM":
			if len(payload) < 6 {
				return nil, errors.New("WebP ANIM 块长度无效")
			}
			hasANIM = true
			// Background color is stored as B, G, R, A.
			bg = color.RGBA{R: payload[2], G: payload[1], B: payload[0], A: payload[3]}
		case "ANMF":
			frame, err := parseWebPFrame(payload)
			if err != nil {
				return nil, err
			}
			frames = append(frames, frame)
		case "VP8 ", "VP8L":
			if staticX == "" {
				staticX = fourcc
				staticData = payload
			}
		}
		offset = payloadEnd + (size & 1)
	}

	info := &webpInfo{background: bg}
	if vp8x != nil {
		info.width = 1 + (int(vp8x[4]) | int(vp8x[5])<<8 | int(vp8x[6])<<16)
		info.height = 1 + (int(vp8x[7]) | int(vp8x[8])<<8 | int(vp8x[9])<<16)
	}
	animated := hasANIM || len(frames) > 0 || (vp8x != nil && vp8x[0]&0x02 != 0)
	if animated {
		if vp8x == nil {
			return nil, errors.New("WebP 动画缺少 VP8X 块")
		}
		if !hasANIM {
			return nil, errors.New("WebP 动画缺少 ANIM 块")
		}
		if len(frames) == 0 {
			return nil, errors.New("WebP 动画不包含图像帧")
		}
		for _, f := range frames {
			if f.width <= 0 || f.height <= 0 || f.x < 0 || f.y < 0 ||
				f.x+f.width > info.width || f.y+f.height > info.height {
				return nil, errors.New("WebP 动画帧坐标超出画布")
			}
		}
		info.animated = true
		info.first = frames[0]
		return info, nil
	}

	// Still WebP. VP8X, when present, gives the canvas; otherwise use the
	// bitstream header.
	if staticX == "" {
		return nil, errors.New("WebP 缺少图像数据")
	}
	var w, h int
	var err error
	if staticX == "VP8 " {
		w, h, err = vp8EncodedSize(staticData)
	} else {
		w, h, err = vp8lEncodedSize(staticData)
	}
	if err != nil {
		return nil, err
	}
	if vp8x != nil {
		if w != info.width || h != info.height {
			return nil, errors.New("WebP 图像尺寸与画布不一致")
		}
	} else {
		info.width, info.height = w, h
	}
	return info, nil
}

// parseWebPFrame parses the 16-byte ANMF header followed by ALPH/VP8/VP8L
// sub-chunks.
func parseWebPFrame(payload []byte) (*webpFrame, error) {
	if len(payload) < 16 {
		return nil, errors.New("WebP ANMF 帧头被截断")
	}
	f := &webpFrame{
		x:       2 * uint24LE(payload[0:3]),
		y:       2 * uint24LE(payload[3:6]),
		width:   1 + uint24LE(payload[6:9]),
		height:  1 + uint24LE(payload[9:12]),
		noBlend: payload[15]&0x02 != 0,
	}
	if f.width <= 0 || f.height <= 0 {
		return nil, errors.New("WebP ANMF 帧尺寸无效")
	}
	rest := payload[16:]
	offset := 0
	for offset < len(rest) {
		if offset+8 > len(rest) {
			return nil, errors.New("WebP ANMF 子块被截断")
		}
		fourcc := string(rest[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(rest[offset+4 : offset+8]))
		if size < 0 || offset+8+size > len(rest) {
			return nil, errors.New("WebP ANMF 子块长度无效")
		}
		chunk := rest[offset+8 : offset+8+size]
		switch fourcc {
		case "ALPH":
			if f.imageFourCC != "" {
				return nil, errors.New("WebP ANMF 的 ALPH 块顺序无效")
			}
			f.alphaPayload = chunk
			f.hasAlpha = true
		case "VP8 ", "VP8L":
			if f.imageFourCC != "" {
				return nil, errors.New("WebP ANMF 包含多个图像块")
			}
			f.imageFourCC = fourcc
			f.imagePayload = chunk
		default:
			return nil, fmt.Errorf("WebP ANMF 包含不支持的子块：%q", fourcc)
		}
		offset += 8 + size
		if size&1 != 0 && offset < len(rest) {
			offset++
		}
	}
	if f.imageFourCC == "" {
		return nil, errors.New("WebP ANMF 缺少图像数据")
	}
	if f.hasAlpha && f.imageFourCC != "VP8 " {
		return nil, errors.New("WebP ANMF 的 ALPH 块只能与 VP8 配合")
	}
	return f, nil
}

// vp8EncodedSize reads the key-frame dimensions from a VP8 bitstream.
func vp8EncodedSize(payload []byte) (int, int, error) {
	if len(payload) < 10 {
		return 0, 0, errors.New("VP8 首帧数据被截断")
	}
	if payload[0]&0x01 != 0 {
		return 0, 0, errors.New("VP8 首帧不是关键帧")
	}
	if payload[3] != 0x9d || payload[4] != 0x01 || payload[5] != 0x2a {
		return 0, 0, errors.New("VP8 首帧起始码无效")
	}
	w := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3fff)
	h := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3fff)
	if w == 0 || h == 0 {
		return 0, 0, errors.New("VP8 首帧尺寸无效")
	}
	return w, h, nil
}

// vp8lEncodedSize reads the dimensions from a VP8L bitstream.
func vp8lEncodedSize(payload []byte) (int, int, error) {
	if len(payload) < 5 || payload[0] != 0x2f {
		return 0, 0, errors.New("VP8L 首帧签名无效")
	}
	bits := binary.LittleEndian.Uint32(payload[1:5])
	w := int(bits&0x3fff) + 1
	h := int((bits>>14)&0x3fff) + 1
	return w, h, nil
}

// riffChunkBytes builds a RIFF chunk including its even-size padding.
func riffChunkBytes(fourcc string, payload []byte) []byte {
	out := make([]byte, 0, 8+len(payload)+1)
	out = append(out, fourcc...)
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(payload)))
	out = append(out, size[:]...)
	out = append(out, payload...)
	if len(payload)&1 != 0 {
		out = append(out, 0)
	}
	return out
}

// buildStillWebP wraps one animation frame as a still WebP that
// golang.org/x/image/webp can decode.
func buildStillWebP(f *webpFrame) ([]byte, error) {
	var chunks [][]byte
	switch f.imageFourCC {
	case "VP8L":
		if f.hasAlpha {
			return nil, errors.New("VP8L 帧不应包含 ALPH 块")
		}
		chunks = append(chunks, riffChunkBytes("VP8L", f.imagePayload))
	case "VP8 ":
		if f.hasAlpha {
			w, h, err := vp8EncodedSize(f.imagePayload)
			if err != nil {
				return nil, err
			}
			vp8x := make([]byte, 10)
			vp8x[0] = 0x10 // alpha present
			putUint24LE(vp8x[4:7], uint32(w-1))
			putUint24LE(vp8x[7:10], uint32(h-1))
			chunks = append(chunks,
				riffChunkBytes("VP8X", vp8x),
				riffChunkBytes("ALPH", f.alphaPayload),
				riffChunkBytes("VP8 ", f.imagePayload),
			)
		} else {
			chunks = append(chunks, riffChunkBytes("VP8 ", f.imagePayload))
		}
	default:
		return nil, errors.New("WebP 首帧图像块无效")
	}
	total := 4 // "WEBP"
	for _, c := range chunks {
		total += len(c)
	}
	out := make([]byte, 0, 8+total)
	out = append(out, "RIFF"...)
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(total))
	out = append(out, size[:]...)
	out = append(out, "WEBP"...)
	for _, c := range chunks {
		out = append(out, c...)
	}
	return out, nil
}

func inspectWebP(data []byte) (coverInfo, image.Image, error) {
	info, err := parseWebP(data)
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("WebP 封面数据损坏：%w", err)
	}
	if err := checkImageSize(info.width, info.height); err != nil {
		return coverInfo{}, nil, err
	}
	if info.animated {
		img, err := decodeWebPFirstFrame(info)
		if err != nil {
			return coverInfo{}, nil, fmt.Errorf("WebP 封面数据损坏：%w", err)
		}
		return coverInfo{Width: info.width, Height: info.height, Animated: true}, img, nil
	}
	// x/image/webp decodes static WebP (VP8, VP8L and plain VP8X+ALPH).
	img, err := webp.Decode(bytes.NewReader(data))
	if err != nil {
		return coverInfo{}, nil, fmt.Errorf("WebP 封面数据损坏：%w", err)
	}
	return coverInfo{Width: info.width, Height: info.height, Animated: false}, img, nil
}

func decodeWebPFirstFrame(info *webpInfo) (image.Image, error) {
	f := info.first
	if f == nil {
		return nil, errors.New("WebP 动画缺少首帧")
	}
	still, err := buildStillWebP(f)
	if err != nil {
		return nil, err
	}
	decoded, err := webp.Decode(bytes.NewReader(still))
	if err != nil {
		return nil, fmt.Errorf("WebP 首帧解码失败：%w", err)
	}
	b := decoded.Bounds()
	if f.x == 0 && f.y == 0 && b.Dx() == info.width && b.Dy() == info.height {
		return decoded, nil
	}
	// The first frame may be a sub-rectangle of the canvas. Composite it over
	// the ANIM background color, mirroring what a viewer shows for frame 0.
	dst := image.NewNRGBA(image.Rect(0, 0, info.width, info.height))
	bg := color.NRGBA{
		R: info.background.R,
		G: info.background.G,
		B: info.background.B,
		A: 0xff,
	}
	draw.Draw(dst, dst.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	target := image.Rect(f.x, f.y, f.x+b.Dx(), f.y+b.Dy())
	mode := draw.Op(draw.Over)
	if f.noBlend {
		mode = draw.Src
	}
	draw.Draw(dst, target, decoded, b.Min, mode)
	return dst, nil
}

// makeThumbnail mirrors upstream: convert the first frame to RGB (dropping
// alpha), fit it inside 640x360 without upscaling (Pillow thumbnail semantics),
// and encode JPEG quality 85.
func makeThumbnail(src image.Image) ([]byte, error) {
	if src == nil {
		return nil, errors.New("封面图片为空")
	}
	b := src.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, errors.New("封面图片尺寸无效")
	}
	var fitSrc image.Image = src
	switch src.(type) {
	case *image.YCbCr, *image.Gray, *image.Gray16:
		// Always opaque by construction.
	default:
		if !imageIsOpaque(src) {
			fitSrc = toOpaqueRGB(src)
		}
	}
	fit := imaging.Fit(fitSrc, thumbnailWidth, thumbnailHeight, imaging.Lanczos)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, fit, &jpeg.Options{Quality: thumbnailJPEGQuality}); err != nil {
		return nil, fmt.Errorf("生成历史缩略图失败: %w", err)
	}
	return buf.Bytes(), nil
}

// opaqueImage is implemented by the standard image types that can report
// opacity without scanning pixels. (Go 1.27's package-level image.Opaque is a
// uniform image value rather than the old helper function, so this package
// carries its own check.)
type opaqueImage interface {
	Opaque() bool
}

func imageIsOpaque(img image.Image) bool {
	if o, ok := img.(opaqueImage); ok {
		return o.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}

// toOpaqueRGB copies src into an opaque NRGBA image, ignoring alpha. This
// matches Pillow's image.convert("RGB") step (alpha is dropped rather than
// composited) for the formats Pillow handles this way. NRGBA sources keep
// their straight RGB values; premultiplied RGBA sources are un-premultiplied.
func toOpaqueRGB(src image.Image) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	switch s := src.(type) {
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			si := y * s.Stride
			di := y * dst.Stride
			for x := 0; x < w; x++ {
				dst.Pix[di] = s.Pix[si]
				dst.Pix[di+1] = s.Pix[si+1]
				dst.Pix[di+2] = s.Pix[si+2]
				dst.Pix[di+3] = 0xff
				si += 4
				di += 4
			}
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			si := y * s.Stride
			di := y * dst.Stride
			for x := 0; x < w; x++ {
				a := s.Pix[si+3]
				switch a {
				case 0:
					dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2] = 0, 0, 0
				case 0xff:
					dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2] = s.Pix[si], s.Pix[si+1], s.Pix[si+2]
				default:
					aa := uint32(a)
					dst.Pix[di] = uint8(uint32(s.Pix[si]) * 0xff / aa)
					dst.Pix[di+1] = uint8(uint32(s.Pix[si+1]) * 0xff / aa)
					dst.Pix[di+2] = uint8(uint32(s.Pix[si+2]) * 0xff / aa)
				}
				dst.Pix[di+3] = 0xff
				si += 4
				di += 4
			}
		}
	case *image.Paletted:
		palette := make([]color.NRGBA, len(s.Palette))
		for i, c := range s.Palette {
			palette[i] = color.NRGBAModel.Convert(c).(color.NRGBA)
		}
		for y := 0; y < h; y++ {
			si := y * s.Stride
			di := y * dst.Stride
			for x := 0; x < w; x++ {
				idx := int(s.Pix[si])
				if idx < len(palette) {
					c := palette[idx]
					dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2] = c.R, c.G, c.B
				}
				dst.Pix[di+3] = 0xff
				si++
				di += 4
			}
		}
	default:
		for y := 0; y < h; y++ {
			di := y * dst.Stride
			for x := 0; x < w; x++ {
				c := color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				dst.Pix[di] = c.R
				dst.Pix[di+1] = c.G
				dst.Pix[di+2] = c.B
				dst.Pix[di+3] = 0xff
				di += 4
			}
		}
	}
	return dst
}
