package encoding

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
)

var (
	gifSignature87 = []byte("GIF87a")
	gifSignature89 = []byte("GIF89a")
)

// gifFrameBlock describes one image block in a GIF, including the extension
// blocks (GCE, comments, ...) that precede it. start/end mirror upstream
// gif_frames.py: start is the end of the previous frame (or headerEnd for the
// first frame) and end is just after the image data sub-block terminator.
type gifFrameBlock struct {
	start, end int
	control    int // offset of the Graphic Control Extension (0x21 0xF9), -1 if none
	disposal   int
	delay      int
}

type gifStructure struct {
	headerEnd int
	frames    []gifFrameBlock
	// tail is the end of the last frame. Trailing extensions and the trailer
	// are preserved via data[tail:], exactly like upstream's `start` variable.
	tail int
}

// parseGIFStructure walks GIF blocks without decoding pixels. It is used for
// frame counting/validation and for coalescing identical display frames.
func parseGIFStructure(data []byte) (*gifStructure, error) {
	if len(data) < 13 || (!bytes.HasPrefix(data, gifSignature87) && !bytes.HasPrefix(data, gifSignature89)) {
		return nil, errors.New("GIF 签名无效")
	}
	headerEnd := 13
	if data[10]&0x80 != 0 {
		headerEnd += 3 * (1 << ((data[10] & 0x07) + 1))
	}
	if headerEnd > len(data) {
		return nil, errors.New("GIF 全局调色板被截断")
	}
	offset := headerEnd
	start := offset
	control := -1
	frames := make([]gifFrameBlock, 0, 4)
	for {
		if offset >= len(data) {
			return nil, errors.New("GIF 数据缺少结束块")
		}
		switch data[offset] {
		case 0x3b: // trailer
			return &gifStructure{headerEnd: headerEnd, frames: frames, tail: start}, nil
		case 0x21: // extension: label + sub-blocks
			if offset+2 > len(data) {
				return nil, errors.New("GIF 扩展块被截断")
			}
			if data[offset+1] == 0xf9 {
				control = offset
			}
			next, err := skipGIFSubBlocks(data, offset+2)
			if err != nil {
				return nil, err
			}
			offset = next
		case 0x2c: // image descriptor
			if offset+10 > len(data) {
				return nil, errors.New("GIF 图像描述符被截断")
			}
			packed := data[offset+9]
			next := offset + 10
			if packed&0x80 != 0 {
				next += 3 * (1 << ((packed & 0x07) + 1))
			}
			if next >= len(data) {
				return nil, errors.New("GIF 局部调色板或图像数据被截断")
			}
			next++ // LZW minimum code size
			next, err := skipGIFSubBlocks(data, next)
			if err != nil {
				return nil, err
			}
			block := gifFrameBlock{start: start, end: next, control: control, disposal: 3, delay: 0}
			if control >= 0 && control+6 <= len(data) {
				block.disposal = int((data[control+3] >> 2) & 0x07)
				block.delay = int(binary.LittleEndian.Uint16(data[control+4 : control+6]))
			}
			frames = append(frames, block)
			offset = next
			start = next
			control = -1
		default:
			return nil, errors.New("GIF 数据块无效")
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

// decodeGIFFrame decodes a single frame from the already-parsed GIF by building
// a tiny standalone GIF (original header + that frame's block + trailer). It
// keeps memory bounded to one frame (unlike gif.DecodeAll on a 500-frame
// animation) and lets validation decode every frame independently.
func decodeGIFFrame(data []byte, structure *gifStructure, index int) (image.Image, error) {
	frame := structure.frames[index]
	mini := make([]byte, 0, structure.headerEnd+(frame.end-frame.start)+1)
	mini = append(mini, data[:structure.headerEnd]...)
	mini = append(mini, data[frame.start:frame.end]...)
	mini = append(mini, 0x3b)
	return gif.Decode(bytes.NewReader(mini))
}

// validateGIFOutput checks the GIF structure using image/gif (decode config,
// then each frame individually) and verifies canvas size and frame count.
// minFrames is 2 for non-identical input (the result must be a real animation)
// and 1 for identical input or after frame coalescing; maxFrames is the number
// of frames that were fed to the encoder.
func validateGIFOutput(data []byte, width, height, minFrames, maxFrames int) error {
	if !bytes.HasPrefix(data, gifSignature87) && !bytes.HasPrefix(data, gifSignature89) {
		return errors.New("编码结果不是 GIF 动图")
	}
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("GIF 编码结果损坏：%w", err)
	}
	if cfg.Width != width || cfg.Height != height {
		return fmt.Errorf("GIF 编码结果尺寸异常：%dx%d，期望 %dx%d", cfg.Width, cfg.Height, width, height)
	}
	structure, err := parseGIFStructure(data)
	if err != nil {
		return fmt.Errorf("GIF 编码结果损坏：%w", err)
	}
	count := len(structure.frames)
	if count < minFrames {
		return errors.New("编码结果不是完整动图")
	}
	if count > maxFrames {
		return fmt.Errorf("GIF 编码结果帧数异常：%d 帧，超过输入帧数 %d", count, maxFrames)
	}
	canvas := image.Rect(0, 0, width, height)
	for i := range structure.frames {
		frame, err := decodeGIFFrame(data, structure, i)
		if err != nil {
			return fmt.Errorf("GIF 编码结果第 %d 帧损坏：%w", i, err)
		}
		if !frame.Bounds().In(canvas) {
			return fmt.Errorf("GIF 编码结果第 %d 帧超出画布", i)
		}
	}
	return nil
}

// mergeIdenticalGIFFrames coalesces consecutive identical display frames while
// preserving palette contents and total delay, mirroring upstream
// gif_frames.py. Only frames whose disposal methods are 0/1 (both current and
// previous kept frame) are merged; delays are accumulated in the kept frame's
// GCE and capped at 65535.
func mergeIdenticalGIFFrames(data []byte) ([]byte, error) {
	structure, err := parseGIFStructure(data)
	if err != nil {
		return nil, err
	}
	if len(structure.frames) < 2 {
		return data, nil
	}
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	canvas := image.NewNRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))

	kept := make([][]byte, 0, len(structure.frames))
	var (
		previousDigest  [sha256.Size]byte
		havePrevious    bool
		lastDisposal    = 3
		lastDelayOffset = -1
	)

	for i := range structure.frames {
		frameInfo := structure.frames[i]
		frame, err := decodeGIFFrame(data, structure, i)
		if err != nil {
			return nil, fmt.Errorf("第 %d 帧解码失败: %w", i, err)
		}
		var restore []byte
		if frameInfo.disposal == 3 {
			restore = append([]byte(nil), canvas.Pix...)
		}
		draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)
		digest := sha256.Sum256(canvas.Pix)

		merge := false
		oldDelay := 0
		if havePrevious && digest == previousDigest &&
			frameInfo.disposal <= 1 && lastDisposal <= 1 &&
			lastDelayOffset >= 0 && len(kept) > 0 &&
			lastDelayOffset+2 <= len(kept[len(kept)-1]) {
			oldDelay = int(binary.LittleEndian.Uint16(kept[len(kept)-1][lastDelayOffset : lastDelayOffset+2]))
			if oldDelay+frameInfo.delay <= 65535 {
				merge = true
			}
		}
		if merge {
			binary.LittleEndian.PutUint16(
				kept[len(kept)-1][lastDelayOffset:lastDelayOffset+2],
				uint16(oldDelay+frameInfo.delay),
			)
		} else {
			block := append([]byte(nil), data[frameInfo.start:frameInfo.end]...)
			kept = append(kept, block)
			lastDisposal = frameInfo.disposal
			if frameInfo.control >= 0 {
				lastDelayOffset = frameInfo.control + 4 - frameInfo.start
			} else {
				lastDelayOffset = -1
			}
		}

		// Apply disposal before the next frame is composited.
		switch frameInfo.disposal {
		case 2: // restore to background
			fillTransparent(canvas, frame.Bounds())
		case 3: // restore to previous
			if restore != nil {
				copy(canvas.Pix, restore)
			}
		}
		previousDigest = digest
		havePrevious = true
	}

	out := make([]byte, 0, len(data))
	out = append(out, data[:structure.frames[0].start]...)
	for _, block := range kept {
		out = append(out, block...)
	}
	out = append(out, data[structure.tail:]...)
	return out, nil
}

func fillTransparent(img *image.NRGBA, rect image.Rectangle) {
	r := rect.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		offset := img.PixOffset(r.Min.X, y)
		for i := 0; i < r.Dx()*4; i++ {
			img.Pix[offset+i] = 0
		}
	}
}
