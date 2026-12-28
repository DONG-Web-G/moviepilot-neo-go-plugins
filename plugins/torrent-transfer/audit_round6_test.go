package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/bencode"
)

func TestLoadTorrentBytesKeepsAnnounce(t *testing.T) {
	root := t.TempDir()
	hash := strings.Repeat("a", 40)
	raw := []byte("d8:announce14:http://tracker4:infod4:name4:testee")
	if err := os.WriteFile(filepath.Join(root, hash+".torrent"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadTorrentBytes(root, hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(raw) {
		t.Fatalf("torrent with announce should remain unchanged: %q", got)
	}
}

func TestLoadTorrentBytesRestoresFastresumeTrackers(t *testing.T) {
	root := t.TempDir()
	hash := strings.Repeat("b", 40)
	torrent := []byte("d4:infod4:name4:testee")
	resume := []byte("d8:trackersll15:http://tracker1el15:http://tracker2eee")
	if err := os.WriteFile(filepath.Join(root, hash+".torrent"), torrent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, hash+".fastresume"), resume, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadTorrentBytes(root, hash, true)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := bencode.Decode(got)
	if err != nil {
		t.Fatal(err)
	}
	rootMap := decoded.(map[string]any)
	if rootMap["announce"] != "http://tracker1" {
		t.Fatalf("announce not restored: %#v", rootMap)
	}
	if _, ok := rootMap["announce-list"]; !ok {
		t.Fatalf("announce-list should be retained for multiple tracker tiers: %#v", rootMap)
	}
}

func TestLoadTorrentBytesRequiresFastresumeWhenTrackerMissing(t *testing.T) {
	root := t.TempDir()
	hash := strings.Repeat("c", 40)
	if err := os.WriteFile(filepath.Join(root, hash+".torrent"), []byte("d4:infod4:name4:testee"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTorrentBytes(root, hash, true); err == nil || !strings.Contains(err.Error(), "fastresume") {
		t.Fatalf("missing fastresume must fail with clear error, got %v", err)
	}
}
