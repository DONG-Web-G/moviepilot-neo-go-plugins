package encoding

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
)

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// --------------------------------------------------------------------------
// WebP
// --------------------------------------------------------------------------

type webpAnmfInfo struct {
	x, y          int
	width, height int
	imageFourCC   string // "VP8 " or "VP8L"
}

type webpCheckInfo struct {
	width, height int
	hasVP8X       bool
	animFlag      bool
	hasANIM       bool
	anmfs         []webpAnmfInfo
	stillFourCC   string
	stillPayload  []byte
}

func uint24LE(b []byte) int {
	return int(b[0]) | int(b[1])<<8 | int(b[2])<<16
}

// parseWebPForValidation walks the RIFF container and collects everything
// needed to validate an animated (or, for all-identical input, static) WebP
// output without decoding pixels.
func parseWebPForValidation(data []byte) (*webpCheckInfo, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, errors.New("编码结果不是 WebP 动图")
	}
	riffSize := int64(binary.LittleEndian.Uint32(data[4:8]))
	end := int64(8) + riffSize
	if riffSize < 4 || end > int64(len(data)) {
		return nil, errors.New("WebP 编码结果损坏：容器长度无效")
	}
	info := &webpCheckInfo{}
	offset := int64(12)
	for offset+8 <= end {
		fourcc := string(data[offset : offset+4])
		size := int64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		payloadStart := offset + 8
		payloadEnd := payloadStart + size
		if size < 0 || payloadEnd > end {
			return nil, errors.New("WebP 编码结果损坏：数据块被截断")
		}
		payload := data[payloadStart:payloadEnd]
		switch fourcc {
		case "VP8X":
			if len(payload) != 10 {
				return nil, errors.New("WebP 编码结果损坏：VP8X 块长度无效")
			}
			info.hasVP8X = true
			info.animFlag = payload[0]&0x02 != 0
			info.width = 1 + (int(payload[4]) | int(payload[5])<<8 | int(payload[6])<<16)
			info.height = 1 + (int(payload[7]) | int(payload[8])<<8 | int(payload[9])<<16)
		case "ANIM":
			if len(payload) < 6 {
				return nil, errors.New("WebP 编码结果损坏：ANIM 块长度无效")
			}
			info.hasANIM = true
		case "ANMF":
			frame, err := parseWebPAnmfForValidation(payload)
			if err != nil {
				return nil, err
			}
			info.anmfs = append(info.anmfs, frame)
		case "VP8 ", "VP8L":
			if info.stillFourCC == "" {
				info.stillFourCC = fourcc
				info.stillPayload = payload
			}
		}
		offset = payloadEnd + (size & 1)
	}
	return info, nil
}

