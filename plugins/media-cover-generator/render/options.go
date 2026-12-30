// Package render implements the deterministic artwork compositor used by the
// MediaCoverGenerator plugin.
//
// The implementation is a Go port of the upstream CineCircuit
// media_cover_generator renderer (v1.0.10). Layout geometry, colour handling,
// typography and animation timing follow the upstream renderer.py/fonts.py.
// Pixel output cannot be byte-identical to Pillow: glyph metrics/anti-aliasing,
// Gaussian blur, resampling, shape anti-aliasing and median-cut quantisation
// differ between the two stacks, and system-font presets depend on which fonts
// the host has installed. The layout and colour intent are preserved. EXIF
// orientation is handled through imaging.AutoOrientation (JPEG APP1, the format
// the upstream cover sources use); PNG/WebP EXIF blocks are not interpreted.
package render

import (
	"errors"
	"strings"
	"sync"
)

// Style names understood by Renderer. They are the internal upstream style
// names; UI/backend style aliases are mapped by the caller.
const (
	StyleSpotlight   = "spotlight"
	StyleMosaic      = "mosaic"
	StyleMosaicFocus = "mosaic_focus"
	StyleSplit       = "split"
	StyleTriptych    = "triptych"
	StyleFilmstrip   = "filmstrip"
	StyleDiagonal    = "diagonal"
	StyleEcho        = "echo"
	StyleWedge       = "wedge"
	StyleDuo         = "duo"
	StyleStack       = "stack"
	StyleEditorial   = "editorial"
	StylePanorama    = "panorama"
	StyleCinema      = "cinema"
)

var styleOrder = []string{
	StyleSpotlight,
	StyleMosaic,
	StyleMosaicFocus,
	StyleSplit,
	StyleTriptych,
	StyleFilmstrip,
	StyleDiagonal,
	StyleEcho,
	StyleWedge,
	StyleDuo,
	StyleStack,
	StyleEditorial,
	StylePanorama,
	StyleCinema,
}

var styleSet = func() map[string]bool {
	m := make(map[string]bool, len(styleOrder))
	for _, name := range styleOrder {
		m[name] = true
	}
	return m
}()

// Options mirrors the effective upstream CoverRenderOptions plus the few
// encoding/configuration fields the caller owns.
//
// Zero values are normalised in New: Width/Height default to 1920x1080, empty
// style/font/mode/finish/direction fields use the upstream defaults, and
// out-of-range numeric values are clamped exactly like
// CoverRenderOptions.from_config. DurationSeconds/FPS are clamped by
// FrameCount and RenderAnimated.
type Options struct {
	Width, Height int
	Style         string // spotlight|mosaic|mosaic_focus|split|triptych|filmstrip|diagonal|echo|wedge|duo|stack|editorial|panorama|cinema
	Title         string
	Subtitle      string
	// ShowLibraryTitle controls the title, subtitle, accent bar and lower-left
	// background scrim. ShowItemCount controls the "N ITEMS" pill. Like
	// upstream, the badge is independent of ShowLibraryTitle; with both false
	// no overlay or text is drawn.
	ShowLibraryTitle, ShowItemCount bool
	ItemCount                       int
	ZHFontPreset, ENFontPreset      string
	ZHFontSize, ENFontSize          int
	BackgroundColor                 string
	BlurRadius                      int
	BackgroundMode                  string // solid|blurred|gradient
	TextFinish                      string // clean|shadow|silver
	BackgroundMix                   int
	BackgroundLight                 int
	BackgroundGrain                 int
	// JPEGQuality is normalised and clamped for the caller's encoder; RenderStatic
	// returns pixels and does not itself encode.
	JPEGQuality        int
	AnimationDirection string // up|down|alternate
	// AnimationFormat and AnimationColors are informational for the caller's
	// encoder. Frame generation uses the style and AnimationDirection.
	AnimationFormat      string
	AnimationColors      int
	DurationSeconds, FPS int
	FontDir              string // optional user font directory
}

