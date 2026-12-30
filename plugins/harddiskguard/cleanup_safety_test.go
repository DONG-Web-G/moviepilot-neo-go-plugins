package main

import (
	"context"
	"errors"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type hashQueryErrorHost struct {
	hostAPI
	calls []pluginsdk.ListTransferHistoryRequest
}

func (h *hashQueryErrorHost) ListTransferHistory(_ context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error) {
	h.calls = append(h.calls, req)
	return nil, errors.New("HTTP 501 Not Implemented: unsupported capability")
}

func cleanupSafetyEntry() pluginsdk.TransferHistoryEntry {
	return pluginsdk.TransferHistoryEntry{
		ID:           1,
		SrcPath:      "/seed/tv/Show/ep1.mkv",
		SrcStorage:   "local",
		DestPath:     "/media/Show/ep1.mkv",
		DestStorage:  "local",
		Mode:         "link",
		Status:       true,
		DownloadHash: "hash1",
	}
}

func cleanupSafetyState() TaskState {
	return TaskState{
		Key:        "qb|hash1",
		Stage:      stageMoved,
		Name:       "Show",
		Hash:       "hash1",
		SavePath:   "/seed/tv",
		SourcePath: "/seed/tv/Show",
		SourceRoot: "/seed",
	}
}

func TestCleanupHistoryEntryRequiresSuccessfulLocalHardlink(t *testing.T) {
	base := cleanupSafetyEntry()
	if !cleanupHistoryEntryUsable(base) {
		t.Fatal("successful local hardlink should be usable")
	}
	cases := []struct {
		name string
		edit func(*pluginsdk.TransferHistoryEntry)
	}{
		{"failed status", func(e *pluginsdk.TransferHistoryEntry) { e.Status = false }},
		{"error message", func(e *pluginsdk.TransferHistoryEntry) { e.ErrMsg = "permission denied" }},
		{"cloud source", func(e *pluginsdk.TransferHistoryEntry) { e.SrcStorage = "u115" }},
		{"cloud destination", func(e *pluginsdk.TransferHistoryEntry) { e.DestStorage = "u115" }},
		{"cloud path", func(e *pluginsdk.TransferHistoryEntry) { e.CloudPath = "/cloud/Show" }},
		{"strm path", func(e *pluginsdk.TransferHistoryEntry) { e.StrmPath = "/media/Show.strm" }},
		{"copy mode", func(e *pluginsdk.TransferHistoryEntry) { e.Mode = "copy" }},
		{"missing destination", func(e *pluginsdk.TransferHistoryEntry) { e.DestPath = "" }},
		{"strm type", func(e *pluginsdk.TransferHistoryEntry) { e.Type = "strm" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := base
			tc.edit(&e)
			if cleanupHistoryEntryUsable(e) {
				t.Fatalf("unsafe history entry accepted: %+v", e)
			}
		})
	}
}

func TestCleanupExactPathPrecedesStrictFallbackAndRejectsSiblings(t *testing.T) {
	st := cleanupSafetyState()
	entries := []pluginsdk.TransferHistoryEntry{
		cleanupSafetyEntry(),
		{ID: 2, SrcPath: "/seed/tv/ShowOther/ep1.mkv", SrcStorage: "local", DestPath: "/media/ShowOther/ep1.mkv", DestStorage: "local", Mode: "link", Status: true, DownloadHash: "hash1"},
		{ID: 3, SrcPath: "/seed/tv/Show/ep2.mkv", SrcStorage: "local", DestPath: "/media/Show/ep2.mkv", DestStorage: "local", Mode: "link", Status: true},
	}
	got := cleanupMatchHistory(entries, st, []string{"/seed"}, false)
	if len(got) != 2 {
		t.Fatalf("exact path should match same task records including legacy no-hash record: %+v", got)
	}
	for _, e := range got {
		if e.ID == 2 {
			t.Fatal("same-name sibling matched by exact path")
		}
	}

	// Only when the exact source shape differs may the full task directory name
	// fallback be considered; it still must be the first directory under SavePath.
	st.SourcePath = "/seed/tv/Show.mkv"
	legacyShape := entries[:1]
	legacyShape[0].SrcPath = "/seed/tv/Show/ep1.mkv"
	got = cleanupMatchHistory(legacyShape, st, []string{"/seed"}, true)
	if len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("strict full-name fallback should match one task directory: %+v", got)
	}
	legacyShape[0].DownloadHash = ""
	if got = cleanupMatchHistory(legacyShape, st, []string{"/seed"}, true); len(got) != 0 {
		t.Fatal("name fallback must reject hashless legacy records")
	}
}

func TestCleanupStateEligibilityExcludesUnsafeMovedStates(t *testing.T) {
	base := cleanupSafetyState()
	cases := []struct {
		name string
		edit func(*TaskState)
		want bool
	}{
		{"eligible", func(*TaskState) {}, true},
		{"done", func(s *TaskState) { s.Cleanup = "done" }, false},
		{"superseded", func(s *TaskState) { s.Cleanup = "superseded" }, false},
		{"review", func(s *TaskState) { s.Cleanup = "review" }, false},
		{"source remaining", func(s *TaskState) { s.SourceRemaining = true }, false},
		{"waiting", func(s *TaskState) { s.Stage = stageWaiting }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.edit(&s)
			if got := cleanupStateEligible(s); got != tc.want {
				t.Fatalf("eligible=%v want %v state=%+v", got, tc.want, s)
			}
		})
	}
}

func TestCleanupSafePathRejectsTraversalAndRoots(t *testing.T) {
	for _, raw := range []string{"", "/", "/seed/../etc", "seed/Show", "/seed/Show\n"} {
		if got := cleanupSafePath(raw); got != "" {
			t.Fatalf("unsafe path %q normalized to %q", raw, got)
		}
	}
	if got := cleanupSafePath("/seed/tv/Show"); got != "/seed/tv/Show" {
		t.Fatalf("valid absolute path changed: %q", got)
	}
}

func TestCleanupErrorPersistsOnPendingMovedState(t *testing.T) {
	p := NewPlugin()
	key := "qb|hash1"
	p.states[key] = cleanupSafetyState()
	p.setCleanupError(key, "整理历史分页不完整")
	st := p.states[key]
	if st.CleanupError != "整理历史分页不完整" || st.Cleanup == "done" {
		t.Fatalf("cleanup error was not persisted safely: %+v", st)
	}
	p.setCleanupError(key, "")
	if p.states[key].CleanupError != "整理历史分页不完整" {
		t.Fatal("empty cleanup error should not erase pending evidence")
	}
}

func TestHistoryHashQueryUnsupportedDoesNotFallbackToFullCursor(t *testing.T) {
	base := cleanupTestHost()
	rec := &hashQueryErrorHost{hostAPI: base}
	p := NewPlugin()
	p.host = rec
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupDeleteScope = "history"
	p.states = map[string]TaskState{"qb|hash1": cleanupSafetyState()}

	_, err := p.cleanupMovedHistories(context.Background(), false)
	if err == nil {
		t.Fatal("download_hash query 501/unsupported must fail closed, not succeed via cursor fallback")
	}
	if len(rec.calls) == 0 {
		t.Fatal("expected download_hash filtered query to be issued")
	}
	for _, call := range rec.calls {
		if call.DownloadHash != "hash1" {
			t.Fatalf("unexpected full-history fallback request: %+v", call)
		}
	}
	if len(base.delHistory) != 0 || p.states["qb|hash1"].Cleanup == "done" {
		t.Fatalf("failed hash query must not delete or mark done: del=%+v st=%+v", base.delHistory, p.states["qb|hash1"])
	}
}
