package render

import (
	"image"
	"image/color"
	"math"

	"github.com/disintegration/imaging"
)

// layoutStatic selects the upstream composition for Options.Style.
func (r *Renderer) layoutStatic(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	switch opts.Style {
	case StyleSpotlight:
		return r.spotlight(images, accent)
	case StyleMosaic:
		return r.mosaic(images, accent)
	case StyleMosaicFocus:
		return r.mosaicFocus(images, accent)
	case StyleSplit:
		return r.split(images, accent)
	case StyleTriptych:
		return r.triptych(images, accent)
	case StyleFilmstrip:
		return r.filmstrip(images, accent)
	default:
		return r.designedLayout(images, accent, nil, nil, nil)
	}
}

func (r *Renderer) spotlight(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := paperBackground(images[0], opts, accent)
	cardWidth := int(float64(width) * 0.38)
	cardHeight := int(float64(height) * 0.78)
	card := roundedImage(fitImage(images[min(1, len(images)-1)], max(1, cardWidth), max(1, cardHeight)), max(18, width/80))
	x := int(float64(width) * 0.57)
	y := (height - cardHeight) / 2
	pasteShadow(canvas, card, image.Pt(x, y), max(18, width/90))
	return canvas
}

func (r *Renderer) mosaic(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := newOpaqueCanvas(width, height, accent)
	const columns, rows = 4, 2
	gap := max(6, width/240)
	cellWidth := max(1, (width-gap*(columns-1))/columns)
	cellHeight := max(1, (height-gap*(rows-1))/rows)
	for index := 0; index < columns*rows; index++ {
		cell := fitImage(images[index%len(images)], cellWidth, cellHeight)
		x := (index % columns) * (cellWidth + gap)
		y := (index / columns) * (cellHeight + gap)
		pasteOver(canvas, cell, image.Pt(x, y))
	}
	return canvas
}

func (r *Renderer) mosaicFocus(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := newOpaqueCanvas(width, height, accent)
	gap := max(6, width/240)
	focusWidth := int(float64(width) * 0.56)
	focus := fitImage(images[0], max(1, focusWidth), height)
	pasteOver(canvas, focus, image.Pt(0, 0))
	cellWidth := max(1, (width-focusWidth-gap*2)/2)
	cellHeight := max(1, (height-gap)/2)
	for index := 0; index < 4; index++ {
		cell := fitImage(images[(index+1)%len(images)], cellWidth, cellHeight)
		x := focusWidth + gap + (index%2)*(cellWidth+gap)
		y := (index / 2) * (cellHeight + gap)
		pasteOver(canvas, cell, image.Pt(x, y))
	}
	return canvas
}

func (r *Renderer) split(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := newOpaqueCanvas(width, height, accent)
	midpoint := int(float64(width) * 0.54)
	left := fitImage(images[0], max(1, midpoint), height)
	right := fitImage(images[min(1, len(images)-1)], max(1, width-midpoint), height)
	pasteOver(canvas, left, image.Pt(0, 0))
	pasteOver(canvas, right, image.Pt(midpoint, 0))
	seamWidth := max(1, width/40)
	for offset := -seamWidth; offset <= seamWidth; offset++ {
		alpha := int(60 * (1 - math.Abs(float64(offset))/float64(seamWidth+1)))
		x := midpoint + offset
		if x < 0 || x >= width {
			continue
		}
		for y := 0; y < height; y++ {
			blendOverOpaque(canvas, x, y, rgbColor{5, 10, 18}, uint8(clampInt(alpha, 0, 255)))
		}
	}
	return canvas
}

func (r *Renderer) triptych(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := newOpaqueCanvas(width, height, accent)
	gap := max(6, width/220)
	panelWidth := max(1, (width-gap*2)/3)
	for index := 0; index < 3; index++ {
		panel := fitImage(images[index%len(images)], panelWidth, height)
		pasteOver(canvas, panel, image.Pt(index*(panelWidth+gap), 0))
	}
	return canvas
}

func (r *Renderer) filmstrip(images []*image.NRGBA, accent rgbColor) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	canvas := paperBackground(images[0], opts, accent)
	stripWidth := int(float64(width) * 0.19)
	stripHeight := int(float64(height) * 0.86)
	gap := int(float64(width) * 0.018)
	startX := int(float64(width) * 0.31)
	for index := 0; index < 5; index++ {
		source := images[index%len(images)]
		strip := fitImage(source, max(1, stripWidth), max(1, stripHeight))
		strip = roundedImage(strip, max(12, width/120))
		y := int(float64(height)*0.07) + (index%2)*int(float64(height)*0.035)
		x := startX + index*(stripWidth+gap)
		pasteShadow(canvas, strip, image.Pt(x, y), 14)
	}
	return canvas
}

