package main

import (
	"path/filepath"

	coverrender "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/render"
)

// buildRenderOptions 把插件配置映射为渲染子包 Options。
func buildRenderOptions(cfg Config, title, subtitle string, itemCount, width, height int, fontDir string, jpegQuality int) coverrender.Options {
	style, _ := cfg.StyleInfo()
	return coverrender.Options{
		Width:              width,
		Height:             height,
		Style:              style,
		Title:              title,
		Subtitle:           subtitle,
		ShowLibraryTitle:   cfg.ShowLibraryTitle,
		ShowItemCount:      cfg.ShowItemCount,
		ItemCount:          itemCount,
		ZHFontPreset:       cfg.ZHFontPreset,
		ENFontPreset:       cfg.ENFontPreset,
		ZHFontSize:         cfg.ZHFontSize,
		ENFontSize:         cfg.ENFontSize,
		BackgroundColor:    cfg.BackgroundColor,
		BlurRadius:         cfg.BlurRadius,
		BackgroundMode:     cfg.BackgroundMode,
		TextFinish:         cfg.TextFinish,
		BackgroundMix:      cfg.BackgroundMix,
		BackgroundLight:    cfg.BackgroundLight,
		BackgroundGrain:    cfg.BackgroundGrain,
		JPEGQuality:        jpegQuality,
		AnimationDirection: cfg.AnimationDirection,
		AnimationFormat:    cfg.EffectiveFormat(),
		AnimationColors:    cfg.AnimationColors,
		DurationSeconds:    cfg.AnimationDuration,
		FPS:                cfg.AnimationFPS,
		FontDir:            fontDir,
	}
}

func (p *Plugin) fontDir() string {
	dataDir, _ := p.dataPaths()
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "fonts")
}
