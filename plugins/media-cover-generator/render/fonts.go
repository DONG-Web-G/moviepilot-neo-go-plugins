package render

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
)

// Bundled families. Named presets always load their real family and never
// silently substitute another bundled face (upstream fonts.py:_named_font).
var bundledFontFiles = map[string]string{
	"wendao":      "WenDaoChaoHei.ttf",
	"emblemaone":  "EmblemaOne-Regular.ttf",
	"melete":      "Melete-Regular.otf",
	"josefinsans": "JosefinSans[wght].ttf",
	"lilitaone":   "LilitaOne-Regular.ttf",
	"monoton":     "Monoton-Regular.ttf",
	"plaster":     "Plaster-Regular.ttf",
}

// Optional families are searched in FontDir first (matching upstream's
// data_directory("emby-cover-generator")/fonts priority) and then in the
// bundled font directory.
var optionalFontFiles = map[string][]string{
	"cuyasong":  {"FZCuYaSongS-B-GB.ttf", "FZCYSJW.TTF", "FZCYSK.TTF"},
	"phosphate": {"Phosphate-Solid.otf", "Phosphate.ttc", "Phosphate.ttf"},
}

var systemCJKFallback = "NotoSansCJKsc-Regular.otf"

type fontRef struct {
	key      string
	embedded bool
	name     string
	path     string
}

func (r fontRef) read() ([]byte, error) {
	if r.embedded {
		return readEmbeddedFont(r.name)
	}
	return os.ReadFile(r.path)
}

func (r fontRef) display() string {
	if r.embedded {
		return r.name
	}
	return r.path
}

type fontChoice struct {
	preset string
	bold   bool
}

type fontFaceKey struct {
	preset string
	bold   bool
	size   int
}

// fontResolver owns a renderer's face cache and resolves the upstream font
// fallback chain. Parsed font files are cached process-wide: parsing the 16 MB
// CJK fallback is expensive, while faces are cheap but stateful and therefore
// scoped to one resolver (and one lock-holding Renderer).
type fontResolver struct {
	mu         sync.Mutex
	fontDir    string
	systemDirs []string
	faces      map[fontFaceKey]font.Face
	faceErrs   map[fontFaceKey]error
	refs       map[fontChoice]fontRef
	refErrs    map[fontChoice]error
}

func newFontResolver(fontDir string) *fontResolver {
	return &fontResolver{
		fontDir:    fontDir,
		systemDirs: systemFontDirectories(),
		faces:      make(map[fontFaceKey]font.Face),
		faceErrs:   make(map[fontFaceKey]error),
		refs:       make(map[fontChoice]fontRef),
		refErrs:    make(map[fontChoice]error),
	}
}

func (r *fontResolver) face(preset string, bold bool, size int) (font.Face, error) {
	if size < 1 {
		size = 1
	}
	key := fontFaceKey{preset: preset, bold: bold, size: size}
	r.mu.Lock()
	defer r.mu.Unlock()
	if face, ok := r.faces[key]; ok {
		return face, nil
	}
	if err, ok := r.faceErrs[key]; ok {
		return nil, err
	}
	ref, err := r.resolveLocked(preset, bold)
	if err != nil {
		r.faceErrs[key] = err
		return nil, err
	}
	parsed, err := loadParsedFont(ref)
	if err != nil {
		r.faceErrs[key] = err
		return nil, err
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     72,
		Hinting: font.HintingNone,
	})
	if err != nil {
		err = fmt.Errorf("字体 %s 无法创建字形: %w", ref.display(), err)
		r.faceErrs[key] = err
		return nil, err
	}
	r.faces[key] = face
	return face, nil
}

func (r *fontResolver) resolveLocked(preset string, bold bool) (fontRef, error) {
	choice := fontChoice{preset: preset, bold: bold}
	if ref, ok := r.refs[choice]; ok {
		return ref, nil
	}
	if err, ok := r.refErrs[choice]; ok {
		return fontRef{}, err
	}
	ref, err := r.resolve(preset, bold)
	if err != nil {
		r.refErrs[choice] = err
		return fontRef{}, err
	}
	r.refs[choice] = ref
	return ref, nil
}

