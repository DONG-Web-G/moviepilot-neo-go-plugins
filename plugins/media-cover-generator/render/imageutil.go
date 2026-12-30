package render

import (
	"bytes"
	"image"
	"image/color"
	stddraw "image/draw"
	"math"

	"github.com/disintegration/imaging"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	_ "golang.org/x/image/webp"
)

// imageStats are deliberately simple helpers shared by the renderer. All
// canvases are opaque *image.RGBA; straight-alpha cards/overlays are NRGBA and
// are composited with image/draw, which applies correct alpha blending.

func pyRound(value float64) int {
	// Python's round() on floats is round-half-to-even. Most values are far
	// from .5, but matching the half-way case avoids needless layout drift.
	return int(math.RoundToEven(value))
}

func newOpaqueCanvas(width, height int, fill rgbColor) *image.RGBA {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		row := img.Pix[y*img.Stride : y*img.Stride+width*4]
		for x := 0; x < width; x++ {
			row[x*4] = fill[0]
			row[x*4+1] = fill[1]
			row[x*4+2] = fill[2]
			row[x*4+3] = 255
		}
	}
	return img
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	out := image.NewRGBA(src.Bounds())
	for y := src.Bounds().Min.Y; y < src.Bounds().Max.Y; y++ {
		copy(out.Pix[out.PixOffset(src.Bounds().Min.X, y):out.PixOffset(src.Bounds().Min.X, y)+src.Bounds().Dx()*4],
			src.Pix[src.PixOffset(src.Bounds().Min.X, y):src.PixOffset(src.Bounds().Min.X, y)+src.Bounds().Dx()*4])
	}
	return out
}

func decodeSource(data []byte) (*image.NRGBA, error) {
	if len(data) == 0 {
		return nil, image.ErrFormat
	}
	decoded, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, err
	}
	// Upstream does ImageOps.exif_transpose(image).convert("RGB"): alpha is
	// dropped without compositing over a matte, preserving the stored RGB.
	normalized := imaging.Clone(decoded)
	for i := 3; i < len(normalized.Pix); i += 4 {
		normalized.Pix[i] = 255
	}
	return normalized, nil
}

func decodeSources(sources [][]byte) []*image.NRGBA {
	images := make([]*image.NRGBA, 0, len(sources))
	for _, source := range sources {
		img, err := decodeSource(source)
		if err != nil {
			continue
		}
		images = append(images, img)
	}
	return images
}

func asNRGBA(img image.Image) *image.NRGBA {
	if normalized, ok := img.(*image.NRGBA); ok {
		return normalized
	}
	return imaging.Clone(img)
}

func fitImage(img image.Image, width, height int) *image.NRGBA {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	// ImageOps.fit crops and fills the requested box; imaging.Fit is the
	// contain operation, so the matching helper is imaging.Fill with the
	// default centre anchor.
	return imaging.Fill(img, width, height, imaging.Center, imaging.Lanczos)
}

// containImage mirrors ImageOps.contain: preserve aspect ratio, never upscale.
func containImage(img image.Image, maxWidth, maxHeight int) image.Image {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if maxWidth < 1 {
		maxWidth = 1
	}
	if maxHeight < 1 {
		maxHeight = 1
	}
	if width <= maxWidth && height <= maxHeight {
		return img
	}
	ratio := math.Min(float64(maxWidth)/float64(width), float64(maxHeight)/float64(height))
	newWidth := int(math.Round(float64(width) * ratio))
	newHeight := int(math.Round(float64(height) * ratio))
	if newWidth < 1 {
		newWidth = 1
	}
	if newHeight < 1 {
		newHeight = 1
	}
	return imaging.Resize(img, newWidth, newHeight, imaging.Lanczos)
}

func pasteOver(dst *image.RGBA, src image.Image, at image.Point) {
	if dst == nil || src == nil {
		return
	}
	rect := image.Rect(at.X, at.Y, at.X+src.Bounds().Dx(), at.Y+src.Bounds().Dy())
	imageDrawOver(dst, rect, src, src.Bounds().Min)
}

func imageDrawOver(dst stddraw.Image, rect image.Rectangle, src image.Image, sp image.Point) {
	if rect.Empty() || src == nil {
		return
	}
	stddraw.Draw(dst, rect, src, sp, stddraw.Over)
}

func imageDrawSrc(dst stddraw.Image, rect image.Rectangle, src image.Image, sp image.Point) {
	if rect.Empty() || src == nil {
		return
	}
	stddraw.Draw(dst, rect, src, sp, stddraw.Src)
}

