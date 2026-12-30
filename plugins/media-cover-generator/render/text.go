package render

import (
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"math"
	"strings"

	"github.com/disintegration/imaging"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

var designedStyles = map[string]bool{
	StyleDiagonal:  true,
	StyleDuo:       true,
	StyleStack:     true,
	StyleEditorial: true,
	StylePanorama:  true,
	StyleCinema:    true,
	StyleEcho:      true,
	StyleWedge:     true,
}

var copyWidthByStyle = map[string]float64{
	StyleDiagonal:  0.35,
	StyleDuo:       0.36,
	StyleStack:     0.36,
	StyleEcho:      0.35,
	StyleWedge:     0.35,
	StyleEditorial: 0.27,
	StylePanorama:  0.86,
	StyleCinema:    0.78,
	StyleFilmstrip: 0.22,
}

var copyBaselineByStyle = map[string]float64{
	StyleDiagonal:  0.44,
	StyleDuo:       0.45,
	StyleStack:     0.45,
	StyleEcho:      0.44,
	StyleWedge:     0.44,
	StyleEditorial: 0.43,
	StylePanorama:  0.70,
}

const (
	inkColorR = 250
	inkColorG = 249
	inkColorB = 246
)

// drawCopy mirrors upstream's _draw_copy. The lower-left scrim is applied to
// the opaque frame before the transparent text layer is composited, while the
// count badge is independent of ShowLibraryTitle.
func (r *Renderer) drawCopy(canvas *image.RGBA, title, subtitle string, itemCount int, opts Options, accent rgbColor) error {
	if !opts.ShowLibraryTitle && !opts.ShowItemCount {
		return nil
	}
	copyLayer := image.NewRGBA(canvas.Bounds())
	if opts.ShowLibraryTitle {
		if err := r.drawLibraryTitle(canvas, copyLayer, title, subtitle, opts, accent); err != nil {
			return err
		}
	}
	if opts.ShowItemCount {
		if err := r.drawCountBadge(copyLayer, itemCount, accent); err != nil {
			return err
		}
	}
	imageDrawOver(canvas, canvas.Bounds(), copyLayer, image.Point{})
	return nil
}

func (r *Renderer) drawLibraryTitle(canvas, copyLayer *image.RGBA, title, subtitle string, opts Options, accent rgbColor) error {
	width, height := canvas.Bounds().Dx(), canvas.Bounds().Dy()
	if !designedStyles[opts.Style] || opts.Style == StyleCinema {
		drawBackgroundOverlay(canvas, opts.Style == StyleCinema)
	}
	scale := float64(height) / 1080
	margin := int(float64(width) * 0.065)
	titleSize := max(20, pyRound(float64(opts.ZHFontSize)*scale))
	subtitleSize := max(12, pyRound(float64(opts.ENFontSize)*scale))
	copyWidth := copyWidthByStyle[opts.Style]
	if copyWidth == 0 {
		copyWidth = 0.49
	}
	titleFont, err := r.copyTitleFont(title, titleSize, copyWidth, opts)
	if err != nil {
		return err
	}
	titleBoxWidth, titleBoxHeight := 0, 0
	if title != "" {
		titleWidth, titleHeight, _, _ := textMetrics(titleFont, title)
		// Upstream measures the title with stroke_width=1; the stroke itself is
		// not painted, but it expands the box used for cinema centring and
		// subtitle placement.
		titleBoxWidth = titleWidth + 2
		titleBoxHeight = titleHeight + 2
	}
	baselineRatio := copyBaselineByStyle[opts.Style]
	if baselineRatio == 0 {
		baselineRatio = 0.69
	}
	baseline := int(float64(height) * baselineRatio)
	if opts.Style == StyleCinema {
		margin = floorDiv(width-titleBoxWidth, 2)
	}
	shadowColor := shadowAccent(accent)
	drawTitleMaterial(copyLayer, margin, baseline, title, titleFont, opts.TextFinish, shadowColor)

	subtitleY := baseline + titleBoxHeight + int(float64(height)*0.035)
	barWidth := 0
	if strings.TrimSpace(subtitle) != "" {
		barWidth = max(2, pyRound(22*scale))
	}
	barGap := 0
	if barWidth > 0 {
		barGap = max(3, pyRound(18*scale))
	}
	geometry := subtitleGeometry{
		size:       subtitleSize,
		widthRatio: copyWidth,
		barWidth:   barWidth,
		barGap:     barGap,
		top:        subtitleY,
		left:       margin,
	}
	return r.drawSubtitle(copyLayer, subtitle, geometry, opts, accent, shadowColor)
}

type subtitleGeometry struct {
	size       int
	widthRatio float64
	barWidth   int
	barGap     int
	top        int
	left       int
}

func (r *Renderer) copyTitleFont(title string, size int, widthRatio float64, opts Options) (font.Face, error) {
	maxWidth := int(float64(opts.Width) * widthRatio)
	heightRatio := 0.19
	if opts.Style == StylePanorama {
		heightRatio = 0.14
	}
	maxHeight := int(float64(opts.Height) * heightRatio)
	return r.fitFont(title, size, maxWidth, maxHeight, true, opts.ZHFontPreset)
}

func (r *Renderer) fitFont(text string, size, maxWidth, maxHeight int, bold bool, preset string) (font.Face, error) {
	candidate := max(4, size)
	for candidate > 4 {
		face, err := r.fonts.face(preset, bold, candidate)
		if err != nil {
			return nil, err
		}
		width, height, _, _ := textMetrics(face, text)
		if width <= maxWidth && (maxHeight < 0 || height <= maxHeight) {
			return face, nil
		}
		candidate = max(4, candidate-max(1, candidate/12))
	}
	return r.fonts.face(preset, bold, 4)
}

func (r *Renderer) drawSubtitle(copyLayer *image.RGBA, subtitle string, geometry subtitleGeometry, opts Options, accent rgbColor, shadowColor rgbColor) error {
	width, height := copyLayer.Bounds().Dx(), copyLayer.Bounds().Dy()
	scale := float64(height) / 1080
	lineWidth := max(1, int(float64(width)*geometry.widthRatio)-geometry.barWidth-geometry.barGap)
	availableHeight := math.Max(8, float64(height-geometry.top)-float64(pyRound(float64(height)*0.045)))
	lines, subtitleFont, lineHeight, lineGap, err := r.subtitleLines(strings.ToUpper(subtitle), geometry.size, lineWidth, availableHeight, opts.ENFontPreset)
	if err != nil {
		return err
	}
	textHeight := len(lines)*lineHeight + max(0, len(lines)-1)*lineGap
	margin := geometry.left
	if opts.Style == StyleCinema {
		maxAdvance := 0.0
		for _, line := range lines {
			if advance := measureAdvance(subtitleFont, line); advance > maxAdvance {
				maxAdvance = advance
			}
		}
		margin = int((float64(width) - maxAdvance - float64(geometry.barWidth) - float64(geometry.barGap)) / 2)
	}
	if geometry.barWidth > 0 {
		padding := max(2, pyRound(14*scale))
		fillOpaqueRectInclusive(
			copyLayer,
			margin,
			geometry.top-padding,
			margin+geometry.barWidth-1,
			geometry.top+textHeight+padding,
			brighten(accent),
		)
		margin += geometry.barWidth + geometry.barGap
	}
	for index, line := range lines {
		drawTitleMaterial(
			copyLayer,
			margin,
			geometry.top+index*(lineHeight+lineGap),
			line,
			subtitleFont,
			opts.TextFinish,
			shadowColor,
		)
	}
	return nil
}

// subtitleLines mirrors fonts.py/_subtitle_lines: try every size from the
// requested size down to 4, wrap on words, enforce at most three lines and the
// available box, then clip the last-resort oversized token by advance width.
func (r *Renderer) subtitleLines(text string, size, width int, height float64, preset string) ([]string, font.Face, int, int, error) {
	var lastFace font.Face
	lastGap := 1
	for candidate := max(4, size); candidate >= 4; candidate-- {
		face, err := r.fonts.face(preset, false, candidate)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		lastFace = face
		gap := max(1, pyRound(float64(candidate)*0.22))
		lastGap = gap
		lines := wrapSubtitle(text, width, face)
		lineHeight := 0
		boundsOK := true
		for _, line := range lines {
			lineW, lineH, _, _ := textMetrics(face, line)
			if lineW > width {
				boundsOK = false
			}
			if lineH > lineHeight {
				lineHeight = lineH
			}
		}
		total := len(lines)*lineHeight + max(0, len(lines)-1)*gap
		if len(lines) <= 3 && boundsOK && float64(total) <= height {
			return lines, face, lineHeight, gap, nil
		}
	}
	// Extremely long tokens still fit by reducing to a bounded display string.
	clipped := []rune(strings.ReplaceAll(text, "\n", " "))
	for len(clipped) > 0 && measureAdvance(lastFace, string(clipped)) > float64(width) {
		clipped = clipped[:len(clipped)-1]
	}
	_, lineHeight, _, _ := textMetrics(lastFace, string(clipped))
	if lineHeight < 1 {
		lineHeight = 1
	}
	return []string{string(clipped)}, lastFace, lineHeight, lastGap, nil
}

func wrapSubtitle(text string, width int, face font.Face) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := make([]string, 0, 4)
	for _, paragraph := range strings.Split(normalized, "\n") {
		current := ""
		for _, word := range strings.Fields(paragraph) {
			combined := strings.TrimSpace(current + " " + word)
			if current != "" && measureAdvance(face, combined) > float64(width) {
				lines = append(lines, current)
				current = word
			} else {
				current = combined
			}
		}
		if current != "" {
			lines = append(lines, current)
		}
	}
	return lines
}