func embeddedRef(name string) fontRef {
	return fontRef{key: "embed:" + name, embedded: true, name: name}
}

func fileRef(path string) fontRef {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return fontRef{key: "file:" + abs, path: abs}
}

// resolve implements upstream's font selection order:
//  1. cuyasong/phosphate look in FontDir and then bundled assets;
//  2. named bundled presets load their own family;
//  3. system-family presets try upstream font names in common system font
//     directories (the upstream three first, then additional common paths);
//  4. every system-family preset falls back to the bundled Noto CJK regular.
//
// The system step intentionally follows upstream's host-font lookup: a host
// with Arial/Georgia/Impact or Noto installed gets those real families, while a
// minimal container falls back to the bundled Noto. Covers can therefore use
// different system faces on different hosts.
//
// Unknown preset names follow the same system/fallback route as "modern".
func (r *fontResolver) resolve(preset string, bold bool) (fontRef, error) {
	if names, ok := optionalFontFiles[preset]; ok {
		if r.fontDir != "" {
			for _, name := range names {
				path := filepath.Join(r.fontDir, name)
				if isRegularFile(path) {
					return fileRef(path), nil
				}
			}
		}
		for _, name := range names {
			if _, err := readEmbeddedFont(name); err == nil {
				return embeddedRef(name), nil
			}
		}
		label := "粗雅宋"
		if preset == "phosphate" {
			label = "Phosphate"
		}
		return fontRef{}, fmt.Errorf("%s 尚未安装真实字体文件；请安装有权使用的字体，或选择其他字体", label)
	}
	if name, ok := bundledFontFiles[preset]; ok {
		if _, err := readEmbeddedFont(name); err != nil {
			return fontRef{}, fmt.Errorf("字体文件缺失：%s，请重新安装完整插件包", name)
		}
		return embeddedRef(name), nil
	}

	if preset == "modern" {
		// 上游 fonts.py:_load_font：preset=="modern" 优先直接使用 font_path
		// （font_path 来自 system_cjk_font() 或缓存的 NotoSansCJKsc-Regular.otf），
		// 且不随 bold 参数切换成 Bold 家族。
		for _, candidate := range []struct{ dir, name string }{
			{dirAt(r.systemDirs, 0), "NotoSansCJK-Regular.ttc"},
			{dirAt(r.systemDirs, 0), "NotoSansCJKsc-Regular.otf"},
			{dirAt(r.systemDirs, 2), "msyh.ttc"},
		} {
			if candidate.dir != "" {
				path := filepath.Join(candidate.dir, candidate.name)
				if isRegularFile(path) {
					return fileRef(path), nil
				}
			}
		}
		if r.fontDir != "" {
			path := filepath.Join(r.fontDir, "NotoSansCJKsc-Regular.otf")
			if isRegularFile(path) {
				return fileRef(path), nil
			}
		}
		if _, err := readEmbeddedFont(systemCJKFallback); err == nil {
			return embeddedRef(systemCJKFallback), nil
		}
		return fontRef{}, fmt.Errorf("字体文件缺失：%s，请重新安装完整插件包", systemCJKFallback)
	}

	names := presetSystemFontNames(preset, bold)
	names = append(names, fallbackSystemFontNames(bold)...)
	for _, name := range names {
		for _, dir := range r.systemDirs {
			path := filepath.Join(dir, name)
			if isRegularFile(path) {
				return fileRef(path), nil
			}
		}
	}
	if _, err := readEmbeddedFont(systemCJKFallback); err == nil {
		return embeddedRef(systemCJKFallback), nil
	}
	return fontRef{}, fmt.Errorf("字体文件缺失：%s，请重新安装完整插件包", systemCJKFallback)
}

func dirAt(dirs []string, idx int) string {
	if idx >= 0 && idx < len(dirs) {
		return dirs[idx]
	}
	return ""
}