// parseWebPAnmfForValidation checks one ANMF payload: 16-byte frame header plus
// ALPH/VP8/VP8L sub-chunks, with at least one image sub-chunk.
func parseWebPAnmfForValidation(payload []byte) (webpAnmfInfo, error) {
	if len(payload) < 16 {
		return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 帧头被截断")
	}
	frame := webpAnmfInfo{
		x:      2 * uint24LE(payload[0:3]),
		y:      2 * uint24LE(payload[3:6]),
		width:  1 + uint24LE(payload[6:9]),
		height: 1 + uint24LE(payload[9:12]),
	}
	rest := payload[16:]
	offset := 0
	alphaSeen := false
	for offset < len(rest) {
		if offset+8 > len(rest) {
			return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 子块被截断")
		}
		fourcc := string(rest[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(rest[offset+4 : offset+8]))
		if size < 0 || offset+8+size > len(rest) {
			return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 子块长度无效")
		}
		switch fourcc {
		case "ALPH":
			if alphaSeen || frame.imageFourCC != "" {
				return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 的 ALPH 块顺序无效")
			}
			alphaSeen = true
		case "VP8 ", "VP8L":
			if frame.imageFourCC != "" {
				return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 包含多个图像块")
			}
			frame.imageFourCC = fourcc
		default:
			return webpAnmfInfo{}, fmt.Errorf("WebP 编码结果损坏：ANMF 包含不支持的子块 %q", fourcc)
		}
		offset += 8 + size
		if size&1 != 0 && offset < len(rest) {
			offset++
		}
	}
	if frame.imageFourCC == "" {
		return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 缺少图像数据")
	}
	if alphaSeen && frame.imageFourCC != "VP8 " {
		return webpAnmfInfo{}, errors.New("WebP 编码结果损坏：ANMF 的 ALPH 块只能与 VP8 配合")
	}
	return frame, nil
}

func webpStillDimensions(fourcc string, payload []byte) (int, int, error) {
	switch fourcc {
	case "VP8 ":
		if len(payload) < 10 {
			return 0, 0, errors.New("VP8 数据被截断")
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
	case "VP8L":
		if len(payload) < 5 || payload[0] != 0x2f {
			return 0, 0, errors.New("VP8L 首帧签名无效")
		}
		bits := binary.LittleEndian.Uint32(payload[1:5])
		w := int(bits&0x3fff) + 1
		h := int((bits>>14)&0x3fff) + 1
		return w, h, nil
	default:
		return 0, 0, errors.New("未知的 WebP 图像块")
	}
}

// validateWebPOutput verifies RIFF/WEBP, canvas dimensions, and the
// ANIM+ANMF animation structure. maxFrames is the input frame count (frames
// may be collapsed by encoders, but never increased). With identical input
// frames a still result is accepted, matching upstream's is_animated
// exception.
func validateWebPOutput(data []byte, width, height int, identical bool, maxFrames int) error {
	info, err := parseWebPForValidation(data)
	if err != nil {
		return err
	}
	if info.hasVP8X {
		if info.width != width || info.height != height {
			return fmt.Errorf("WebP 编码结果尺寸异常：%dx%d，期望 %dx%d", info.width, info.height, width, height)
		}
	}
	if info.stillFourCC != "" {
		sw, sh, dimErr := webpStillDimensions(info.stillFourCC, info.stillPayload)
		if dimErr != nil {
			return fmt.Errorf("WebP 编码结果损坏：%w", dimErr)
		}
		if sw != width || sh != height {
			return fmt.Errorf("WebP 编码结果尺寸异常：%dx%d，期望 %dx%d", sw, sh, width, height)
		}
	}
	animated := info.hasANIM || len(info.anmfs) > 0 || info.animFlag
	if animated {
		if !info.hasVP8X {
			return errors.New("WebP 编码结果损坏：缺少 VP8X 块")
		}
		if !info.hasANIM {
			return errors.New("WebP 编码结果缺少 ANIM 动画控制块")
		}
		if len(info.anmfs) == 0 {
			return errors.New("WebP 编码结果不包含 ANMF 动画帧")
		}
		if len(info.anmfs) > maxFrames {
			return fmt.Errorf("WebP 编码结果帧数异常：%d 帧，超过输入帧数 %d", len(info.anmfs), maxFrames)
		}
		for i, frame := range info.anmfs {
			if frame.width <= 0 || frame.height <= 0 || frame.x < 0 || frame.y < 0 ||
				frame.x+frame.width > width || frame.y+frame.height > height {
				return fmt.Errorf("WebP 编码结果第 %d 帧超出画布", i)
			}
		}
		if !identical && len(info.anmfs) < 2 {
			return errors.New("编码结果不是完整动图")
		}
		return nil
	}
	if info.stillFourCC == "" {
		return errors.New("WebP 编码结果缺少图像数据")
	}
	if !identical {
		return errors.New("编码结果不是完整动图")
	}
	return nil
}

// --------------------------------------------------------------------------
// APNG
// --------------------------------------------------------------------------

type apngFrameControl struct {
	width, height int
	x, y          int
}

// validateAPNGOutput verifies the PNG signature/IHDR, that the default image
// decodes via image/png, and the acTL/fcTL animation structure. maxFrames is
// the input frame count; frame counts may shrink but never grow.
func validateAPNGOutput(data []byte, width, height int, identical bool, maxFrames int) error {
	if !bytes.HasPrefix(data, pngSignature) {
		return errors.New("编码结果不是 PNG 动图")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("APNG 编码结果损坏：%w", err)
	}
	if cfg.Width != width || cfg.Height != height {
		return fmt.Errorf("APNG 编码结果尺寸异常：%dx%d，期望 %dx%d", cfg.Width, cfg.Height, width, height)
	}
	// Decode the default image (IDAT). This makes sure the result is a valid
	// PNG even though Go's standard library cannot decode APNG animation
	// frames; the animation structure is checked chunk-by-chunk below.
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return fmt.Errorf("APNG 编码结果损坏：无法解码默认图像：%w", err)
	}

	var (
		acTLSeen   bool
		acTLFrames uint32
		fcTLs      []apngFrameControl
		iendSeen   bool
	)
	offset := len(pngSignature)
	for offset+8 <= len(data) {
		length := int64(binary.BigEndian.Uint32(data[offset : offset+4]))
		chunkType := string(data[offset+4 : offset+8])
		end := int64(offset) + 8 + length + 4
		if length < 0 || end > int64(len(data)) {
			return errors.New("APNG 编码结果损坏：数据块被截断")
		}
		payload := data[offset+8 : offset+8+int(length)]
		switch chunkType {
		case "acTL":
			if acTLSeen {
				return errors.New("APNG 编码结果损坏：重复的 acTL 块")
			}
			if len(payload) != 8 {
				return errors.New("APNG 编码结果损坏：acTL 块长度无效")
			}
			acTLSeen = true
			acTLFrames = binary.BigEndian.Uint32(payload[0:4])
		case "fcTL":
			if len(payload) != 26 {
				return errors.New("APNG 编码结果损坏：fcTL 块长度无效")
			}
			frame := apngFrameControl{
				width:  int(binary.BigEndian.Uint32(payload[4:8])),
				height: int(binary.BigEndian.Uint32(payload[8:12])),
				x:      int(binary.BigEndian.Uint32(payload[12:16])),
				y:      int(binary.BigEndian.Uint32(payload[16:20])),
			}
			if frame.width <= 0 || frame.height <= 0 || frame.x < 0 || frame.y < 0 ||
				frame.x+frame.width > width || frame.y+frame.height > height {
				return fmt.Errorf("APNG 编码结果第 %d 帧区域超出画布", len(fcTLs))
			}
			fcTLs = append(fcTLs, frame)
		case "IEND":
			iendSeen = true
		}
		offset = int(end)
		if chunkType == "IEND" {
			break
		}
	}
	if !iendSeen {
		return errors.New("APNG 编码结果损坏：缺少 IEND 块")
	}
	if !acTLSeen {
		if !identical {
			return errors.New("APNG 编码结果缺少 acTL 动画控制块")
		}
		return nil
	}
	if acTLFrames == 0 {
		return errors.New("APNG 编码结果损坏：acTL 帧数为 0")
	}
	if len(fcTLs) == 0 {
		return errors.New("APNG 编码结果缺少 fcTL 动画帧控制块")
	}
	if !identical && (acTLFrames < 2 || len(fcTLs) < 2) {
		return errors.New("编码结果不是完整动图")
	}
	if int(acTLFrames) > maxFrames || len(fcTLs) > maxFrames {
		return fmt.Errorf("APNG 编码结果帧数异常：acTL=%d fcTL=%d，超过输入帧数 %d", acTLFrames, len(fcTLs), maxFrames)
	}
	return nil
}
