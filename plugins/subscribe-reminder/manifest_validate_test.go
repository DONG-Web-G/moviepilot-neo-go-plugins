package main

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestLoadAndValidate(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile(manifest.yaml) 失败: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Manifest.Validate() 失败: %v", err)
	}
}