func measureAdvance(face font.Face, text string) float64 {
	if text == "" {
		return 0
	}
	return float64(font.MeasureString(face, text)) / 64.0
}

// drawTitleMaterial replicates upstream's antialiased glyph mask, optional
// soft offset shadow, and satin-silver vertical fill. Unlike the upstream
// implementation, which builds full-canvas masks, the work is done in a local
// rectangle; this produces the same visible pixels at a fraction of the cost.
func drawTitleMaterial(layer *image.RGBA, x, y int, text string, face font.Face, finish string, shadowColor rgbColor) {
	if text == "" {
		return
	}
	bounds, _ := font.BoundString(face, text)
	inkWidth := fixedCeil(bounds.Max.X) - fixedFloor(bounds.Min.X)
	inkHeight := fixedCeil(bounds.Max.Y) - fixedFloor(bounds.Min.Y)
	if inkWidth <= 0 || inkHeight <= 0 {
		return
	}
	scale := math.Max(0.35, float64(layer.Bounds().Dy())/1080)
	offsetX := pyRound(2 * scale)
	offsetY := pyRound(4 * scale)
	sigma := 3 * scale
	pad := int(math.Ceil(3*sigma)) + 2
	localWidth := inkWidth + 2*pad + offsetX
	localHeight := inkHeight + 2*pad + offsetY
	mask := image.NewAlpha(image.Rect(0, 0, localWidth, localHeight))
	drawer := font.Drawer{
		Dst:  mask,
		Src:  image.Opaque,
		Face: face,
		Dot: fixed.Point26_6{
			X: fixed.I(pad) - bounds.Min.X,
			Y: fixed.I(pad) - bounds.Min.Y,
		},
	}
	drawer.DrawString(text)

	if finish == "shadow" || finish == "silver" {
		shifted := image.NewAlpha(image.Rect(0, 0, localWidth, localHeight))
		for sy := 0; sy < inkHeight; sy++ {
			for sx := 0; sx < inkWidth; sx++ {
				value := mask.AlphaAt(pad+sx, pad+sy).A
				if value == 0 {
					continue
				}
				tx, ty := pad+sx+offsetX, pad+sy+offsetY
				if tx < localWidth && ty < localHeight {
					shifted.SetAlpha(tx, ty, color.Alpha{A: value})
				}
			}
		}
		blurred := imagingBlurAlpha(shifted, sigma)
		shadow := image.NewNRGBA(image.Rect(0, 0, localWidth, localHeight))
		for sy := 0; sy < localHeight; sy++ {
			for sx := 0; sx < localWidth; sx++ {
				alpha := pyRound(float64(blurred.AlphaAt(sx, sy).A) * 0.32)
				if alpha > 0 {
					shadow.SetNRGBA(sx, sy, color.NRGBA{R: shadowColor[0], G: shadowColor[1], B: shadowColor[2], A: uint8(alpha)})
				}
			}
		}
		imageDrawOver(layer, image.Rect(x-pad, y-pad, x-pad+localWidth, y-pad+localHeight), shadow, image.Point{})
	}

	ink := image.NewNRGBA(image.Rect(0, 0, localWidth, localHeight))
	for sy := 0; sy < localHeight; sy++ {
		for sx := 0; sx < localWidth; sx++ {
			alpha := mask.AlphaAt(sx, sy).A
			if alpha == 0 {
				continue
			}
			r, g, b := uint8(inkColorR), uint8(inkColorG), uint8(inkColorB)
			if finish == "silver" {
				r, g, b = silverColor(sy-pad, inkHeight)
			}
			ink.SetNRGBA(sx, sy, color.NRGBA{R: r, G: g, B: b, A: alpha})
		}
	}
	imageDrawOver(layer, image.Rect(x-pad, y-pad, x-pad+localWidth, y-pad+localHeight), ink, image.Point{})
}

