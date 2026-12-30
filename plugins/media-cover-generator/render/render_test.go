package render

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"sync"
	"testing"
)

func testOptions(style string) Options {
	return Options{
		Width:              320,
		Height:             180,
		Style:              style,
		Title:              "电影典藏",
		Subtitle:           "Movie Collection",
		ShowLibraryTitle:   true,
		ShowItemCount:      true,
		ItemCount:          128,
		ZHFontPreset:       "wendao",
		ENFontPreset:       "emblemaone",
		ZHFontSize:         170,
		ENFontSize:         75,
		BackgroundMode:     "blurred",
		TextFinish:         "shadow",
		BackgroundMix:      80,
		BackgroundLight:    35,
		BackgroundGrain:    3,
		JPEGQuality:        92,
		AnimationDirection: "up",
		AnimationFormat:    "gif",
		AnimationColors:    192,
		DurationSeconds:    2,
		FPS:                3,
	}
}

func testSources(t *testing.T) [][]byte {
	t.Helper()
	sources := SampleSources()
	if len(sources) != 8 {
		t.Fatalf("SampleSources() returned %d images, want 8", len(sources))
	}
	return sources
}

func imageDigest(img image.Image) string {
	hash := sha256.New()
	bounds := img.Bounds()
	hash.Write([]byte{byte(bounds.Dx()), byte(bounds.Dx() >> 8), byte(bounds.Dy()), byte(bounds.Dy() >> 8)})
	if rgba, ok := img.(*image.RGBA); ok {
		hash.Write(rgba.Pix)
	} else {
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				hash.Write([]byte{c.R, c.G, c.B, c.A})
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func requireSize(t *testing.T, img image.Image, width, height int) {
	t.Helper()
	if img == nil {
		t.Fatal("rendered image is nil")
	}
	if got := img.Bounds().Size(); got.X != width || got.Y != height {
		t.Fatalf("image size = %dx%d, want %dx%d", got.X, got.Y, width, height)
	}
}

func requireOpaque(t *testing.T, img image.Image) {
	t.Helper()
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			_, _, _, alpha := img.At(x, y).RGBA()
			if alpha != 0xffff {
				t.Fatalf("pixel (%d,%d) alpha = %d, want opaque", x, y, alpha)
			}
		}
	}
}

func requireVaried(t *testing.T, img image.Image) {
	t.Helper()
	bounds := img.Bounds()
	first := color.NRGBAModel.Convert(img.At(bounds.Min.X, bounds.Min.Y)).(color.NRGBA)
	same := true
	for y := bounds.Min.Y; y < bounds.Max.Y && same; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA) != first {
				same = false
				break
			}
		}
	}
	if same {
		t.Fatal("rendered image is a single flat colour")
	}
}

func TestSampleSources(t *testing.T) {
	sources := testSources(t)
	for index, source := range sources {
		if len(source) < 1000 {
			t.Fatalf("source %d is unexpectedly small (%d bytes)", index, len(source))
		}
		img, err := decodeSource(source)
		if err != nil {
			t.Fatalf("source %d does not decode: %v", index, err)
		}
		if img.Bounds().Dx() < 100 || img.Bounds().Dy() < 100 {
			t.Fatalf("source %d decoded to tiny size %v", index, img.Bounds().Size())
		}
	}
}

func TestStylesList(t *testing.T) {
	want := []string{
		"spotlight", "mosaic", "mosaic_focus", "split", "triptych", "filmstrip",
		"diagonal", "echo", "wedge", "duo", "stack", "editorial", "panorama", "cinema",
	}
	got := Styles()
	if len(got) != len(want) {
		t.Fatalf("Styles() has %d names, want %d", len(got), len(want))
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("Styles()[%d] = %q, want %q", index, got[index], want[index])
		}
	}
}

func TestStaticAllStyles(t *testing.T) {
	sources := testSources(t)
	digests := make(map[string]string, len(Styles()))
	for _, style := range Styles() {
		style := style
		t.Run(style, func(t *testing.T) {
			opts := testOptions(style)
			renderer, err := New(opts)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			img, err := renderer.RenderStatic(sources)
			if err != nil {
				t.Fatalf("RenderStatic: %v", err)
			}
			requireSize(t, img, opts.Width, opts.Height)
			requireOpaque(t, img)
			requireVaried(t, img)
			digest := imageDigest(img)
			digests[style] = digest
			again, err := renderer.RenderStatic(sources)
			if err != nil {
				t.Fatalf("RenderStatic (repeat): %v", err)
			}
			if got := imageDigest(again); got != digest {
				t.Fatalf("%s rendering is not deterministic: %s != %s", style, got, digest)
			}
		})
	}
	seen := make(map[string]string, len(digests))
	for style, digest := range digests {
		if previous, ok := seen[digest]; ok {
			t.Fatalf("styles %q and %q produced identical images", previous, style)
		}
		seen[digest] = style
	}
}

