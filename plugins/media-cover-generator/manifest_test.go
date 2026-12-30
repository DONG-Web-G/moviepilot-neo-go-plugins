package main

import (
	"os"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestMatchesBuiltinAndFile(t *testing.T) {
	loaded, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("load manifest.yaml: %v", err)
	}
	builtin := builtinManifest()
	builtin.Normalize()
	if loaded.ID != builtin.ID || loaded.Name != builtin.Name || loaded.Version != pluginVersion {
		t.Errorf("manifest identity mismatch: loaded=%+v builtin=%+v", loaded, builtin)
	}
	if loaded.MinCoreVersion != minCoreVer || loaded.Binary != pluginBinary || loaded.Order != pluginOrder || loaded.AuthLevel != 1 {
		t.Errorf("manifest core fields mismatch: %+v", loaded)
	}
	if !reflect.DeepEqual(loaded.Permissions, builtin.Permissions) {
		t.Errorf("permissions mismatch: %v vs %v", loaded.Permissions, builtin.Permissions)
	}
	if !reflect.DeepEqual(loaded.Events, builtin.Events) {
		t.Errorf("events mismatch: %v vs %v", loaded.Events, builtin.Events)
	}
	if !reflect.DeepEqual(loaded.Requires, builtin.Requires) || !reflect.DeepEqual(loaded.Resources, builtin.Resources) {
		t.Errorf("requires/resources mismatch: %+v vs %+v", loaded.Requires, builtin.Requires)
	}
	if !reflect.DeepEqual(loaded.ActionRoutes, builtin.ActionRoutes) {
		t.Errorf("action routes mismatch: %+v vs %+v", loaded.ActionRoutes, builtin.ActionRoutes)
	}
	if loaded.UI.Mode != pluginsdk.RenderModeHybrid || loaded.UI.IframeEntry != "ui/index.html" || loaded.UI.MountProtocol != "iframe" {
		t.Errorf("ui spec mismatch: %+v", loaded.UI)
	}
	if loaded.HTTPProxy.Enabled != true || loaded.HTTPProxy.MaxBodyMB != 4 || loaded.HTTPProxy.MaxConcurrency != 4 {
		t.Errorf("http proxy mismatch: %+v", loaded.HTTPProxy)
	}
	if _, err := os.Stat(loaded.Icon); err != nil {
		t.Errorf("icon missing: %v", err)
	}
	if _, err := os.Stat(loaded.UI.IframeEntry); err != nil {
		t.Errorf("iframe entry missing: %v", err)
	}
}

func TestPluginManifestAndRuntimeStatus(t *testing.T) {
	p := NewPlugin()
	if m := p.Manifest(); m.ID != pluginID || m.Version != pluginVersion {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	enabled, nav, crons := p.RuntimeStatus(nil)
	if !enabled || nav != nil || len(crons) != 0 {
		t.Fatalf("runtime status disabled config should have no cron: %v %v %+v", enabled, nav, crons)
	}
	p.cfg.Enabled = true
	p.cfg.Cron = ""
	_, _, crons = p.RuntimeStatus(nil)
	if len(crons) != 1 || crons[0].Expr != defaultCronExpr || crons[0].Action != "/generate" {
		t.Fatalf("default cron: %+v", crons)
	}
	p.cfg.Cron = "*/15 * * * *"
	_, _, crons = p.RuntimeStatus(nil)
	if len(crons) != 1 || crons[0].Expr != "*/15 * * * *" {
		t.Fatalf("configured cron: %+v", crons)
	}
}