func imagingBlurAlpha(mask *image.Alpha, sigma float64) *image.Alpha {
	if sigma <= 0 {
		return mask
	}
	blurred := imaging.Blur(mask, sigma)
	out := image.NewAlpha(image.Rect(0, 0, mask.Bounds().Dx(), mask.Bounds().Dy()))
	for y := 0; y < out.Bounds().Dy(); y++ {
		for x := 0; x < out.Bounds().Dx(); x++ {
			out.SetAlpha(x, y, color.Alpha{A: blurred.NRGBAAt(x, y).A})
		}
	}
	return out
}

func silverColor(localY, inkHeight int) (uint8, uint8, uint8) {
	type stop struct {
		position float64
		color    rgbColor
	}
	stops := []stop{
		{0, rgbColor{255, 255, 253}},
		{0.42, rgbColor{224, 229, 235}},
		{0.50, rgbColor{178, 187, 200}},
		{0.59, rgbColor{249, 251, 255}},
		{1, rgbColor{212, 219, 227}},
	}
	t := 0.0
	if inkHeight > 1 {
		t = float64(localY) / float64(inkHeight-1)
	}
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	for i := 0; i < len(stops)-1; i++ {
		if t >= stops[i].position && t <= stops[i+1].position {
			frac := (t - stops[i].position) / (stops[i+1].position - stops[i].position)
			var out rgbColor
			for channel := 0; channel < 3; channel++ {
				out[channel] = uint8(pyRound(float64(stops[i].color[channel]) + (float64(stops[i+1].color[channel])-float64(stops[i].color[channel]))*frac))
			}
			return out[0], out[1], out[2]
		}
	}
	last := stops[len(stops)-1].color
	return last[0], last[1], last[2]
}