func TestStaticSingleSource(t *testing.T) {
	sources := testSources(t)[:1]
	for _, style := range Styles() {
		style := style
		t.Run(style, func(t *testing.T) {
			opts := testOptions(style)
			opts.Width, opts.Height = 240, 135
			renderer, err := New(opts)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			img, err := renderer.RenderStatic(sources)
			if err != nil {
				t.Fatalf("RenderStatic: %v", err)
			}
			requireSize(t, img, opts.Width, opts.Height)
			requireVaried(t, img)
		})
	}
}

func TestShowFlags(t *testing.T) {
	sources := testSources(t)
	render := func(t *testing.T, mutate func(*Options)) string {
		t.Helper()
		opts := testOptions(StyleMosaic)
		opts.Width, opts.Height = 320, 180
		mutate(&opts)
		renderer, err := New(opts)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		img, err := renderer.RenderStatic(sources)
		if err != nil {
			t.Fatalf("RenderStatic: %v", err)
		}
		return imageDigest(img)
	}

	// Changing the title affects a normal cover.
	titleA := render(t, func(o *Options) { o.Title = "ALPHA" })
	titleB := render(t, func(o *Options) { o.Title = "BRAVO" })
	if titleA == titleB {
		t.Fatal("title change had no effect with ShowLibraryTitle=true")
	}

	// With both flags off neither title nor badge may be painted.
	hiddenA := render(t, func(o *Options) {
		o.ShowLibraryTitle = false
		o.ShowItemCount = false
		o.Title = "ALPHA"
	})
	hiddenB := render(t, func(o *Options) {
		o.ShowLibraryTitle = false
		o.ShowItemCount = false
		o.Title = "BRAVO"
		o.ItemCount = 999
		o.Subtitle = "DIFFERENT"
	})
	if hiddenA != hiddenB {
		t.Fatal("hidden title/subtitle/count still changed the image")
	}

	// The item badge is independent of the library title, as upstream _draw_copy.
	badge1 := render(t, func(o *Options) {
		o.ShowLibraryTitle = false
		o.ShowItemCount = true
		o.Title = "ALPHA"
		o.ItemCount = 1
	})
	badge2 := render(t, func(o *Options) {
		o.ShowLibraryTitle = false
		o.ShowItemCount = true
		o.Title = "BRAVO"
		o.ItemCount = 2
	})
	if badge1 == badge2 {
		t.Fatal("count badge is not independent of the library title")
	}
	countOffA := render(t, func(o *Options) {
		o.ShowLibraryTitle = true
		o.ShowItemCount = false
		o.ItemCount = 1
	})
	countOffB := render(t, func(o *Options) {
		o.ShowLibraryTitle = true
		o.ShowItemCount = false
		o.ItemCount = 999
	})
	if countOffA != countOffB {
		t.Fatal("item count changed the image with ShowItemCount=false")
	}
}

func TestBackgroundColorAndModes(t *testing.T) {
	sources := testSources(t)
	base := testOptions(StyleSpotlight)
	base.Width, base.Height = 320, 180
	base.ShowLibraryTitle = false
	base.ShowItemCount = false
	base.BackgroundGrain = 0
	base.BackgroundLight = 0
	base.BackgroundMode = "solid"
	base.BackgroundColor = "#112233"
	renderer, err := New(base)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	img, err := renderer.RenderStatic(sources)
	if err != nil {
		t.Fatalf("RenderStatic: %v", err)
	}
	got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	if got.R != 0x11 || got.G != 0x22 || got.B != 0x33 {
		t.Fatalf("configured solid background at (0,0) = %#v, want #112233", got)
	}

	// Solid, blurred and gradient backgrounds must be visually different.
	digests := map[string]string{}
	for _, mode := range []string{"solid", "blurred", "gradient"} {
		opts := base
		opts.BackgroundMode = mode
		opts.BackgroundColor = ""
		opts.BackgroundGrain = 3
		opts.BackgroundLight = 35
		opts.BackgroundMix = 80
		opts.BlurRadius = 24
		r, err := New(opts)
		if err != nil {
			t.Fatalf("New(%s): %v", mode, err)
		}
		result, err := r.RenderStatic(sources)
		if err != nil {
			t.Fatalf("RenderStatic(%s): %v", mode, err)
		}
		requireVaried(t, result)
		digests[mode] = imageDigest(result)
	}
	if digests["solid"] == digests["blurred"] || digests["solid"] == digests["gradient"] || digests["blurred"] == digests["gradient"] {
		t.Fatalf("background modes did not produce distinct images: %#v", digests)
	}
}

func TestTextFinishesDiffer(t *testing.T) {
	sources := testSources(t)
	digests := map[string]string{}
	for _, finish := range []string{"clean", "shadow", "silver"} {
		opts := testOptions(StyleSpotlight)
		opts.Width, opts.Height = 320, 180
		opts.TextFinish = finish
		opts.BackgroundMode = "solid"
		opts.BackgroundGrain = 0
		renderer, err := New(opts)
		if err != nil {
			t.Fatalf("New(%s): %v", finish, err)
		}
		img, err := renderer.RenderStatic(sources)
		if err != nil {
			t.Fatalf("RenderStatic(%s): %v", finish, err)
		}
		digests[finish] = imageDigest(img)
	}
	if digests["clean"] == digests["shadow"] || digests["clean"] == digests["silver"] || digests["shadow"] == digests["silver"] {
		t.Fatalf("text finishes did not produce distinct images: %#v", digests)
	}
}

