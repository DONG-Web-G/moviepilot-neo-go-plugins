package render

import (
	"embed"
	"fmt"
)

// assets embeds the upstream fonts, their licence texts and the eight sample
// source images. The font directory is only searched when a font is actually
// needed, so the 16 MB CJK fallback does not slow down ordinary starts.
//
//go:embed assets/fonts assets/sources
var assets embed.FS

// SampleSources returns the eight embedded source-00..07.jpg images in order.
// Every call returns fresh byte slices, so callers may retain or modify them.
func SampleSources() [][]byte {
	sources := make([][]byte, 0, 8)
	for index := 0; index < 8; index++ {
		data, err := assets.ReadFile(fmt.Sprintf("assets/sources/source-%02d.jpg", index))
		if err != nil {
			continue
		}
		sources = append(sources, data)
	}
	return sources
}

func readEmbeddedFont(name string) ([]byte, error) {
	return assets.ReadFile("assets/fonts/" + name)
}
