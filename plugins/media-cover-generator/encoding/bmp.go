package encoding

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
)

const bmpHeaderSize = 54

// writeBMP24 writes an uncompressed 24-bit BI_RGB BMP (bottom-up BGR rows,
// 4-byte padded scanlines). Upstream's Pillow save("RGB") writes the same
// layout; ffmpeg's image2 demuxer reads it directly.
func writeBMP24(path string, width, height int, rgb []byte) error {
	if width <= 0 || height <= 0 {
		return errors.New("BMP 帧尺寸无效")
	}
	if len(rgb) != width*height*3 {
		return errors.New("BMP 帧像素数据长度无效")
	}
	rowSize := (width*3 + 3) &^ 3
	dataSize := rowSize * height
	fileSize := bmpHeaderSize + dataSize
	if int64(fileSize) > int64(^uint32(0)) {
		return errors.New("BMP 帧过大")
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()
	w := bufio.NewWriterSize(f, 1<<20)

	header := make([]byte, bmpHeaderSize)
	header[0], header[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(header[2:6], uint32(fileSize))
	binary.LittleEndian.PutUint32(header[10:14], bmpHeaderSize) // pixel data offset
	binary.LittleEndian.PutUint32(header[14:18], 40)            // BITMAPINFOHEADER size
	binary.LittleEndian.PutUint32(header[18:22], uint32(int32(width)))
	binary.LittleEndian.PutUint32(header[22:26], uint32(int32(height))) // positive = bottom-up
	binary.LittleEndian.PutUint16(header[26:28], 1)                     // planes
	binary.LittleEndian.PutUint16(header[28:30], 24)                    // bits per pixel
	binary.LittleEndian.PutUint32(header[30:34], 0)                     // BI_RGB (uncompressed)
	binary.LittleEndian.PutUint32(header[34:38], uint32(dataSize))
	binary.LittleEndian.PutUint32(header[38:42], 2835) // 72 DPI
	binary.LittleEndian.PutUint32(header[42:46], 2835)
	if _, err := w.Write(header); err != nil {
		return err
	}

	row := make([]byte, rowSize)
	for y := height - 1; y >= 0; y-- {
		src := rgb[y*width*3 : (y+1)*width*3]
		for x := 0; x < width; x++ {
			row[x*3] = src[x*3+2]
			row[x*3+1] = src[x*3+1]
			row[x*3+2] = src[x*3]
		}
		for i := width * 3; i < rowSize; i++ {
			row[i] = 0
		}
		if _, err := w.Write(row); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	closed = true
	return nil
}

// frameToRGB converts an emitted frame to tightly packed top-down RGB (the
// layout upstream hashes and Pillow's convert("RGB") produces). Alpha is
// dropped: NRGBA sources keep their straight RGB values, premultiplied RGBA
// sources are un-premultiplied, and paletted sources use their palette colors.
func frameToRGB(img image.Image, width, height int, dst []byte) error {
	if img == nil {
		return errors.New("动画帧为空")
	}
	b := img.Bounds()
	if b.Dx() != width || b.Dy() != height {
		return fmt.Errorf("动画帧数量或尺寸异常：得到 %dx%d，期望 %dx%d", b.Dx(), b.Dy(), width, height)
	}
	if len(dst) != width*height*3 {
		return errors.New("动画帧 RGB 缓冲区长度无效")
	}
	switch s := img.(type) {
	case *image.NRGBA:
		for y := 0; y < height; y++ {
			si := y * s.Stride
			di := y * width * 3
			for x := 0; x < width; x++ {
				dst[di] = s.Pix[si]
				dst[di+1] = s.Pix[si+1]
				dst[di+2] = s.Pix[si+2]
				si += 4
				di += 3
			}
		}
	case *image.RGBA:
		for y := 0; y < height; y++ {
			si := y * s.Stride
			di := y * width * 3
			for x := 0; x < width; x++ {
				a := s.Pix[si+3]
				switch a {
				case 0:
					dst[di], dst[di+1], dst[di+2] = 0, 0, 0
				case 0xff:
					dst[di], dst[di+1], dst[di+2] = s.Pix[si], s.Pix[si+1], s.Pix[si+2]
				default:
					aa := uint32(a)
					dst[di] = uint8(uint32(s.Pix[si]) * 0xff / aa)
					dst[di+1] = uint8(uint32(s.Pix[si+1]) * 0xff / aa)
					dst[di+2] = uint8(uint32(s.Pix[si+2]) * 0xff / aa)
				}
				si += 4
				di += 3
			}
		}
	case *image.Paletted:
		palette := make([]color.NRGBA, len(s.Palette))
		for i, c := range s.Palette {
			palette[i] = color.NRGBAModel.Convert(c).(color.NRGBA)
		}
		for y := 0; y < height; y++ {
			si := y * s.Stride
			di := y * width * 3
			for x := 0; x < width; x++ {
				idx := int(s.Pix[si])
				if idx < len(palette) {
					c := palette[idx]
					dst[di], dst[di+1], dst[di+2] = c.R, c.G, c.B
				} else {
					dst[di], dst[di+1], dst[di+2] = 0, 0, 0
				}
				si++
				di += 3
			}
		}
	case *image.YCbCr:
		for y := 0; y < height; y++ {
			di := y * width * 3
			for x := 0; x < width; x++ {
				c := s.YCbCrAt(b.Min.X+x, b.Min.Y+y)
				r, g, bl := color.YCbCrToRGB(c.Y, c.Cb, c.Cr)
				dst[di], dst[di+1], dst[di+2] = r, g, bl
				di += 3
			}
		}
	case *image.Gray:
		for y := 0; y < height; y++ {
			di := y * width * 3
			for x := 0; x < width; x++ {
				v := s.GrayAt(b.Min.X+x, b.Min.Y+y).Y
				dst[di], dst[di+1], dst[di+2] = v, v, v
				di += 3
			}
		}
	default:
		for y := 0; y < height; y++ {
			di := y * width * 3
			for x := 0; x < width; x++ {
				c := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				dst[di], dst[di+1], dst[di+2] = c.R, c.G, c.B
				di += 3
			}
		}
	}
	return nil
}
