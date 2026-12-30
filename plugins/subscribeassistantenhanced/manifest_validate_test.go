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
		t.Fatalf("manifest version must match pluginVersion (%s), got %q", pluginVersion, m.Version)
	}
	if m.MinCoreVersion == "" {
		t.Fatal("min_core_version must be declared")
	}
	if len(m.Hooks) != 7 {
		t.Fatalf("expected 7 declared sync hooks, got %d", len(m.Hooks))
	}
	if !m.HTTPProxy.Enabled {
		t.Fatal("http_proxy must stay enabled for custom iframe UI")
	}
}
