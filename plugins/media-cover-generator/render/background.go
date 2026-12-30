package render

import (
	"image"
	"image/color"
	"math"
	"sort"

	"github.com/disintegration/imaging"
)

// accentColor implements upstream's _accent_color: a configured CSS colour
// wins; otherwise the 64x64 bilinear thumbnail is reduced to a 12-colour
// median-cut palette, candidates in a mid-luminance band are ranked by
// population * colourfulness, and channels are clamped to 18..200.
//
// Pillow's C median-cut implementation uses its own histogram layout and
// dithering when it maps pixels back to the palette. This weighted median cut
// produces the same kind of coarse palette, but individual palette members and
// populations can differ; the selected accent can therefore differ when two
// clusters have similar scores. This is one documented reason output is not
// byte-identical.
func accentColor(img image.Image, configured string) rgbColor {
	if configured != "" {
		if parsed, ok := parseColor(configured); ok {
			return parsed
		}
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	sample := img
	if width > 64 || height > 64 {
		ratio := math.Min(64/float64(width), 64/float64(height))
		newWidth := int(math.Round(float64(width) * ratio))
		newHeight := int(math.Round(float64(height) * ratio))
		if newWidth < 1 {
			newWidth = 1
		}
		if newHeight < 1 {
			newHeight = 1
		}
		sample = imaging.Resize(img, newWidth, newHeight, imaging.Linear)
	}
	counts := make(map[uint32]int)
	sampleBounds := sample.Bounds()
	for y := sampleBounds.Min.Y; y < sampleBounds.Max.Y; y++ {
		for x := sampleBounds.Min.X; x < sampleBounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(sample.At(x, y)).(color.NRGBA)
			key := uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B)
			counts[key]++
		}
	}
	entries := make([]weightedColor, 0, len(counts))
	for key, count := range counts {
		entries = append(entries, weightedColor{
			color: rgbColor{uint8(key >> 16), uint8(key >> 8), uint8(key)},
			count: count,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].color, entries[j].color
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		if a[1] != b[1] {
			return a[1] < b[1]
		}
		return a[2] < b[2]
	})
	palette := medianCutPalette(entries, 12)
	if len(palette) == 0 {
		return rgbColor{80, 95, 110}
	}
	used := make([]int, len(palette))
	for _, entry := range entries {
		best := 0
		bestDistance := math.MaxInt
		for index, candidate := range palette {
			dr := int(entry.color[0]) - int(candidate[0])
			dg := int(entry.color[1]) - int(candidate[1])
			db := int(entry.color[2]) - int(candidate[2])
			distance := dr*dr + dg*dg + db*db
			if distance < bestDistance {
				bestDistance = distance
				best = index
			}
		}
		used[best] += entry.count
	}
	type rankedColor struct {
		color rgbColor
		count int
	}
	ranked := make([]rankedColor, 0, len(palette))
	for index, c := range palette {
		if used[index] > 0 {
			ranked = append(ranked, rankedColor{color: c, count: used[index]})
		}
	}
	if len(ranked) == 0 {
		return rgbColor{80, 95, 110}
	}
	// Pillow's getcolors() lists colours by descending population.
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].count > ranked[j].count })

	candidates := make([]rankedColor, 0, len(ranked))
	for _, item := range ranked {
		// 上游 sum(color)/3 是浮点均值（非整数除法），阈值边界 35/220 需按浮点比较。
		average := float64(int(item.color[0])+int(item.color[1])+int(item.color[2])) / 3.0
		if average > 35 && average < 220 {
			candidates = append(candidates, item)
		}
	}
	if len(candidates) == 0 {
		candidates = ranked
	}
	best := candidates[0]
	bestScore := float64(best.count) * (0.25 + float64(colorfulness(best.color))/255)
	for _, item := range candidates[1:] {
		score := float64(item.count) * (0.25 + float64(colorfulness(item.color))/255)
		if score > bestScore {
			best = item
			bestScore = score
		}
	}
	return rgbColor{
		clampChannel(best.color[0]),
		clampChannel(best.color[1]),
		clampChannel(best.color[2]),
	}
}

