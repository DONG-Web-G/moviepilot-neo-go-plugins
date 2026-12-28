package main

import (
	"testing"

	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

func TestTorrentStateV3Complete(t *testing.T) {
	if !(torrentState{progress: 1, state: "seeding"}).readyToSeed() {
		t.Fatal("seeding 100% should be ready")
	}
	if (torrentState{progress: 1, state: "checkingUP"}).readyToSeed() {
		t.Fatal("checking state must not be ready")
	}
	if (torrentState{progress: 1, state: "seeding", amountLeft: 1}).readyToSeed() {
		t.Fatal("amount_left > 0 must not be ready")
	}
	if (torrentState{progress: 1, state: "seeding", errored: true}).readyToSeed() {
		t.Fatal("errored torrent must not be ready")
	}
	if (torrentState{progress: 1, state: "2"}).readyToSeed() {
		t.Fatal("Transmission state 2 must not be ready")
	}
}

func TestPathMappingAndBoundary(t *testing.T) {
	pairs, err := compilePathMappings("/data\n/media", "/mnt/a\n/mnt/b")
	if err != nil {
		t.Fatal(err)
	}
	var matched *pathMapping
	for i := range pairs {
		if isUnderPath("/data/movies/x.mkv", pairs[i].From) {
			matched = &pairs[i]
			break
		}
	}
	if matched == nil || matched.To != "/mnt/a" {
		t.Fatalf("expected /data mapping first, got %+v", pairs)
	}
	if got := applyPathMapping("/data/movies/x.mkv", *matched); got != "/mnt/a/movies/x.mkv" {
		t.Fatalf("unexpected mapping result %s", got)
	}
	if !matchesExcludePath("/data/secret", []string{"/data"}) {
		t.Fatal("path under excluded prefix should match")
	}
	if matchesExcludePath("/database/secret", []string{"/data"}) {
		t.Fatal("prefix boundary must not match /database")
	}
	if _, err := compilePathMappings("/data", "/a\n/b"); err == nil {
		t.Fatal("mismatched mapping line counts must fail")
	}
	if got, err := compilePathMappings("/data", ""); err != nil || got != nil {
		t.Fatalf("one-sided mapping roots should disable conversion like V3, got mappings=%v err=%v", got, err)
	}
}

func TestTorrentsFromSnapshotExtendedFields(t *testing.T) {
	// compile-time check that extended Torrent fields remain available
	_ = downloader.Torrent{AmountLeft: 0, Errored: false}
}

func TestRedactErrorTextHidesURLs(t *testing.T) {
	got := redactErrorText("transfer failed: https://pt.example/download?passkey=SECRET123 other")
	if got != "transfer failed: [url] other" {
		t.Fatalf("unexpected redaction: %q", got)
	}
}
