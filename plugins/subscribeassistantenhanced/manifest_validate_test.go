package main

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestValidateAndFrozenVersion(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile(manifest.yaml) failed: %v", err)
	}
	if m == nil {
		t.Fatal("manifest is nil")
	}
	if m.Version != pluginVersion {
		t.Fatalf("manifest version must stay 0.9.32 (release bump is handled centrally), got %q", m.Version)
	}
	if m.MinCoreVersion != "1.0.16" {
		t.Fatalf("min_core_version must stay 1.0.16, got %q", m.MinCoreVersion)
	}
	if len(m.Hooks) != 7 {
		t.Fatalf("expected 7 declared sync hooks, got %d", len(m.Hooks))
	}
	if !m.HTTPProxy.Enabled {
		t.Fatal("http_proxy must stay enabled for custom iframe UI")
	}
}