func colorfulness(c rgbColor) int {
	maximum := int(c[0])
	if int(c[1]) > maximum {
		maximum = int(c[1])
	}
	if int(c[2]) > maximum {
		maximum = int(c[2])
	}
	minimum := int(c[0])
	if int(c[1]) < minimum {
		minimum = int(c[1])
	}
	if int(c[2]) < minimum {
		minimum = int(c[2])
	}
	return maximum - minimum
}

func clampChannel(value uint8) uint8 {
	if value < 18 {
		return 18
	}
	if value > 200 {
		return 200
	}
	return value
}

type weightedColor struct {
	color rgbColor
	count int
}

type colorBox struct {
	entries []weightedColor
	total   int
	min     rgbColor
	max     rgbColor
	span    int
}

func makeColorBox(entries []weightedColor) colorBox {
	box := colorBox{entries: entries}
	if len(entries) == 0 {
		return box
	}
	box.min = entries[0].color
	box.max = entries[0].color
	box.total = entries[0].count
	for _, entry := range entries[1:] {
		box.total += entry.count
		for channel := 0; channel < 3; channel++ {
			if entry.color[channel] < box.min[channel] {
				box.min[channel] = entry.color[channel]
			}
			if entry.color[channel] > box.max[channel] {
				box.max[channel] = entry.color[channel]
			}
		}
	}
	box.span = 0
	for channel := 0; channel < 3; channel++ {
		if span := int(box.max[channel]) - int(box.min[channel]); span > box.span {
			box.span = span
		}
	}
	return box
}

func medianCutPalette(entries []weightedColor, target int) []rgbColor {
	if len(entries) == 0 || target < 1 {
		return nil
	}
	if len(entries) <= target {
		palette := make([]rgbColor, 0, len(entries))
		for _, entry := range entries {
			palette = append(palette, entry.color)
		}
		return palette
	}
	boxes := []colorBox{makeColorBox(entries)}
	for len(boxes) < target {
		bestIndex := -1
		for index, box := range boxes {
			if len(box.entries) < 2 || box.span == 0 {
				continue
			}
			if bestIndex < 0 || box.span > boxes[bestIndex].span ||
				(box.span == boxes[bestIndex].span && box.total > boxes[bestIndex].total) {
				bestIndex = index
			}
		}
		if bestIndex < 0 {
			break
		}
		box := boxes[bestIndex]
		channel := 0
		for c := 1; c < 3; c++ {
			if int(box.max[c])-int(box.min[c]) > int(box.max[channel])-int(box.min[channel]) {
				channel = c
			}
		}
		sorted := append([]weightedColor(nil), box.entries...)
		sort.SliceStable(sorted, func(i, j int) bool {
			if sorted[i].color[channel] != sorted[j].color[channel] {
				return sorted[i].color[channel] < sorted[j].color[channel]
			}
			for c := 0; c < 3; c++ {
				if c == channel {
					continue
				}
				if sorted[i].color[c] != sorted[j].color[c] {
					return sorted[i].color[c] < sorted[j].color[c]
				}
			}
			return false
		})
		half := (box.total + 1) / 2
		cumulative := 0
		split := 1
		for index, entry := range sorted {
			cumulative += entry.count
			if cumulative >= half {
				split = index + 1
				break
			}
		}
		if split >= len(sorted) {
			split = len(sorted) - 1
		}
		if split < 1 {
			split = 1
		}
		left := makeColorBox(sorted[:split])
		right := makeColorBox(sorted[split:])
		replacement := []colorBox{left, right}
		boxes = append(append(boxes[:bestIndex:bestIndex], replacement...), boxes[bestIndex+1:]...)
	}
	palette := make([]rgbColor, 0, len(boxes))
	for _, box := range boxes {
		if box.total == 0 {
			continue
		}
		var sum [3]int
		for _, entry := range box.entries {
			for channel := 0; channel < 3; channel++ {
				sum[channel] += int(entry.color[channel]) * entry.count
			}
		}
		palette = append(palette, rgbColor{
			uint8(pyRound(float64(sum[0]) / float64(box.total))),
			uint8(pyRound(float64(sum[1]) / float64(box.total))),
			uint8(pyRound(float64(sum[2]) / float64(box.total))),
		})
	}
	return palette
}

