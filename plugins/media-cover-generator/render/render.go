package render

import (
	"context"
	"errors"
	"image"
	"image/color"
	"math"
)

// RenderStatic renders one cover from sources. Images that fail to decode are
// skipped, matching upstream's _open_images. Animation fields are ignored.
func (r *Renderer) RenderStatic(sources [][]byte) (image.Image, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	images := decodeSources(sources)
	if len(images) == 0 {
		return nil, errors.New("没有可用于生成封面的 Emby 图片")
	}
	accent := accentColor(images[0], r.opts.BackgroundColor)
	canvas := r.layoutStatic(images, accent)
	title := r.opts.Title
	if title == "" {
		title = "MEDIA LIBRARY"
	}
	itemCount := r.opts.ItemCount
	if itemCount < 0 {
		itemCount = 0
	}
	if err := r.drawCopy(canvas, title, r.opts.Subtitle, itemCount, r.opts, accent); err != nil {
		return nil, err
	}
	return canvas, nil
}

// RenderAnimated streams animation frames through emit without retaining the
// whole sequence. The style mapping follows upstream _animation_frames:
// diagonal scrolls the poster wall, wedge dissolves per-photo layouts, and
// every other style uses the filmstrip key-frame dissolve. The caller encodes
// the frames (AnimationFormat/AnimationColors are informational here).
func (r *Renderer) RenderAnimated(ctx context.Context, sources [][]byte, emit func(index int, frame image.Image) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if emit == nil {
		return errors.New("动画帧回调不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	images := decodeSources(sources)
	if len(images) == 0 {
		return errors.New("没有可用于生成动态封面的媒体图片")
	}
	accent := accentColor(images[0], r.opts.BackgroundColor)
	count := r.FrameCount()
	width, height := r.opts.Width, r.opts.Height

	// Upstream contains every source into (width, height*2) before building
	// animation key frames.
	constrained := make([]*image.NRGBA, len(images))
	for index, img := range images {
		constrained[index] = asNRGBA(containImage(img, width, height*2))
	}

	switch r.opts.Style {
	case StyleDiagonal:
		background := paperBackground(constrained[0], r.opts, accent)
		tiles := r.wallTiles(constrained)
		lettering, err := r.animationLettering(accent)
		if err != nil {
			return err
		}
		for index := 0; index < count; index++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			phase := float64(index) / float64(count)
			frame := r.designedLayout(constrained, accent, &phase, background, tiles)
			imageDrawOver(frame, frame.Bounds(), lettering, image.Point{})
			if err := emit(index, frame); err != nil {
				return err
			}
		}
		return nil

	case StyleWedge:
		total := min(len(constrained), 6)
		lettering, err := r.animationLettering(accent)
		if err != nil {
			return err
		}
		key := func(index int) (*image.RGBA, error) {
			photo := constrained[index%total]
			color := accentColor(photo, r.opts.BackgroundColor)
			return r.designedLayout([]*image.NRGBA{photo}, color, nil, nil, nil), nil
		}
		return r.dissolveFrames(ctx, key, total, count, 0.55, 0.45, lettering, emit)

	default:
		// Upstream builds filmstrip key frames and dissolves them. The key
		// frames already carry the typography; style is replaced by filmstrip
		// for the copy layout.
		total := min(len(constrained), 6)
		filmOptions := r.opts
		filmOptions.Style = StyleFilmstrip
		key := func(index int) (*image.RGBA, error) {
			offset := index % total
			reordered := make([]*image.NRGBA, 0, len(constrained))
			reordered = append(reordered, constrained[offset:]...)
			reordered = append(reordered, constrained[:offset]...)
			frame := r.filmstrip(reordered, accent)
			if err := r.drawCopy(frame, r.opts.Title, r.opts.Subtitle, r.opts.ItemCount, filmOptions, accent); err != nil {
				return nil, err
			}
			return frame, nil
		}
		return r.dissolveFrames(ctx, key, total, count, 0.35, 0.65, nil, emit)
	}
}

func (r *Renderer) animationLettering(accent rgbColor) (*image.RGBA, error) {
	layer := image.NewRGBA(image.Rect(0, 0, r.opts.Width, r.opts.Height))
	if err := r.drawCopy(layer, r.opts.Title, r.opts.Subtitle, r.opts.ItemCount, r.opts, accent); err != nil {
		return nil, err
	}
	return layer, nil
}

type frameKey func(index int) (*image.RGBA, error)

// dissolveFrames ports _dissolve_frames: only adjacent key frames are kept,
// hold/transition timing is smoothstepped, and each emitted frame is fresh.
func (r *Renderer) dissolveFrames(ctx context.Context, key frameKey, total, count int, hold, transition float64, lettering *image.RGBA, emit func(int, image.Image) error) error {
	if count <= 0 || total <= 0 {
		return nil
	}
	previous := 0
	left, err := key(0)
	if err != nil {
		return err
	}
	right, err := key(1)
	if err != nil {
		return err
	}
	for index := 0; index < count; index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		position := float64(index) * float64(total) / float64(count)
		segment := int(position)
		if segment != previous {
			if previous == segment-1 {
				left = right
			} else {
				left, err = key(segment)
				if err != nil {
					return err
				}
			}
			right, err = key(segment + 1)
			if err != nil {
				return err
			}
			previous = segment
		}
		fraction := (position - math.Floor(position) - hold) / transition
		if fraction < 0 {
			fraction = 0
		}
		if fraction > 1 {
			fraction = 1
		}
		blend := fraction * fraction * (3 - 2*fraction)
		frame := blendRGBA(left, right, blend)
		if lettering != nil {
			imageDrawOver(frame, frame.Bounds(), lettering, image.Point{})
		}
		if err := emit(index, frame); err != nil {
			return err
		}
	}
	return nil
}

func blendRGBA(left, right *image.RGBA, alpha float64) *image.RGBA {
	if alpha <= 0 {
		return cloneRGBA(left)
	}
	if alpha >= 1 {
		return cloneRGBA(right)
	}
	if left.Bounds() != right.Bounds() {
		// Defensive: callers always use equal-size canvases, but don't panic on
		// unexpectedly malformed inputs.
		size := left.Bounds().Size()
		if right.Bounds().Dx() < size.X {
			size.X = right.Bounds().Dx()
		}
		if right.Bounds().Dy() < size.Y {
			size.Y = right.Bounds().Dy()
		}
		out := image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
		for y := 0; y < size.Y; y++ {
			for x := 0; x < size.X; x++ {
				out.SetRGBA(x, y, blendPixel(left.RGBAAt(x, y), right.RGBAAt(x, y), alpha))
			}
		}
		return out
	}
	bounds := left.Bounds()
	out := image.NewRGBA(bounds)
	inv := 1 - alpha
	for index := 0; index < len(left.Pix) && index < len(out.Pix); index++ {
		// Both frames are opaque; blending the RGBA word-wise is equivalent to
		// blending straight RGB when alpha is 255, and still handles any alpha
		// introduced by future frame producers.
		out.Pix[index] = uint8(pyRound(float64(left.Pix[index])*inv + float64(right.Pix[index])*alpha))
	}
	return out
}

func blendPixel(left, right color.RGBA, alpha float64) color.RGBA {
	inv := 1 - alpha
	return color.RGBA{
		R: uint8(pyRound(float64(left.R)*inv + float64(right.R)*alpha)),
		G: uint8(pyRound(float64(left.G)*inv + float64(right.G)*alpha)),
		B: uint8(pyRound(float64(left.B)*inv + float64(right.B)*alpha)),
		A: uint8(pyRound(float64(left.A)*inv + float64(right.A)*alpha)),
	}
}