func TestStaticIgnoresAnimationOptions(t *testing.T) {
	sources := testSources(t)
	base := testOptions(StyleDiagonal)
	base.Width, base.Height = 320, 180
	r1, err := New(base)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	img1, err := r1.RenderStatic(sources)
	if err != nil {
		t.Fatalf("RenderStatic: %v", err)
	}

	changed := base
	changed.AnimationDirection = "down"
	changed.AnimationFormat = "apng"
	changed.AnimationColors = 256
	changed.DurationSeconds = 60
	changed.FPS = 30
	r2, err := New(changed)
	if err != nil {
		t.Fatalf("New(changed): %v", err)
	}
	img2, err := r2.RenderStatic(sources)
	if err != nil {
		t.Fatalf("RenderStatic(changed): %v", err)
	}
	if imageDigest(img1) != imageDigest(img2) {
		t.Fatal("animation options changed a static render")
	}
}

func TestNormalizeAndFrameCount(t *testing.T) {
	renderer, err := New(Options{})
	if err != nil {
		t.Fatalf("New(Options{}): %v", err)
	}
	if width, height := renderer.Size(); width != 1920 || height != 1080 {
		t.Fatalf("default size = %dx%d, want 1920x1080", width, height)
	}
	if renderer.opts.Style != StyleMosaic {
		t.Fatalf("default style = %q, want mosaic", renderer.opts.Style)
	}
	if renderer.opts.ZHFontPreset != "wendao" || renderer.opts.ENFontPreset != "emblemaone" {
		t.Fatalf("default fonts = %q/%q", renderer.opts.ZHFontPreset, renderer.opts.ENFontPreset)
	}
	if renderer.opts.BackgroundMode != "blurred" || renderer.opts.TextFinish != "shadow" {
		t.Fatalf("default modes = %q/%q", renderer.opts.BackgroundMode, renderer.opts.TextFinish)
	}

	for _, tc := range []struct {
		duration, fps, want int
	}{
		{0, 0, 2},
		{1, 1, 2},
		{2, 1, 2},
		{6, 12, 72},
		{60, 30, 500},
		{100, 100, 500},
	} {
		opts := testOptions(StyleFilmstrip)
		opts.DurationSeconds, opts.FPS = tc.duration, tc.fps
		r, err := New(opts)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if got := r.FrameCount(); got != tc.want {
			t.Fatalf("FrameCount(duration=%d,fps=%d) = %d, want %d", tc.duration, tc.fps, got, tc.want)
		}
	}

	if _, err := New(Options{Width: -1, Height: 100}); err == nil {
		t.Fatal("New accepted a negative width")
	}
	if _, err := New(Options{Width: 100, Height: -1}); err == nil {
		t.Fatal("New accepted a negative height")
	}
}

func TestClamps(t *testing.T) {
	opts := Options{
		Width: 320, Height: 180, Style: "not-a-style",
		BlurRadius: -5, ZHFontSize: 9999, ENFontSize: 1,
		BackgroundMix: 200, BackgroundLight: -4, BackgroundGrain: 99,
		JPEGQuality: 3, AnimationColors: 7, AnimationDirection: "", DurationSeconds: 1000, FPS: 99,
	}
	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := renderer.opts
	if got.Style != StyleMosaic {
		t.Fatalf("invalid style = %q, want mosaic", got.Style)
	}
	if got.BlurRadius != 0 || got.BackgroundMix != 100 || got.BackgroundLight != 0 || got.BackgroundGrain != 10 {
		t.Fatalf("background clamps wrong: %+v", got)
	}
	if got.ZHFontSize != 400 || got.ENFontSize != 12 || got.JPEGQuality != 75 {
		t.Fatalf("typography/quality clamps wrong: zh=%d en=%d jpeg=%d", got.ZHFontSize, got.ENFontSize, got.JPEGQuality)
	}
	if got.AnimationColors != 192 || got.AnimationDirection != "up" {
		t.Fatalf("animation norm wrong: colors=%d direction=%q", got.AnimationColors, got.AnimationDirection)
	}
	if got.DurationSeconds != 60 || got.FPS != 30 {
		t.Fatalf("animation timing clamps wrong: duration=%d fps=%d", got.DurationSeconds, got.FPS)
	}
}

func TestConcurrentRenderStatic(t *testing.T) {
	sources := testSources(t)
	opts := testOptions(StyleMosaic)
	opts.Width, opts.Height = 160, 90
	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			img, err := renderer.RenderStatic(sources)
			if err != nil {
				errs <- err
				return
			}
			if img.Bounds().Dx() != 160 || img.Bounds().Dy() != 90 {
				errs <- &sizeError{got: img.Bounds().Size()}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent render: %v", err)
	}
}

type sizeError struct{ got image.Point }

func (e *sizeError) Error() string { return "wrong concurrent render size" }