// drawBackgroundOverlay draws upstream's single smooth 2D scrim: it fades in
// from y=0.46..0.86 and, except for cinema, from x=0.68 leftwards to 0.23.
func drawBackgroundOverlay(canvas *image.RGBA, centered bool) {
	const grid = 128
	small := image.NewAlpha(image.Rect(0, 0, grid, grid))
	for y := 0; y < grid; y++ {
		fy := float64(y) / 127
		fy = (fy - 0.46) / 0.40
		fy = math.Max(0, math.Min(1, fy))
		fy = fy * fy * (3 - 2*fy)
		for x := 0; x < grid; x++ {
			fx := 1.0
			if !centered {
				fx = (0.68 - float64(x)/127) / 0.45
				fx = math.Max(0, math.Min(1, fx))
				fx = fx * fx * (3 - 2*fx)
			}
			value := pyRound(160 * fx * fy)
			small.SetAlpha(x, y, color.Alpha{A: uint8(clampInt(value, 0, 255))})
		}
	}
	large := image.NewAlpha(canvas.Bounds())
	xdraw.BiLinear.Scale(large, large.Bounds(), small, small.Bounds(), stddraw.Src, nil)
	scrim := rgbColor{5, 9, 16}
	for y := 0; y < canvas.Bounds().Dy(); y++ {
		for x := 0; x < canvas.Bounds().Dx(); x++ {
			alpha := large.AlphaAt(x, y).A
			if alpha != 0 {
				blendOverOpaque(canvas, x, y, scrim, alpha)
			}
		}
	}
}