// roundedRectCoverage returns analytic anti-aliased coverage for a pixel
// centre against a rounded rectangle [x0,x1] x [y0,y1].
func roundedRectCoverage(px, py, x0, y0, x1, y1, radius float64) float64 {
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	limit := math.Min(x1-x0, y1-y0) / 2
	if radius < 0 {
		radius = 0
	}
	if radius > limit {
		radius = limit
	}
	cx := (x0 + x1) / 2
	cy := (y0 + y1) / 2
	qx := math.Abs(px-cx) - ((x1-x0)/2 - radius)
	qy := math.Abs(py-cy) - ((y1-y0)/2 - radius)
	distance := math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - radius
	coverage := 0.5 - distance
	if coverage < 0 {
		return 0
	}
	if coverage > 1 {
		return 1
	}
	return coverage
}

// roundedImage mirrors upstream's _rounded: RGB is retained and alpha is
// replaced by the rounded-rectangle mask.
func roundedImage(img image.Image, radius int) *image.NRGBA {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	out := imaging.Clone(img)
	if out.Bounds().Dx() != width || out.Bounds().Dy() != height {
		out = image.NewNRGBA(image.Rect(0, 0, width, height))
	}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			coverage := roundedRectCoverage(float64(x)+0.5, float64(y)+0.5, 0, 0, float64(width), float64(height), float64(radius))
			index := out.PixOffset(x, y)
			out.Pix[index+3] = uint8(math.Round(255 * coverage))
		}
	}
	return out
}

func imageAlpha(img image.Image) *image.Alpha {
	bounds := img.Bounds()
	alpha := image.NewAlpha(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	imageDrawSrc(alpha, alpha.Bounds(), img, bounds.Min)
	return alpha
}

func shiftAlpha(src *image.Alpha, dx, dy int) *image.Alpha {
	bounds := src.Bounds()
	out := image.NewAlpha(image.Rect(0, 0, bounds.Dx()+dx, bounds.Dy()+dy))
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			value := src.AlphaAt(x, y).A
			if value == 0 {
				continue
			}
			tx, ty := x-bounds.Min.X+dx, y-bounds.Min.Y+dy
			if tx >= 0 && ty >= 0 && tx < out.Bounds().Dx() && ty < out.Bounds().Dy() {
				out.SetAlpha(tx, ty, color.Alpha{A: value})
			}
		}
	}
	return out
}

// pasteShadow mirrors upstream's _paste_shadow: an alpha-24% shadow shape is
// offset by blur pixels and blurred, then the source image is composited at
// pos. The shadow is blurred in a local work rectangle for speed; the result
// is equivalent to blurring the full canvas.
func pasteShadow(canvas *image.RGBA, img image.Image, pos image.Point, blur int) {
	if canvas == nil || img == nil {
		return
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return
	}
	if blur < 0 {
		blur = 0
	}
	shadowX, shadowY := pos.X+blur, pos.Y+blur
	pad := int(math.Ceil(3*float64(blur))) + 2
	workRect := image.Rect(shadowX-pad, shadowY-pad, shadowX+width+pad, shadowY+height+pad).Intersect(canvas.Bounds())
	if !workRect.Empty() {
		alpha := imageAlpha(img)
		scaled := image.NewAlpha(image.Rect(0, 0, width, height))
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				value := alpha.AlphaAt(x, y).A
				scaled.SetAlpha(x, y, color.Alpha{A: uint8(pyRound(float64(value) * 0.24))})
			}
		}
		mask := image.NewAlpha(image.Rect(0, 0, workRect.Dx(), workRect.Dy()))
		sp := workRect.Min.Sub(image.Pt(shadowX, shadowY))
		imageDrawSrc(mask, mask.Bounds(), scaled, sp)
		var shadowAlpha *image.Alpha
		if blur > 0 {
			blurred := imaging.Blur(mask, float64(blur))
			shadowAlpha = image.NewAlpha(image.Rect(0, 0, workRect.Dx(), workRect.Dy()))
			for y := 0; y < workRect.Dy(); y++ {
				for x := 0; x < workRect.Dx(); x++ {
					shadowAlpha.SetAlpha(x, y, color.Alpha{A: blurred.NRGBAAt(x, y).A})
				}
			}
		} else {
			shadowAlpha = mask
		}
		shadow := image.NewNRGBA(image.Rect(0, 0, workRect.Dx(), workRect.Dy()))
		for y := 0; y < workRect.Dy(); y++ {
			for x := 0; x < workRect.Dx(); x++ {
				shadow.SetNRGBA(x, y, color.NRGBA{A: shadowAlpha.AlphaAt(x, y).A})
			}
		}
		imageDrawOver(canvas, workRect, shadow, image.Point{})
	}
	pasteOver(canvas, img, pos)
}