// designedLayout implements the shared paper background and card-based
// compositions. The optional background/wallTiles arguments are used only by
// the diagonal animation to avoid rebuilding the static layers per frame.
func (r *Renderer) designedLayout(images []*image.NRGBA, accent rgbColor, scrollPhase *float64, background *image.RGBA, wallTiles []*image.RGBA) *image.RGBA {
	opts := r.opts
	width, height := opts.Width, opts.Height
	if opts.Style == StyleCinema {
		canvas := image.NewRGBA(image.Rect(0, 0, width, height))
		fit := fitImage(images[0], width, height)
		imageDrawSrc(canvas, canvas.Bounds(), fit, fit.Bounds().Min)
		return canvas
	}
	var canvas *image.RGBA
	if background != nil {
		canvas = cloneRGBA(background)
	} else {
		canvas = paperBackground(images[0], opts, accent)
	}
	if opts.Style == StyleDiagonal {
		r.drawDiagonalWall(canvas, images, scrollPhase, wallTiles)
		return canvas
	}
	card := func(index, cardWidth, cardHeight int) *image.NRGBA {
		fitted := fitImage(images[index%len(images)], max(1, cardWidth), max(1, cardHeight))
		return roundedImage(fitted, max(3, min(cardWidth, cardHeight)/14))
	}
	r.drawStillLayout(canvas, images, card)
	return canvas
}

func (r *Renderer) drawStillLayout(canvas *image.RGBA, images []*image.NRGBA, card func(index, width, height int) *image.NRGBA) {
	opts := r.opts
	width, height := opts.Width, opts.Height
	switch opts.Style {
	case StyleEcho:
		for _, leaf := range []struct {
			angle    float64
			opacity  float64
			blur     float64
			position [2]float64
		}{
			{22, 0.28, 6, [2]float64{0.59, 0.08}},
			{11, 0.52, 3, [2]float64{0.54, 0.12}},
			{0, 1, 0, [2]float64{0.51, 0.16}},
		} {
			tile := card(0, int(float64(width)*0.31), int(float64(height)*0.72))
			if leaf.blur > 0 {
				tile = imaging.Blur(tile, leaf.blur*float64(height)/1080)
			}
			if leaf.opacity != 1 {
				for y := 0; y < tile.Bounds().Dy(); y++ {
					for x := 0; x < tile.Bounds().Dx(); x++ {
						index := tile.PixOffset(x, y)
						tile.Pix[index+3] = uint8(pyRound(float64(tile.Pix[index+3]) * leaf.opacity))
					}
				}
			}
			tile = imaging.Rotate(tile, leaf.angle, color.Transparent)
			pasteShadow(
				canvas,
				tile,
				image.Pt(int(float64(width)*leaf.position[0]), int(float64(height)*leaf.position[1])),
				max(1, pyRound(float64(height)*0.01)),
			)
		}
	case StyleWedge:
		right := fitImage(images[0], max(1, pyRound(float64(width)*0.66)), height)
		layer := image.NewNRGBA(image.Rect(0, 0, width, height))
		imageDrawOver(layer, image.Rect(pyRound(float64(width)*0.34), 0, pyRound(float64(width)*0.34)+right.Bounds().Dx(), height), right, right.Bounds().Min)
		mask := polygonMask(width, height, []image.Point{
			{pyRound(float64(width) * 0.57), 0},
			{width, 0},
			{width, height},
			{pyRound(float64(width) * 0.40), height},
		})
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				index := layer.PixOffset(x, y)
				layer.Pix[index+3] = mask.AlphaAt(x, y).A
			}
		}
		imageDrawOver(canvas, canvas.Bounds(), layer, image.Point{})
	case StyleDuo:
		for _, entry := range []struct {
			index    int
			position [2]float64
		}{
			{0, [2]float64{0.49, 0.09}},
			{1, [2]float64{0.735, 0.20}},
		} {
			tile := card(entry.index, int(float64(width)*0.225), int(float64(height)*0.70))
			pasteShadow(
				canvas,
				tile,
				image.Pt(int(float64(width)*entry.position[0]), int(float64(height)*entry.position[1])),
				max(2, width/240),
			)
		}
	case StyleStack:
		for _, entry := range []struct {
			index    int
			angle    float64
			position [2]float64
		}{
			{2, -14, [2]float64{0.66, 0.17}},
			{1, 10, [2]float64{0.49, 0.16}},
			{0, -3, [2]float64{0.58, 0.12}},
		} {
			tile := card(entry.index, int(float64(width)*0.26), int(float64(height)*0.73))
			tile = imaging.Rotate(tile, entry.angle, color.Transparent)
			pasteShadow(
				canvas,
				tile,
				image.Pt(int(float64(width)*entry.position[0]), int(float64(height)*entry.position[1])),
				max(2, width/200),
			)
		}
	case StyleEditorial:
		for _, entry := range []struct {
			index                    int
			x, y, cardWidth, cardHgt float64
		}{
			{0, 0.37, 0.055, 0.37, 0.89},
			{1, 0.755, 0.055, 0.215, 0.435},
			{2, 0.755, 0.51, 0.215, 0.435},
		} {
			tile := card(entry.index, int(float64(width)*entry.cardWidth), int(float64(height)*entry.cardHgt))
			pasteOver(canvas, tile, image.Pt(int(float64(width)*entry.x), int(float64(height)*entry.y)))
		}
	case StylePanorama:
		for index := 0; index < 3; index++ {
			tile := card(index, int(float64(width)*0.305), int(float64(height)*0.57))
			pasteOver(canvas, tile, image.Pt(int(float64(width)*(0.027+float64(index)*0.321)), int(float64(height)*0.055)))
		}
	}
}

