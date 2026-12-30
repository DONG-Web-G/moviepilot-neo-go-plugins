package main

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	coverenc "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/encoding"
	coverrender "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/render"
)

const wedgeSampleTTL = 10 * time.Minute

// sampleAssetsDir 定位随安装包分发的样例子目录（ui/assets/samples）。
// 宿主中二进制与 ui/ 位于同一插件目录；本地测试时回退到包目录（go test 工作目录）。
func sampleAssetsDir() (string, error) {
	candidates := make([]string, 0, 3)
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "ui", "assets", "samples"))
	}
	candidates = append(candidates, filepath.Join("ui", "assets", "samples"))
	for _, dir := range candidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir, nil
		}
	}
	return "", errors.New("样例素材目录缺失")
}

func readBundledSample(name string) ([]byte, error) {
	dir, err := sampleAssetsDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, errors.New("样例素材缺失")
	}
	return data, nil
}

// sampleImage 返回 /sample 所需图片：静态/动态样例优先使用上游随包样例；
// animated_wedge 与上游一致为现场生成（缓存 10 分钟）。
func (p *Plugin) sampleImage(ctx context.Context, style, variant string) ([]byte, string, error) {
	style = strings.TrimSpace(style)
	if style == "" {
		style = styleMulti
	}
	variant = strings.TrimSpace(variant)
	if variant == "" {
		variant = "1"
	}
	switch style {
	case "animated", "animated_diagonal", "animated_wedge":
		if style == "animated_wedge" {
			return p.wedgeSample(ctx)
		}
		name := "sample-animated.webp"
		if style == "animated_diagonal" {
			name = "sample-animated-diagonal.webp"
		}
		data, err := readBundledSample(name)
		if err != nil {
			return nil, "", errors.New("动态样例缺失")
		}
		return data, "image/webp", nil
	default:
		var name string
		if style == styleMulti {
			switch variant {
			case "1":
				name = "variant-grid.jpg"
			case "2":
				name = "variant-focus.jpg"
			case "3":
				name = "variant-split.jpg"
			case "4":
				name = "variant-triptych.jpg"
			default:
				return nil, "", errors.New("未知封面样式")
			}
		} else {
			if _, ok := map[string]bool{
				styleSingle: true, stylePoster: true, styleDiagonal: true, styleEcho: true,
				styleWedge: true, styleDuo: true, styleStack: true, styleEditorial: true,
				stylePanorama: true, styleCinema: true,
			}[style]; !ok {
				return nil, "", errors.New("未知封面样式")
			}
			name = "sample-" + style + ".jpg"
		}
		data, err := readBundledSample(name)
		if err != nil {
			return nil, "", errors.New("静态样例缺失")
		}
		return data, "image/jpeg", nil
	}
}

func (p *Plugin) wedgeSample(ctx context.Context) ([]byte, string, error) {
	p.wedgeSampleMu.Lock()
	if len(p.wedgeSampleData) > 0 && p.now().Sub(p.wedgeSampleAt) < wedgeSampleTTL {
		data := p.wedgeSampleData
		p.wedgeSampleMu.Unlock()
		return data, "image/webp", nil
	}
	p.wedgeSampleMu.Unlock()

	sources := coverrender.SampleSources()
	if len(sources) > 3 {
		sources = sources[:3]
	}
	if len(sources) == 0 {
		return nil, "", errors.New("样例源图缺失")
	}
	opts := coverrender.Options{
		Width: 1280, Height: 720, Style: "wedge",
		Title: "电影典藏", Subtitle: "MOVIE COLLECTION",
		ShowLibraryTitle: true, ShowItemCount: false, ItemCount: 0,
		ZHFontPreset: "wendao", ENFontPreset: "emblemaone", ZHFontSize: 170, ENFontSize: 75,
		BackgroundMode: "blurred", TextFinish: "shadow", BlurRadius: 32,
		BackgroundMix: 80, BackgroundLight: 35, BackgroundGrain: 3,
		AnimationDirection: "up", JPEGQuality: 92, DurationSeconds: 6, FPS: 12,
		AnimationFormat: "webp",
	}
	renderer, err := coverrender.New(opts)
	if err != nil {
		return nil, "", err
	}
	_, tempDir := p.dataPaths()
	encOpts := coverenc.Options{
		Width: 1280, Height: 720, Format: "webp", GIFColors: 192,
		Seconds: 6, FrameCount: 6 * 12, FFmpegPath: coverenc.DetectFFmpeg(),
		TempDir: tempDir, Timeout: 15 * time.Minute, MaxBytes: 20 << 20,
	}
	data, err := coverenc.EncodeAnimated(ctx, encOpts, func(emit func(int, image.Image) error) error {
		return renderer.RenderAnimated(ctx, sources, emit)
	})
	if err != nil {
		return nil, "", err
	}
	p.wedgeSampleMu.Lock()
	p.wedgeSampleData = data
	p.wedgeSampleAt = p.now()
	p.wedgeSampleMu.Unlock()
	return data, "image/webp", nil
}