// Renderer is a reusable, configured cover renderer. It is safe for
// concurrent use; rendering calls are serialised because rasterizer faces are
// stateful.
type Renderer struct {
	mu    sync.Mutex
	opts  Options
	fonts *fontResolver
}

// New creates a Renderer for opts. Width/Height of zero mean the upstream
// defaults (1920x1080); negative dimensions are rejected. Style aliases are
// not accepted here: unknown styles fall back to mosaic, matching
// CoverRenderOptions.from_config.
func New(opts Options) (*Renderer, error) {
	opts = normalizeOptions(opts)
	if opts.Width <= 0 || opts.Height <= 0 {
		return nil, errors.New("封面宽高必须为正数")
	}
	return &Renderer{
		opts:  opts,
		fonts: newFontResolver(opts.FontDir),
	}, nil
}

// Styles returns the 14 supported internal style names in canonical order.
func Styles() []string {
	out := make([]string, len(styleOrder))
	copy(out, styleOrder)
	return out
}

// Size reports the output dimensions used by RenderStatic and RenderAnimated.
func (r *Renderer) Size() (int, int) {
	return r.opts.Width, r.opts.Height
}

// FrameCount returns min(500, clamp(DurationSeconds, 2, 60) *
// clamp(FPS, 1, 30)), exactly as upstream's animation frame budget.
func (r *Renderer) FrameCount() int {
	seconds := clampInt(r.opts.DurationSeconds, 2, 60)
	fps := clampInt(r.opts.FPS, 1, 30)
	count := seconds * fps
	if count > 500 {
		count = 500
	}
	return count
}

func normalizeOptions(opts Options) Options {
	if opts.Width == 0 {
		opts.Width = 1920
	}
	if opts.Height == 0 {
		opts.Height = 1080
	}
	if opts.Style == "" || !styleSet[opts.Style] {
		opts.Style = StyleMosaic
	}
	opts.BackgroundColor = strings.TrimSpace(opts.BackgroundColor)
	opts.BlurRadius = clampInt(opts.BlurRadius, 0, 80)
	opts.ZHFontPreset = strings.TrimSpace(opts.ZHFontPreset)
	if opts.ZHFontPreset == "" {
		opts.ZHFontPreset = "wendao"
	}
	opts.ENFontPreset = strings.TrimSpace(opts.ENFontPreset)
	if opts.ENFontPreset == "" {
		opts.ENFontPreset = "emblemaone"
	}
	if opts.ZHFontSize == 0 {
		opts.ZHFontSize = 170
	}
	opts.ZHFontSize = clampInt(opts.ZHFontSize, 20, 400)
	if opts.ENFontSize == 0 {
		opts.ENFontSize = 75
	}
	opts.ENFontSize = clampInt(opts.ENFontSize, 12, 240)
	if opts.BackgroundMode == "" {
		opts.BackgroundMode = "blurred"
	}
	if opts.TextFinish == "" {
		opts.TextFinish = "shadow"
	}
	opts.BackgroundMix = clampInt(opts.BackgroundMix, 0, 100)
	opts.BackgroundLight = clampInt(opts.BackgroundLight, 0, 100)
	opts.BackgroundGrain = clampInt(opts.BackgroundGrain, 0, 10)
	if opts.JPEGQuality == 0 {
		opts.JPEGQuality = 92
	}
	opts.JPEGQuality = clampInt(opts.JPEGQuality, 75, 96)
	if opts.AnimationDirection == "" {
		opts.AnimationDirection = "up"
	}
	if opts.AnimationFormat == "" {
		opts.AnimationFormat = "gif"
	}
	if opts.AnimationColors != 256 {
		opts.AnimationColors = 192
	}
	opts.DurationSeconds = clampInt(opts.DurationSeconds, 2, 60)
	opts.FPS = clampInt(opts.FPS, 1, 30)
	return opts
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