func (r *Renderer) drawCountBadge(copyLayer *image.RGBA, itemCount int, accent rgbColor) error {
	width, height := copyLayer.Bounds().Dx(), copyLayer.Bounds().Dy()
	badgeSize := max(18, int(float64(height)*0.03))
	badgeFont, err := r.fonts.face("inter", true, badgeSize)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%d ITEMS", itemCount)
	textWidth, textHeight, _, _ := textMetrics(badgeFont, label)
	badgeWidth := textWidth + int(float64(width)*0.034)
	badgeHeight := textHeight + int(float64(height)*0.025)
	x, y := int(float64(width)*0.065), int(float64(height)*0.075)
	shapeWidth := badgeWidth + 1
	shapeHeight := badgeHeight + 1
	radius := badgeHeight / 2
	borderWidth := max(2, width/900)
	badge := image.NewNRGBA(image.Rect(0, 0, shapeWidth, shapeHeight))
	fillColor := rgbColor{8, 14, 24}
	borderColor := brighten(accent)
	for py := 0; py < shapeHeight; py++ {
		for px := 0; px < shapeWidth; px++ {
			cx, cy := float64(px)+0.5, float64(py)+0.5
			outer := roundedRectCoverage(cx, cy, 0, 0, float64(shapeWidth), float64(shapeHeight), float64(radius))
			if outer > 0 {
				badge.SetNRGBA(px, py, color.NRGBA{
					R: fillColor[0],
					G: fillColor[1],
					B: fillColor[2],
					A: uint8(pyRound(188 * outer)),
				})
			}
			if outer > 0 {
				innerRadius := math.Max(0, float64(radius-borderWidth))
				inner := roundedRectCoverage(
					cx, cy,
					float64(borderWidth), float64(borderWidth),
					float64(shapeWidth-borderWidth), float64(shapeHeight-borderWidth),
					innerRadius,
				)
				ring := outer - inner
				if ring > 0 {
					blendOverNRGBA(badge, px, py, color.NRGBA{
						R: borderColor[0],
						G: borderColor[1],
						B: borderColor[2],
						A: uint8(pyRound(210 * ring)),
					})
				}
			}
		}
	}
	textX := int(float64(width) * 0.017)
	textY := int(float64(height) * 0.011)
	baseline := textY + fontAscentPixels(badgeFont)
	textDrawer := font.Drawer{
		Dst:  badge,
		Src:  image.NewUniform(color.NRGBA{R: 246, G: 249, B: 253, A: 255}),
		Face: badgeFont,
		Dot:  fixed.Point26_6{X: fixed.I(textX), Y: fixed.I(baseline)},
	}
	textDrawer.DrawString(label)
	imageDrawOver(copyLayer, image.Rect(x, y, x+shapeWidth, y+shapeHeight), badge, image.Point{})
	return nil
}

func floorDiv(a, b int) int {
	if b == 0 {
		return 0
	}
	q := a / b
	r := a % b
	if r != 0 && (r < 0) != (b < 0) {
		q--
	}
	return q
}
