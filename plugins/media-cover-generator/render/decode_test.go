package render

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"testing"
)

func testRGBAImage() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	colors := []color.NRGBA{
		{R: 255, A: 255}, {G: 255, A: 255}, {B: 255, A: 255},
		{R: 255, G: 255, A: 255}, {R: 128, G: 64, B: 32, A: 255}, {A: 255},
	}
	for index, c := range colors {
		img.SetNRGBA(index%3, index/3, c)
	}
	return img
}

func TestDecodeJPEGPNGGIF(t *testing.T) {
	original := testRGBAImage()

	var pngBuffer bytes.Buffer
	if err := png.Encode(&pngBuffer, original); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	var gifBuffer bytes.Buffer
	paletted := image.NewPaletted(original.Bounds(), color.Palette{
		color.NRGBA{R: 255, A: 255},
		color.NRGBA{G: 255, A: 255},
		color.NRGBA{B: 255, A: 255},
		color.NRGBA{R: 255, G: 255, A: 255},
		color.NRGBA{R: 128, G: 64, B: 32, A: 255},
		color.NRGBA{A: 255},
	})
	for index := 0; index < len(paletted.Pix); index++ {
		paletted.Pix[index] = uint8(index % 6)
	}
	if err := gif.Encode(&gifBuffer, paletted, nil); err != nil {
		t.Fatalf("encode GIF: %v", err)
	}
	var jpegBuffer bytes.Buffer
	if err := jpeg.Encode(&jpegBuffer, original, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}

	for name, data := range map[string][]byte{
		"jpeg": jpegBuffer.Bytes(),
		"png":  pngBuffer.Bytes(),
		"gif":  gifBuffer.Bytes(),
	} {
		decoded, err := decodeSource(data)
		if err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		if decoded.Bounds().Dx() != 3 || decoded.Bounds().Dy() != 2 {
			t.Fatalf("decode %s size = %v, want 3x2", name, decoded.Bounds().Size())
		}
		for y := 0; y < 2; y++ {
			for x := 0; x < 3; x++ {
				if alpha := decoded.NRGBAAt(x, y).A; alpha != 255 {
					t.Fatalf("decode %s dropped alpha incorrectly at (%d,%d): %d", name, x, y, alpha)
				}
			}
		}
	}
}

func TestDecodeDropsAlphaWithoutMatte(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{G: 255, A: 0}) // colour with zero alpha
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	decoded, err := decodeSource(buffer.Bytes())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := decoded.NRGBAAt(1, 0); got.A != 255 || got.G != 255 {
		t.Fatalf("transparent green became %#v; want alpha dropped while keeping RGB", got)
	}
}

func TestDecodeWebP(t *testing.T) {
	// Tiny fixture copied from golang.org/x/image@v0.49.0/testdata/
	// gopher-doc.1bpp.lossless.webp (BSD-3-Clause, The Go Authors); only used to
	// prove the WebP decoder is registered and reachable through decodeSource.
	data, err := os.ReadFile("testdata/webp-fixture.webp")
	if err != nil {
		t.Fatalf("read WebP fixture: %v", err)
	}
	decoded, err := decodeSource(data)
	if err != nil {
		t.Fatalf("decode WebP: %v", err)
	}
	if decoded.Bounds().Dx() == 0 || decoded.Bounds().Dy() == 0 {
		t.Fatalf("WebP decoded to empty bounds %v", decoded.Bounds())
	}
	requireVaried(t, decoded)
}

func TestDecodeInvalidData(t *testing.T) {
	if _, err := decodeSource(nil); err == nil {
		t.Fatal("decodeSource(nil) succeeded")
	}
	if _, err := decodeSource([]byte("not an image")); err == nil {
		t.Fatal("decodeSource(garbage) succeeded")
	}
	valid, err := os.ReadFile("testdata/webp-fixture.webp")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	images := decodeSources([][]byte{[]byte("broken"), valid})
	if len(images) != 1 {
		t.Fatalf("decodeSources kept %d valid images, want 1", len(images))
	}
}

func TestEXIFOrientation(t *testing.T) {
	original := image.NewNRGBA(image.Rect(0, 0, 32, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 32; x++ {
			if x < 16 {
				original.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
			} else {
				original.SetNRGBA(x, y, color.NRGBA{B: 255, A: 255})
			}
		}
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, original, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}
	oriented := injectEXIFOrientation(buffer.Bytes(), 6)
	decoded, err := decodeSource(oriented)
	if err != nil {
		t.Fatalf("decode EXIF-oriented JPEG: %v", err)
	}
	if decoded.Bounds().Dx() != 16 || decoded.Bounds().Dy() != 32 {
		t.Fatalf("EXIF orientation 6 decoded to %v, want 16x32", decoded.Bounds().Size())
	}
	top := decoded.NRGBAAt(8, 8)
	bottom := decoded.NRGBAAt(8, 24)
	if top.R <= top.B {
		t.Fatalf("rotated top pixel is not red-dominant: %#v", top)
	}
	if bottom.B <= bottom.R {
		t.Fatalf("rotated bottom pixel is not blue-dominant: %#v", bottom)
	}
}

// injectEXIFOrientation inserts a minimal little-endian EXIF APP1 segment
// with a single Orientation tag. It lets the test exercise imaging's
// AutoOrientation path without external fixtures.
func injectEXIFOrientation(jpegBytes []byte, orientation uint16) []byte {
	tiff := []byte{
		'I', 'I', // little endian
		42, 0, // magic
		8, 0, 0, 0, // IFD0 offset
		1, 0, // one entry
		0x12, 0x01, // Orientation tag
		3, 0, // SHORT
		1, 0, 0, 0, // count
		byte(orientation), byte(orientation >> 8), 0, 0,
		0, 0, 0, 0, // no next IFD
	}
	data := append([]byte("Exif\x00\x00"), tiff...)
	length := len(data) + 2
	app1 := []byte{0xff, 0xe1, byte(length >> 8), byte(length)}
	out := make([]byte, 0, len(jpegBytes)+len(app1)+len(data))
	out = append(out, jpegBytes[:2]...)
	out = append(out, app1...)
	out = append(out, data...)
	out = append(out, jpegBytes[2:]...)
	return out
}
