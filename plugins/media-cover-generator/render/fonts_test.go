package render

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFontPresetsLoad(t *testing.T) {
	renderer, err := New(testOptions(StyleMosaic))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	presets := []string{
		"wendao", "cuyasong", "modern", "bold", "serif",
		"emblemaone", "melete", "phosphate", "josefinsans", "lilitaone", "monoton", "plaster",
		"inter", "cinema", "editorial",
	}
	for _, preset := range presets {
		for _, bold := range []bool{false, true} {
			face, err := renderer.fonts.face(preset, bold, 48)
			if err != nil {
				t.Fatalf("preset %s bold=%v: %v", preset, bold, err)
			}
			width, height, _, _ := textMetrics(face, "Cinema 中文")
			if width == 0 || height == 0 {
				t.Fatalf("preset %s bold=%v measured empty ink for sample text", preset, bold)
			}
		}
	}
}

func TestFontPresetsRender(t *testing.T) {
	sources := testSources(t)
	zhPresets := map[string]bool{"wendao": true, "cuyasong": true, "modern": true, "bold": true, "serif": true}
	enPresets := []string{
		"emblemaone", "melete", "phosphate", "josefinsans", "lilitaone", "monoton", "plaster",
		"inter", "cinema", "editorial",
	}
	presets := append([]string{"wendao", "cuyasong", "modern", "bold", "serif"}, enPresets...)
	for _, preset := range presets {
		preset := preset
		t.Run(preset, func(t *testing.T) {
			opts := testOptions(StyleSpotlight)
			opts.Width, opts.Height = 240, 135
			opts.ShowItemCount = false
			opts.BackgroundMode = "solid"
			opts.BackgroundGrain = 0
			opts.Subtitle = "Movie Collection"
			if zhPresets[preset] {
				opts.ZHFontPreset = preset
			} else {
				opts.ENFontPreset = preset
			}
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

func TestBundledFontResolution(t *testing.T) {
	resolver := newFontResolver("")
	for preset, want := range map[string]string{
		"wendao":      "WenDaoChaoHei.ttf",
		"cuyasong":    "FZCYSJW.TTF",
		"phosphate":   "Phosphate.ttf",
		"emblemaone":  "EmblemaOne-Regular.ttf",
		"melete":      "Melete-Regular.otf",
		"josefinsans": "JosefinSans[wght].ttf",
		"lilitaone":   "LilitaOne-Regular.ttf",
		"monoton":     "Monoton-Regular.ttf",
		"plaster":     "Plaster-Regular.ttf",
	} {
		ref, err := resolver.resolve(preset, false)
		if err != nil {
			t.Fatalf("resolve(%s): %v", preset, err)
		}
		if !ref.embedded || ref.name != want {
			t.Fatalf("resolve(%s) = embedded=%v name=%q, want bundled %q", preset, ref.embedded, ref.name, want)
		}
	}
}

func TestFontDirOverridesOptionalFont(t *testing.T) {
	data, err := readEmbeddedFont("FZCYSJW.TTF")
	if err != nil {
		t.Fatalf("read embedded font: %v", err)
	}
	fontDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(fontDir, "FZCuYaSongS-B-GB.ttf"), data, 0o600); err != nil {
		t.Fatalf("write user font: %v", err)
	}
	resolver := newFontResolver(fontDir)
	ref, err := resolver.resolve("cuyasong", true)
	if err != nil {
		t.Fatalf("resolve(cuyasong): %v", err)
	}
	if ref.embedded || filepath.Dir(ref.path) != fontDir || filepath.Base(ref.path) != "FZCuYaSongS-B-GB.ttf" {
		t.Fatalf("cuyasong did not prefer FontDir: %+v", ref)
	}
	if _, err := loadParsedFont(ref); err != nil {
		t.Fatalf("user cuyasong font does not parse: %v", err)
	}
}

func TestSystemFontResolutionAndNotoFallback(t *testing.T) {
	// If the host has a matching system font, the system-family presets use it
	// first.
	data, err := readEmbeddedFont("WenDaoChaoHei.ttf")
	if err != nil {
		t.Fatalf("read embedded font: %v", err)
	}
	systemDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(systemDir, "arial.ttf"), data, 0o600); err != nil {
		t.Fatalf("write fake system font: %v", err)
	}
	resolver := newFontResolver("")
	resolver.systemDirs = []string{systemDir}
	ref, err := resolver.resolve("inter", false)
	if err != nil {
		t.Fatalf("resolve(inter): %v", err)
	}
	if ref.embedded || filepath.Dir(ref.path) != systemDir {
		t.Fatalf("inter did not prefer the discovered system font: %+v", ref)
	}

	// With no system fonts at all, the system-family presets fall back to the
	// bundled Noto CJK regular (including their bold variants).
	fallback := newFontResolver("")
	fallback.systemDirs = nil
	for _, preset := range []string{"modern", "bold", "serif", "inter", "cinema", "editorial", "unknown-preset"} {
		ref, err := fallback.resolve(preset, true)
		if err != nil {
			t.Fatalf("fallback resolve(%s): %v", preset, err)
		}
		if !ref.embedded || ref.name != systemCJKFallback {
			t.Fatalf("fallback resolve(%s) = %+v, want bundled %s", preset, ref, systemCJKFallback)
		}
		if _, err := loadParsedFont(ref); err != nil {
			t.Fatalf("bundled Noto fallback does not parse: %v", err)
		}
	}
}
