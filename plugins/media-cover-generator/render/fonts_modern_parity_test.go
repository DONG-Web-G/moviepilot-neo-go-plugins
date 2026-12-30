package render

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModernPresetUsesRegularFontPathRegardlessOfBold(t *testing.T) {
	dir := t.TempDir()
	sysDir := filepath.Join(dir, "sys")
	userDir := filepath.Join(dir, "user")
	if err := os.MkdirAll(sysDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"NotoSansCJK-Regular.ttc", "NotoSansCJK-Bold.ttc"} {
		if err := os.WriteFile(filepath.Join(sysDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := newFontResolver(userDir)
	r.systemDirs = []string{sysDir}
	refBold, err := r.resolve("modern", true)
	if err != nil {
		t.Fatal(err)
	}
	if refBold.name != "" || filepath.Base(refBold.path) != "NotoSansCJK-Regular.ttc" {
		t.Fatalf("modern bold 应使用 font_path Regular（上游 _load_font），got=%+v", refBold)
	}

	rEmpty := newFontResolver("")
	rEmpty.systemDirs = nil
	refFallback, err := rEmpty.resolve("modern", true)
	if err != nil || !refFallback.embedded || refFallback.name != systemCJKFallback {
		t.Fatalf("无系统字体时 modern 应回退内置 Regular Noto: %+v err=%v", refFallback, err)
	}
}

func TestCopyGeometryTablesMatchUpstream(t *testing.T) {
	wantWidth := map[string]float64{
		StyleDiagonal: 0.35, StyleDuo: 0.36, StyleStack: 0.36, StyleEcho: 0.35,
		StyleWedge: 0.35, StyleEditorial: 0.27, StylePanorama: 0.86, StyleCinema: 0.78,
		StyleFilmstrip: 0.22,
	}
	wantBaseline := map[string]float64{
		StyleDiagonal: 0.44, StyleDuo: 0.45, StyleStack: 0.45, StyleEcho: 0.44,
		StyleWedge: 0.44, StyleEditorial: 0.43, StylePanorama: 0.70,
	}
	for k, v := range wantWidth {
		if copyWidthByStyle[k] != v {
			t.Fatalf("copyWidth[%s]=%v want %v", k, copyWidthByStyle[k], v)
		}
	}
	for k, v := range wantBaseline {
		if copyBaselineByStyle[k] != v {
			t.Fatalf("copyBaseline[%s]=%v want %v", k, copyBaselineByStyle[k], v)
		}
	}
}
