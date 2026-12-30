package encoding

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func expectedLatestName(server, library, suffix string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + library))
	return hex.EncodeToString(sum[:12]) + "." + suffix
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestSaveLatestBasicAndTraversal(t *testing.T) {
	base := t.TempDir()
	outDir := filepath.Join(base, "nested", "output")

	oldData := []byte("old-cover")
	newData := []byte("new-cover")
	path, err := SaveLatest(outDir, "server-1", "library-1", "jpg", oldData)
	if err != nil {
		t.Fatalf("SaveLatest: %v", err)
	}
	want := filepath.Join(outDir, expectedLatestName("server-1", "library-1", "jpg"))
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(oldData) {
		t.Fatalf("saved content = %q err=%v", got, err)
	}

	// A second save replaces the same target atomically.
	path2, err := SaveLatest(outDir, "server-1", "library-1", "jpg", newData)
	if err != nil || path2 != path {
		t.Fatalf("second SaveLatest: path=%q err=%v", path2, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(newData) {
		t.Fatalf("replaced content = %q err=%v", got, err)
	}

	// server/library are hash input only; slashes and ".." cannot escape.
	evilPath, err := SaveLatest(outDir, "../server", "../../library", "png", []byte("evil"))
	if err != nil {
		t.Fatalf("SaveLatest traversal-ish names: %v", err)
	}
	if filepath.Dir(evilPath) != outDir {
		t.Fatalf("traversal target escaped outputDir: %q", evilPath)
	}
	if filepath.Base(evilPath) != expectedLatestName("../server", "../../library", "png") {
		t.Fatalf("unexpected traversal-safe filename: %q", filepath.Base(evilPath))
	}
	if strings.ContainsAny(filepath.Base(evilPath), `/\`) || filepath.Base(evilPath) == "." || filepath.Base(evilPath) == ".." {
		t.Fatalf("filename is not safe: %q", filepath.Base(evilPath))
	}
	// Nothing was created next to the intended output directory.
	rootEntries := dirEntries(t, base)
	if len(rootEntries) != 1 || rootEntries[0] != "nested" {
		t.Fatalf("unexpected entries next to output dir: %v", rootEntries)
	}
	// The nested output directory now holds exactly the two targets.
	got := dirEntries(t, outDir)
	if len(got) != 2 {
		t.Fatalf("output dir entries = %v, want 2", got)
	}
}

func TestSaveLatestSuffixWhitelist(t *testing.T) {
	outDir := t.TempDir()
	before := dirEntries(t, outDir)
	for _, suffix := range []string{"jpeg", "apng", "JPG", "jpg/../../x", "", "gif ", "bmp", "png?x=1"} {
		if _, err := SaveLatest(outDir, "s", "l", suffix, []byte("data")); err == nil {
			t.Fatalf("suffix %q should be rejected", suffix)
		}
	}
	if got := dirEntries(t, outDir); len(got) != len(before) {
		t.Fatalf("invalid suffixes created files: %v", got)
	}
	if _, err := SaveLatest("", "s", "l", "jpg", []byte("data")); err == nil {
		t.Fatalf("empty outputDir should be rejected")
	}
	if _, err := SaveLatest("   ", "s", "l", "jpg", []byte("data")); err == nil {
		t.Fatalf("blank outputDir should be rejected")
	}
	// Every whitelisted suffix is accepted.
	for _, suffix := range []string{"jpg", "png", "gif", "webp"} {
		if _, err := SaveLatest(outDir, "s", "l-"+suffix, suffix, []byte("data")); err != nil {
			t.Fatalf("suffix %q should be accepted: %v", suffix, err)
		}
	}
}

func TestSaveLatestRenameFailurePreservesOldFile(t *testing.T) {
	outDir := t.TempDir()
	target, err := SaveLatest(outDir, "server", "library", "jpg", []byte("old-complete"))
	if err != nil {
		t.Fatalf("initial SaveLatest: %v", err)
	}
	oldRename := renameFile
	renameFile = func(oldpath, newpath string) error {
		return errors.New("simulated replace failure")
	}
	t.Cleanup(func() { renameFile = oldRename })

	_, err = SaveLatest(outDir, "server", "library", "jpg", []byte("new-partial"))
	if err == nil || !strings.Contains(err.Error(), "原成品保留") {
		renameFile = oldRename
		t.Fatalf("failed SaveLatest error = %v", err)
	}
	renameFile = oldRename

	// The old file is intact and the temporary file is gone.
	if got, err := os.ReadFile(target); err != nil || string(got) != "old-complete" {
		t.Fatalf("old content not preserved: %q err=%v", got, err)
	}
	entries := dirEntries(t, outDir)
	if len(entries) != 1 || entries[0] != filepath.Base(target) {
		t.Fatalf("output dir after failed replace = %v, want only %q", entries, filepath.Base(target))
	}

	// A later save succeeds normally.
	if _, err := SaveLatest(outDir, "server", "library", "jpg", []byte("new-complete")); err != nil {
		t.Fatalf("retry SaveLatest: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "new-complete" {
		t.Fatalf("retry content = %q", got)
	}
}

func TestSaveLatestConcurrentSameTarget(t *testing.T) {
	outDir := t.TempDir()
	const writers = 8
	payloads := make([][]byte, writers)
	for i := range payloads {
		payloads[i] = []byte(fmt.Sprintf("payload-%d-%s", i, strings.Repeat("x", 100+i*13)))
	}
	var wg sync.WaitGroup
	paths := make([]string, writers)
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			paths[i], errs[i] = SaveLatest(outDir, "server", "library", "gif", payloads[i])
		}(i)
	}
	wg.Wait()
	wantPath := filepath.Join(outDir, expectedLatestName("server", "library", "gif"))
	for i := 0; i < writers; i++ {
		if errs[i] != nil {
			t.Fatalf("writer %d: %v", i, errs[i])
		}
		if paths[i] != wantPath {
			t.Fatalf("writer %d path = %q, want %q", i, paths[i], wantPath)
		}
	}
	// The final file must be one complete payload, never a mix, and no temp
	// files may remain.
	final, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	matched := false
	for _, payload := range payloads {
		if string(final) == string(payload) {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("final content is not any complete payload (len=%d)", len(final))
	}
	entries := dirEntries(t, outDir)
	if len(entries) != 1 || entries[0] != filepath.Base(wantPath) {
		t.Fatalf("output dir after concurrent writes = %v", entries)
	}
}
