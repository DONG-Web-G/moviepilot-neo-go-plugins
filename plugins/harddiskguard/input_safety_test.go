package main

import (
	"math"
	"strings"
	"testing"
)

func TestLegacyDirectoryConfigMigration(t *testing.T) {
	c, err := parseConfigMap(map[string]any{
		"path_mappings": "/seed/one => /upload/one, /seed/two -> /upload/two",
	})
	if err != nil {
		t.Fatalf("path_mappings: %v", err)
	}
	if got, want := c.DirPairs, "/seed/one => /upload/one\n/seed/two => /upload/two"; got != want {
		t.Fatalf("migrated path_mappings=%q want %q", got, want)
	}

	c, err = parseConfigMap(map[string]any{
		"seed_paths":   []any{"/seed/one", "/seed/two"},
		"upload_paths": []any{"/upload/one", "/upload/two"},
	})
	if err != nil {
		t.Fatalf("seed/upload paths: %v", err)
	}
	if got, want := c.DirPairs, "/seed/one => /upload/one\n/seed/two => /upload/two"; got != want {
		t.Fatalf("migrated seed/upload=%q want %q", got, want)
	}

	// An explicitly empty new field must not silently resurrect legacy values.
	c, err = parseConfigMap(map[string]any{
		"dir_pairs":    "",
		"seed_paths":   "/seed/one",
		"upload_paths": "/upload/one",
	})
	if err != nil || c.DirPairs != "" {
		t.Fatalf("explicit empty dir_pairs resurrected legacy config: cfg=%+v err=%v", c, err)
	}

	if _, err := parseConfigMap(map[string]any{
		"seed_paths":   "/seed/one,/seed/two",
		"upload_paths": "/upload/one",
	}); err == nil {
		t.Fatal("mismatched legacy roots accepted")
	}
	if _, err := parseConfigMap(map[string]any{
		"seed_paths":   "relative",
		"upload_paths": "/upload/one",
	}); err == nil {
		t.Fatal("relative legacy seed path accepted")
	}
}

func TestDirectoryPairRejectsInvalidMediaAndCrossRowCycles(t *testing.T) {
	for _, raw := range []string{
		"Show | documentary | /seed/show => /upload/show",
		"/seed/../escape => /upload/escape",
		"/seed/show\x00bad => /upload/show",
		"/seed/show => /upload/show\n/upload/show/child => /other/child",
		"/seed/a => /upload/a\n/upload/a => /seed/a",
	} {
		if _, err := parseDirPairs(raw); err == nil {
			t.Fatalf("unsafe directory mapping accepted: %q", raw)
		}
	}
}

func TestRawTaskPathTraversalAndCasePreservation(t *testing.T) {
	if got := taskSourcePath(map[string]any{
		"save_path":    "/Seed/TV",
		"content_path": "/Seed/TV/Show.Name",
		"name":         "Show.Name",
	}); got != "/Seed/TV/Show.Name" {
		t.Fatalf("content path case changed: %q", got)
	}
	for _, raw := range []string{
		"/seed/../escape",
		"/seed/with\x00nul",
		"/seed/with\nnewline",
		"relative/path",
	} {
		if got := taskSourcePath(map[string]any{"save_path": raw, "name": "movie.mkv"}); got != "" {
			t.Fatalf("unsafe save_path %q produced %q", raw, got)
		}
	}
	if got := taskSourcePath(map[string]any{
		"save_path":    "/seed/TV",
		"content_path": "/seed/TV/../escape",
		"name":         "fallback.mkv",
	}); got != "" {
		t.Fatalf("unsafe content_path fell back to cleaned path: %q", got)
	}
	if got := taskSourcePath(map[string]any{"save_path": "/seed/TV", "name": "../escape"}); got != "" {
		t.Fatalf("unsafe task name produced %q", got)
	}
}

func TestPortablePathValidationAndWindowsCase(t *testing.T) {
	for _, raw := range []string{"/", "C:\\", "/seed/../x", "/seed\x00x", "/seed\nx", "seed/x"} {
		if safeAbsolutePath(raw) {
			t.Fatalf("unsafe absolute path accepted: %q", raw)
		}
	}
	if !safeAbsolutePath(`C:\\Seed\\TV`) {
		t.Fatal("Windows absolute path rejected")
	}
	if got := portableCleanPath(`C:\\Seed\\TV\\Show.Name`); got != "C:/Seed/TV/Show.Name" {
		t.Fatalf("Windows path case/shape changed: %q", got)
	}
	if got := relativeWithin(`C:\\Seed\\TV\\Show.Name`, `c:\\seed\\tv`); got != "Show.Name" {
		t.Fatalf("Windows relative path=%q", got)
	}
}

func TestAddedOnAndFiniteSeedDuration(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  int64
	}{
		{int64(1700000000), 1700000000},
		{"1700000000", 1700000000},
		{float64(1700000000), 1700000000},
		{0, 0}, {-1, 0}, {1.5, 0}, {math.NaN(), 0}, {math.Inf(1), 0}, {"bad", 0},
	} {
		if got := addedOn(map[string]any{"added_on": tc.value}); got != tc.want {
			t.Errorf("addedOn(%v)=%d want %d", tc.value, got, tc.want)
		}
	}
	if got, ok := seedingSeconds(map[string]any{"seeding_time": 0}); !ok || got != 0 {
		t.Fatalf("explicit zero seed time lost: got=%v ok=%v", got, ok)
	}
	for _, value := range []any{math.NaN(), math.Inf(1), "NaN", "Inf"} {
		if _, ok := seedingSeconds(map[string]any{"seeding_time": value}); ok {
			t.Fatalf("non-finite seed time accepted: %v", value)
		}
	}
}

func TestConfigBooleanSafetyAndCleanupOption(t *testing.T) {
	c, err := parseConfigMap(map[string]any{
		"dry_run":               "not-a-boolean",
		"cleanup_empty_parents": "true",
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if !c.DryRun || !c.CleanupEmptyParents {
		t.Fatalf("bad boolean changed safe defaults: %+v", c)
	}
	if got := c.ToMap()["cleanup_empty_parents"]; got != true {
		t.Fatalf("cleanup_empty_parents not persisted: %#v", got)
	}
	if !defaultConfig().CleanupEmptyParents {
		t.Fatal("cleanup_empty_parents should default true to match upstream empty-dir cleanup")
	}
	disabled, err := parseConfigMap(map[string]any{"cleanup_empty_parents": false})
	if err != nil || disabled.CleanupEmptyParents || !disabled.Meaningful() {
		t.Fatalf("explicit cleanup_empty_parents=false not honored/meaningful: cfg=%+v err=%v", disabled, err)
	}

	// A valid explicit false must remain false; malformed input must not turn a
	// previously safe true default into false.
	c, err = parseConfigMap(map[string]any{"dry_run": false})
	if err != nil || c.DryRun {
		t.Fatalf("explicit dry_run=false not honored: cfg=%+v err=%v", c, err)
	}
	if strings.TrimSpace(c.RequiredTags) != "" {
		t.Fatalf("unexpected default required tags: %q", c.RequiredTags)
	}
}
