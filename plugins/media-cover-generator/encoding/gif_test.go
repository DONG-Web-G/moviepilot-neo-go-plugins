package encoding

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"strings"
	"testing"
)

type gifTestFrame struct {
	color    color.RGBA
	delay    int
	disposal byte
}

// buildGIFFixture encodes a GIF whose frames are full-canvas solid colors.
// Each frame carries its own one-color palette; gif.EncodeAll writes the GCE
// needed for delay/disposal handling.
func buildGIFFixture(t *testing.T, width, height int, frames []gifTestFrame) []byte {
	t.Helper()
	animation := &gif.GIF{
		LoopCount: 0,
		Config: image.Config{
			ColorModel: color.Palette{color.Black},
			Width:      width,
			Height:     height,
		},
	}
	for _, frame := range frames {
		disposal := frame.disposal
		if disposal == 0 {
			disposal = gif.DisposalNone
		}
		palette := color.Palette{color.RGBA{R: frame.color.R, G: frame.color.G, B: frame.color.B, A: 0xff}}
		img := image.NewPaletted(image.Rect(0, 0, width, height), palette)
		animation.Image = append(animation.Image, img)
		animation.Delay = append(animation.Delay, frame.delay)
		animation.Disposal = append(animation.Disposal, disposal)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, animation); err != nil {
		t.Fatalf("encode GIF fixture: %v", err)
	}
	return buf.Bytes()
}

func framePixel(t *testing.T, img image.Image, x, y int) color.RGBA {
	t.Helper()
	c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
	return c
}

func TestMergeIdenticalGIFFrames(t *testing.T) {
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}

	t.Run("four frames become two with summed delays", func(t *testing.T) {
		data := buildGIFFixture(t, 4, 2, []gifTestFrame{
			{red, 10, gif.DisposalNone},
			{red, 10, gif.DisposalNone},
			{blue, 10, gif.DisposalNone},
			{blue, 10, gif.DisposalNone},
		})
		if err := validateGIFOutput(data, 4, 2, 2, 4); err != nil {
			t.Fatalf("raw GIF should validate: %v", err)
		}
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if err := validateGIFOutput(merged, 4, 2, 1, 4); err != nil {
			t.Fatalf("merged GIF should validate: %v", err)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(merged))
		if err != nil {
			t.Fatalf("decode merged GIF: %v", err)
		}
		if len(decoded.Image) != 2 {
			t.Fatalf("merged frames = %d, want 2", len(decoded.Image))
		}
		if decoded.Delay[0] != 20 || decoded.Delay[1] != 20 {
			t.Fatalf("merged delays = %v, want [20 20]", decoded.Delay)
		}
		if got := framePixel(t, decoded.Image[0], 2, 1); got.R != 255 || got.G != 0 || got.B != 0 {
			t.Fatalf("frame 0 color = %+v, want red", got)
		}
		if got := framePixel(t, decoded.Image[1], 2, 1); got.B != 255 || got.R != 0 || got.G != 0 {
			t.Fatalf("frame 1 color = %+v, want blue", got)
		}
		if decoded.LoopCount != 0 {
			t.Fatalf("loop count = %d, want 0", decoded.LoopCount)
		}
	})

	t.Run("three identical frames accumulate delay", func(t *testing.T) {
		data := buildGIFFixture(t, 2, 2, []gifTestFrame{
			{red, 10, gif.DisposalNone},
			{red, 20, gif.DisposalNone},
			{red, 30, gif.DisposalNone},
		})
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(merged))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(decoded.Image) != 1 || decoded.Delay[0] != 60 {
			t.Fatalf("merged = %d frames delays %v, want 1 frame delay 60", len(decoded.Image), decoded.Delay)
		}
	})

	t.Run("non-adjacent equal frames are not merged", func(t *testing.T) {
		data := buildGIFFixture(t, 2, 2, []gifTestFrame{
			{red, 10, gif.DisposalNone},
			{blue, 10, gif.DisposalNone},
			{red, 10, gif.DisposalNone},
		})
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(merged))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(decoded.Image) != 3 {
			t.Fatalf("frames = %d, want 3 (no non-adjacent merge)", len(decoded.Image))
		}
	})

	t.Run("background disposal is never merged", func(t *testing.T) {
		data := buildGIFFixture(t, 2, 2, []gifTestFrame{
			{red, 10, gif.DisposalBackground},
			{red, 10, gif.DisposalBackground},
		})
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(merged))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(decoded.Image) != 2 {
			t.Fatalf("frames = %d, want 2 (disposal 2 must not merge)", len(decoded.Image))
		}
	})

	t.Run("delay overflow prevents merging", func(t *testing.T) {
		data := buildGIFFixture(t, 2, 2, []gifTestFrame{
			{red, 40000, gif.DisposalNone},
			{red, 40000, gif.DisposalNone},
		})
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(merged))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(decoded.Image) != 2 {
			t.Fatalf("frames = %d, want 2 (delay sum would overflow uint16)", len(decoded.Image))
		}
	})

	t.Run("single frame is returned unchanged", func(t *testing.T) {
		data := buildGIFFixture(t, 2, 2, []gifTestFrame{{red, 10, gif.DisposalNone}})
		merged, err := mergeIdenticalGIFFrames(data)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !bytes.Equal(merged, data) {
			t.Fatalf("single-frame GIF should be returned unchanged")
		}
	})
}

func TestValidateGIFOutput(t *testing.T) {
	red := color.RGBA{R: 255, G: 0, B: 0, A: 0xff}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 0xff}
	twoFrames := buildGIFFixture(t, 4, 2, []gifTestFrame{
		{red, 10, gif.DisposalNone}, {blue, 10, gif.DisposalNone},
	})
	if err := validateGIFOutput(twoFrames, 4, 2, 2, 2); err != nil {
		t.Fatalf("valid GIF rejected: %v", err)
	}
	if err := validateGIFOutput(twoFrames, 8, 4, 2, 2); err == nil || !strings.Contains(err.Error(), "尺寸") {
		t.Fatalf("wrong dimensions error = %v", err)
	}
	if err := validateGIFOutput(twoFrames, 4, 2, 2, 1); err == nil || !strings.Contains(err.Error(), "帧数") {
		t.Fatalf("too many frames error = %v", err)
	}
	oneFrame := buildGIFFixture(t, 4, 2, []gifTestFrame{{red, 10, gif.DisposalNone}})
	if err := validateGIFOutput(oneFrame, 4, 2, 2, 2); err == nil || !strings.Contains(err.Error(), "不是完整动图") {
		t.Fatalf("single-frame animation error = %v", err)
	}
	if err := validateGIFOutput(oneFrame, 4, 2, 1, 2); err != nil {
		t.Fatalf("single frame allowed when minFrames=1: %v", err)
	}
	if err := validateGIFOutput([]byte("not a gif"), 4, 2, 1, 2); err == nil {
		t.Fatalf("non-GIF should fail")
	}
	if err := validateGIFOutput(twoFrames[:len(twoFrames)/2], 4, 2, 1, 2); err == nil {
		t.Fatalf("truncated GIF should fail")
	}
}