// paperBackground reproduces the upstream matte recipe: accent/tint base,
// optional blurred photo blended by BackgroundMix, an ease-out horizontal
// white lift (unless solid), and fixed-seed RGB grain (even for solid).
func paperBackground(img image.Image, opts Options, accent rgbColor) *image.RGBA {
	width, height := opts.Width, opts.Height
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	tint := accent
	if opts.BackgroundColor == "" {
		tint = tintColor(accent)
	}
	canvas := newOpaqueCanvas(width, height, tint)
	if opts.BackgroundMode == "blurred" {
		photo := fitImage(img, width, height)
		sigma := float64(opts.BlurRadius) * float64(height) / 1080
		if sigma > 0 {
			photo = imaging.Blur(photo, sigma)
		}
		mix := float64(opts.BackgroundMix) / 100
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				index := canvas.PixOffset(x, y)
				src := photo.NRGBAAt(x, y)
				for channel := 0; channel < 3; channel++ {
					base := float64(tint[channel])
					var photograph float64
					if channel == 0 {
						photograph = float64(src.R)
					} else if channel == 1 {
						photograph = float64(src.G)
					} else {
						photograph = float64(src.B)
					}
					value := photograph*(1-mix) + base*mix
					canvas.Pix[index+channel] = uint8(clampInt(pyRound(value), 0, 255))
				}
				canvas.Pix[index+3] = 255
			}
		}
	}
	if opts.BackgroundMode != "solid" && opts.BackgroundLight > 0 {
		light := float64(opts.BackgroundLight) * 2.55
		ramp := make([]float64, 256)
		for i := 0; i < 256; i++ {
			ramp[i] = math.Pow(float64(i)/255, 0.8)
			ramp[i] = float64(pyRound(light * ramp[i]))
		}
		alphaByX := make([]uint8, width)
		for x := 0; x < width; x++ {
			if width == 1 {
				alphaByX[x] = uint8(clampInt(pyRound(ramp[0]), 0, 255))
				continue
			}
			position := float64(x) * 255 / float64(width-1)
			low := int(math.Floor(position))
			if low < 0 {
				low = 0
			}
			if low > 254 {
				low = 254
			}
			frac := position - float64(low)
			value := ramp[low]*(1-frac) + ramp[low+1]*frac
			alphaByX[x] = uint8(clampInt(pyRound(value), 0, 255))
		}
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				index := canvas.PixOffset(x, y)
				a := float64(alphaByX[x]) / 255
				for channel := 0; channel < 3; channel++ {
					base := float64(canvas.Pix[index+channel])
					canvas.Pix[index+channel] = uint8(clampInt(pyRound(base+(255-base)*a), 0, 255))
				}
			}
		}
	}
	if opts.BackgroundGrain > 0 {
		amplitude := float64(opts.BackgroundGrain) * 2.55
		var lut [256]uint8
		for i := 0; i < 256; i++ {
			value := 128 + (float64(i)/127.5-1)*amplitude
			lut[i] = uint8(clampInt(pyRound(value), 0, 255))
		}
		noise := newPythonMT(71423).randBytes(width * height * 3)
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				pixel := y*width + x
				index := canvas.PixOffset(x, y)
				noiseBase := pixel * 3
				for channel := 0; channel < 3; channel++ {
					// ImageChops.add(base, noise, offset=-128).
					value := int(canvas.Pix[index+channel]) + int(lut[noise[noiseBase+channel]]) - 128
					canvas.Pix[index+channel] = uint8(clampInt(value, 0, 255))
				}
				canvas.Pix[index+3] = 255
			}
		}
	}
	return canvas
}