// polygonMask rasterises a closed polygon into an anti-aliased alpha mask.
func polygonMask(width, height int, points []image.Point) *image.Alpha {
	mask := image.NewAlpha(image.Rect(0, 0, width, height))
	if len(points) < 3 || width <= 0 || height <= 0 {
		return mask
	}
	raster := vector.NewRasterizer(width, height)
	raster.MoveTo(float32(points[0].X), float32(points[0].Y))
	for _, point := range points[1:] {
		raster.LineTo(float32(point.X), float32(point.Y))
	}
	raster.ClosePath()
	raster.Draw(mask, mask.Bounds(), image.Opaque, image.Point{})
	return mask
}

// multiplyAlpha applies ImageChops.multiply-like alpha masking to a layer.
func multiplyAlpha(layer *image.NRGBA, mask *image.Alpha) {
	bounds := layer.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			index := layer.PixOffset(x, y)
			a := int(layer.Pix[index+3])
			m := int(mask.AlphaAt(x-mask.Bounds().Min.X, y-mask.Bounds().Min.Y).A)
			layer.Pix[index+3] = uint8((a*m + 127) / 255)
		}
	}
}

// blendOverOpaque implements source-over for a coloured overlay on an opaque
// RGBA canvas. It is used for the seam gradient and the lower-left scrim.
func blendOverOpaque(canvas *image.RGBA, x, y int, c rgbColor, alpha uint8) {
	if alpha == 0 || !image.Pt(x, y).In(canvas.Bounds()) {
		return
	}
	index := canvas.PixOffset(x, y)
	a := float64(alpha) / 255
	for channel := 0; channel < 3; channel++ {
		value := float64(canvas.Pix[index+channel])*(1-a) + float64(c[channel])*a
		canvas.Pix[index+channel] = uint8(pyRound(value))
	}
	canvas.Pix[index+3] = 255
}

func blendOverNRGBA(dst *image.NRGBA, x, y int, c color.NRGBA) {
	if c.A == 0 || !image.Pt(x, y).In(dst.Bounds()) {
		return
	}
	index := dst.PixOffset(x, y)
	sa := float64(c.A) / 255
	da := float64(dst.Pix[index+3]) / 255
	outA := sa + da*(1-sa)
	if outA == 0 {
		return
	}
	source := [3]float64{float64(c.R), float64(c.G), float64(c.B)}
	for channel := 0; channel < 3; channel++ {
		dest := float64(dst.Pix[index+channel])
		out := (source[channel]*sa + dest*da*(1-sa)) / outA
		dst.Pix[index+channel] = uint8(pyRound(out))
	}
	dst.Pix[index+3] = uint8(pyRound(outA * 255))
}

// fillOpaqueRectInclusive mirrors Pillow's inclusive rectangle coordinates
// (x0,y0,x1,y1) with an opaque fill.
func fillOpaqueRectInclusive(layer *image.RGBA, x0, y0, x1, y1 int, c rgbColor) {
	if x1 < x0 || y1 < y0 {
		return
	}
	rect := image.Rect(x0, y0, x1+1, y1+1).Intersect(layer.Bounds())
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			index := layer.PixOffset(x, y)
			layer.Pix[index] = c[0]
			layer.Pix[index+1] = c[1]
			layer.Pix[index+2] = c[2]
			layer.Pix[index+3] = 255
		}
	}
}

func fixedFloor(value fixed.Int26_6) int {
	return int(value >> 6) // arithmetic shift floors for negative values
}

func fixedCeil(value fixed.Int26_6) int {
	return int((value + 63) >> 6)
}

// textMetrics returns the ink width/height and the exact fixed-point bounds of
// text. Pillow's textbbox reports ink bounds; floor/ceil convert the vector
// bounds to the pixels the rasterizer can touch.
func textMetrics(face font.Face, text string) (width, height int, bounds fixed.Rectangle26_6, advance fixed.Int26_6) {
	bounds, advance = font.BoundString(face, text)
	if bounds.Min.X == 0 && bounds.Max.X == 0 && bounds.Min.Y == 0 && bounds.Max.Y == 0 {
		return 0, 0, bounds, advance
	}
	return fixedCeil(bounds.Max.X) - fixedFloor(bounds.Min.X), fixedCeil(bounds.Max.Y) - fixedFloor(bounds.Min.Y), bounds, advance
}

// fontAscentPixels returns the face ascender in pixels, used for Pillow's
// default "la" (left/ascender) text anchor.
func fontAscentPixels(face font.Face) int {
	return int(math.Round(float64(face.Metrics().Ascent) / 64.0))
}