// wallTiles prepares the nine (or fewer) shadowed diagonal cards once.
func (r *Renderer) wallTiles(images []*image.NRGBA) []*image.RGBA {
	opts := r.opts
	width, height := int(float64(opts.Width)*0.215), int(float64(opts.Height)*0.57)
	blur := max(1, pyRound(float64(opts.Height)*0.006))
	pad := blur * 3
	count := min(9, len(images))
	tiles := make([]*image.RGBA, 0, count)
	for index := 0; index < count; index++ {
		card := roundedImage(fitImage(images[index], max(1, width), max(1, height)), max(3, min(width, height)/14))
		tile := image.NewRGBA(image.Rect(0, 0, width+2*pad, height+2*pad))
		pasteShadow(tile, card, image.Pt(pad, pad), blur)
		tiles = append(tiles, tile)
	}
	return tiles
}

// drawDiagonalWall implements upstream's -14 degree, three-column poster wall
// clipped to the slanted right-hand polygon. scrollPhase rotates through one
// full card period; nil means the static, unshifted wall.
func (r *Renderer) drawDiagonalWall(canvas *image.RGBA, images []*image.NRGBA, scrollPhase *float64, wallTiles []*image.RGBA) {
	opts := r.opts
	width, height := opts.Width, opts.Height
	cardWidth, cardHeight := int(float64(width)*0.215), int(float64(height)*0.57)
	gap := max(3, int(float64(width)*0.012))
	sheetWidth := 3 * (cardWidth + gap)
	sheetHeight := 3 * (cardHeight + gap)
	sheet := image.NewRGBA(image.Rect(0, 0, sheetWidth, sheetHeight))
	tiles := wallTiles
	if tiles == nil {
		tiles = r.wallTiles(images)
	}
	pad := max(1, pyRound(float64(height)*0.006)) * 3
	period := 3 * (cardHeight + gap)
	phase := 0.0
	if scrollPhase != nil {
		phase = *scrollPhase
	}
	staggerRatios := [3]float64{0, 0.12, -0.16}
	for col := 0; col < 3; col++ {
		direction := 1.0
		if opts.AnimationDirection == "down" || (opts.AnimationDirection == "alternate" && col%2 == 1) {
			direction = -1
		}
		shifted := phase * direction
		shifted = shifted - math.Floor(shifted) // Python modulo semantics
		shift := pyRound(shifted * float64(period))
		stagger := pyRound(float64(cardHeight) * staggerRatios[col])
		for row := -1; row < 7; row++ {
			y := row*(cardHeight+gap) - shift + stagger
			if y < sheetHeight && y+cardHeight > -gap {
				tileIndex := (((row+1)%3)*3 + col) % len(tiles)
				tile := tiles[tileIndex]
				x := col*(cardWidth+gap) - pad
				imageDrawOver(
					sheet,
					image.Rect(x, y-pad, x+tile.Bounds().Dx(), y-pad+tile.Bounds().Dy()),
					tile,
					image.Point{},
				)
			}
		}
	}
	rotated := imaging.Rotate(sheet, -14, color.Transparent)
	layer := image.NewNRGBA(image.Rect(0, 0, width, height))
	imageDrawOver(layer, image.Rect(int(float64(width)*0.39), -int(float64(height)*0.40), int(float64(width)*0.39)+rotated.Bounds().Dx(), -int(float64(height)*0.40)+rotated.Bounds().Dy()), rotated, image.Point{})
	mask := polygonMask(width, height, []image.Point{
		{int(float64(width) * 0.54), 0},
		{width, 0},
		{width, height},
		{int(float64(width) * 0.40), height},
	})
	multiplyAlpha(layer, mask)
	imageDrawOver(canvas, canvas.Bounds(), layer, image.Point{})
}