func presetSystemFontNames(preset string, bold bool) []string {
	switch preset {
	case "bold":
		return []string{"NotoSansCJKsc-Bold.otf", "NotoSansCJK-Bold.ttc", "msyhbd.ttc", "simhei.ttf"}
	case "serif":
		if bold {
			return []string{"NotoSerifCJKsc-Bold.otf", "NotoSerifCJK-Bold.ttc", "simsun.ttc"}
		}
		return []string{"NotoSerifCJKsc-Regular.otf", "NotoSerifCJK-Regular.ttc", "simsun.ttc"}
	case "cinema":
		if bold {
			return []string{"impact.ttf", "Arial Narrow Bold.ttf", "DejaVuSansCondensed-Bold.ttf"}
		}
		return []string{"impact.ttf", "Arial Narrow.ttf", "DejaVuSansCondensed.ttf"}
	case "editorial":
		if bold {
			return []string{"georgiab.ttf", "timesbd.ttf", "DejaVuSerif-Bold.ttf"}
		}
		return []string{"georgia.ttf", "times.ttf", "DejaVuSerif.ttf"}
	case "inter":
		if bold {
			return []string{"arialbd.ttf", "DejaVuSans-Bold.ttf"}
		}
		return []string{"arial.ttf", "DejaVuSans.ttf"}
	default:
		return nil
	}
}

func fallbackSystemFontNames(bold bool) []string {
	if bold {
		return []string{
			"NotoSansCJK-Bold.ttc",
			"NotoSansCJKsc-Bold.otf",
			"msyhbd.ttc",
			"DejaVuSans-Bold.ttf",
		}
	}
	return []string{
		"NotoSansCJK-Regular.ttc",
		"NotoSansCJKsc-Regular.otf",
		"msyh.ttc",
		"DejaVuSans.ttf",
	}
}

func systemFontDirectories() []string {
	dirs := []string{
		"/usr/share/fonts/opentype/noto",
		"/usr/share/fonts/truetype/dejavu",
		filepath.Join(windowsFontDir(), "Fonts"),
		"/usr/share/fonts/truetype/noto",
		"/usr/share/fonts/opentype",
		"/usr/share/fonts/truetype",
		"/usr/share/fonts",
		"/usr/local/share/fonts",
		"/Library/Fonts",
		"/System/Library/Fonts",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".fonts"),
			filepath.Join(home, ".local", "share", "fonts"),
			filepath.Join(home, "Library", "Fonts"),
		)
	}
	seen := make(map[string]bool, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		if clean == "." || clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func windowsFontDir() string {
	if windir := os.Getenv("WINDIR"); windir != "" {
		return windir
	}
	return "C:/Windows"
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

var parsedFontCache = struct {
	sync.Mutex
	fonts map[string]*opentype.Font
}{
	fonts: make(map[string]*opentype.Font),
}

func loadParsedFont(ref fontRef) (*opentype.Font, error) {
	parsedFontCache.Lock()
	defer parsedFontCache.Unlock()
	if parsed, ok := parsedFontCache.fonts[ref.key]; ok {
		return parsed, nil
	}
	data, err := ref.read()
	if err != nil {
		return nil, fmt.Errorf("字体文件读取失败：%s: %w", ref.display(), err)
	}
	parsed, err := parseFontBytes(data)
	if err != nil {
		return nil, fmt.Errorf("字体文件解析失败：%s: %w", ref.display(), err)
	}
	parsedFontCache.fonts[ref.key] = parsed
	return parsed, nil
}

func parseFontBytes(data []byte) (*opentype.Font, error) {
	// .ttc/.otc collections begin with "ttcf"; upstream ImageFont.truetype loads
	// the first face for those system files.
	if len(data) >= 4 && string(data[:4]) == "ttcf" {
		collection, err := opentype.ParseCollection(data)
		if err != nil {
			return nil, err
		}
		return collection.Font(0)
	}
	return opentype.Parse(data)
}

// note on Josefin Sans: upstream calls set_variation_by_axes([700 if bold else
// 400]); x/image does not expose variation axes, so the font's default (400)
// is used. In the UI this preset is only offered as a subtitle font, which
// upstream renders at 400, so the visible cover typography matches.
