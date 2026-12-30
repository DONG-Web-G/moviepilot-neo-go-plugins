package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// --------------------------------------------------------------------------
// helpers
// --------------------------------------------------------------------------

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatalf("Open(%q): %v", root, err)
	}
	return store, root
}

func jpegData(t *testing.T, width, height int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}
	return buf.Bytes()
}

func pngData(t *testing.T, width, height int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

func gifData(t *testing.T, width, height int, colors ...color.RGBA) []byte {
	t.Helper()
	animation := &gif.GIF{LoopCount: 0}
	for _, c := range colors {
		frame := image.NewPaletted(image.Rect(0, 0, width, height), color.Palette{
			color.RGBA{R: c.R, G: c.G, B: c.B, A: 0xff},
		})
		animation.Image = append(animation.Image, frame)
		animation.Delay = append(animation.Delay, 10)
		animation.Disposal = append(animation.Disposal, gif.DisposalNone)
	}
	animation.Config = image.Config{
		ColorModel: color.Palette{color.RGBA{R: 1, G: 2, B: 3, A: 0xff}},
		Width:      width,
		Height:     height,
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, animation); err != nil {
		t.Fatalf("encode GIF: %v", err)
	}
	return buf.Bytes()
}

// apngData inserts an acTL chunk (2 frames) into a still PNG. The PNG itself
// remains decodable by image/png, which is all history needs to set Animated.
func apngData(t *testing.T, width, height int, c color.NRGBA) []byte {
	t.Helper()
	base := pngData(t, width, height, c)
	const ihdrEnd = 8 + 25 // PNG signature + IHDR chunk
	if len(base) < ihdrEnd || string(base[12:16]) != "IHDR" {
		t.Fatalf("unexpected PNG layout")
	}
	payload := make([]byte, 8)
	binary.BigEndian.PutUint32(payload[0:4], 2) // num_frames
	binary.BigEndian.PutUint32(payload[4:8], 0) // num_plays
	chunk := make([]byte, 0, 8+8+4)
	var word [4]byte
	binary.BigEndian.PutUint32(word[:], uint32(len(payload)))
	chunk = append(chunk, word[:]...)
	chunk = append(chunk, "acTL"...)
	chunk = append(chunk, payload...)
	binary.BigEndian.PutUint32(word[:], crc32.ChecksumIEEE(append([]byte("acTL"), payload...)))
	chunk = append(chunk, word[:]...)
	out := make([]byte, 0, len(base)+len(chunk))
	out = append(out, base[:ihdrEnd]...)
	out = append(out, chunk...)
	out = append(out, base[ihdrEnd:]...)
	return out
}

func variantColor(i int) color.RGBA {
	return color.RGBA{R: uint8(i*17 + 1), G: uint8(i*29 + 3), B: uint8(i*43 + 5), A: 0xff}
}

// addJPEG adds a unique 320x180 JPEG for the given index and scope.
func addJPEG(t *testing.T, s *Store, server, library string, i int, status string, limit int) Row {
	t.Helper()
	row, err := s.Add(Row{
		ServerID:  server,
		LibraryID: library,
		Status:    status,
		Style:     "single",
		Format:    "jpeg",
		Name:      "电影",
	}, jpegData(t, 320, 180, variantColor(i)), true, limit)
	if err != nil {
		t.Fatalf("Add(%s/%s #%d): %v", server, library, i, err)
	}
	return row
}

func listedIDs(listing *Listing) []string {
	out := make([]string, 0, len(listing.Items))
	for _, row := range listing.Items {
		out = append(out, row.ID)
	}
	return out
}

func assertThumbnail(t *testing.T, s *Store, id string, wantW, wantH int) {
	t.Helper()
	row, data, err := s.Read(id, true)
	if err != nil {
		t.Fatalf("Read(%s, thumbnail): %v", id, err)
	}
	if row.ID != id {
		t.Fatalf("thumbnail row ID = %q, want %q", row.ID, id)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("thumbnail is not a valid JPEG: %v", err)
	}
	if cfg.Width != wantW || cfg.Height != wantH {
		t.Fatalf("thumbnail size = %dx%d, want %dx%d", cfg.Width, cfg.Height, wantW, wantH)
	}
}

func readIndex(t *testing.T, root string) indexFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "history", "index.json"))
	if err != nil {
		t.Fatalf("read index.json: %v", err)
	}
	var file indexFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("index.json is not valid JSON: %v", err)
	}
	return file
}

func historyDir(root string) string { return filepath.Join(root, "history") }

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".history-") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}

// --------------------------------------------------------------------------
// Open / basic Add / Read / Listing
// --------------------------------------------------------------------------

func TestOpenAndEmptyListing(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatalf("Open with empty root must fail")
	}
	if _, err := Open("   "); err == nil {
		t.Fatalf("Open with blank root must fail")
	}
	store, root := newTestStore(t)
	if st, err := os.Stat(historyDir(root)); err != nil || !st.IsDir() {
		t.Fatalf("history directory not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(historyDir(root), "index.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh store should not create index.json before the first write (err=%v)", err)
	}
	listing, err := store.Listing(0, 0)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Limit != defaultPageLimit || listing.Total != 0 || len(listing.Items) != 0 {
		t.Fatalf("unexpected empty listing: %+v", listing)
	}
	if listing.Items == nil {
		t.Fatalf("Items must be an empty slice, not nil")
	}
	if listing.Counts != (Counts{}) {
		t.Fatalf("unexpected counts: %+v", listing.Counts)
	}
	if note := store.RecoveryNote(); note != "" {
		t.Fatalf("clean store recovery note = %q", note)
	}
}

func TestAddReadListingAndThumbnail(t *testing.T) {
	store, root := newTestStore(t)
	data := jpegData(t, 320, 180, color.RGBA{R: 200, G: 30, B: 40, A: 0xff})
	sum := sha256.Sum256(data)

	row, err := store.Add(Row{
		ServerID:     "server-1",
		LibraryID:    "lib-1",
		Status:       "updated",
		Style:        "single",
		Format:       "jpeg",
		Name:         "电影",
		SourceImages: 3,
		ItemCount:    7,
		// These are derived/ignored on input and must be overwritten.
		ID:         "not-used",
		Suffix:     "gif",
		Resolution: "1×1",
		Animated:   true,
		Bytes:      1,
		SHA256:     "bad",
	}, data, true, 10)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !isValidID(row.ID) {
		t.Fatalf("ID = %q, want 32 lowercase hex", row.ID)
	}
	if row.Suffix != "jpg" || row.Format != "jpeg" {
		t.Fatalf("suffix/format = %q/%q, want jpg/jpeg", row.Suffix, row.Format)
	}
	if row.Status != "updated" {
		t.Fatalf("status = %q", row.Status)
	}
	if row.Animated {
		t.Fatalf("JPEG row must not be animated")
	}
	if row.Resolution != "320×180" {
		t.Fatalf("resolution = %q, want 320×180 (upstream multiplication sign)", row.Resolution)
	}
	if row.Bytes != int64(len(data)) || row.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("bytes/sha not derived from data: %+v", row)
	}
	if parsed, err := time.Parse(time.RFC3339, row.CreatedAt); err != nil || parsed.Location() != time.UTC {
		t.Fatalf("created_at %q is not UTC RFC3339: %v", row.CreatedAt, err)
	}
	if !strings.HasSuffix(row.CreatedAt, "Z") {
		t.Fatalf("created_at should be UTC: %q", row.CreatedAt)
	}
	if row.ServerID != "server-1" || row.LibraryID != "lib-1" || row.Name != "电影" || row.Style != "single" {
		t.Fatalf("metadata lost: %+v", row)
	}
	if row.SourceImages != 3 || row.ItemCount != 7 {
		t.Fatalf("source_images/item_count = %d/%d", row.SourceImages, row.ItemCount)
	}

	for _, name := range []string{
		row.ID + ".jpg", row.ID + ".thumb.jpg", "index.json", "index.json.bak",
	} {
		if _, err := os.Stat(filepath.Join(historyDir(root), name)); err != nil {
			t.Fatalf("expected file %s: %v", name, err)
		}
	}
	assertNoTempFiles(t, historyDir(root))

	// Original bytes are served unchanged.
	gotRow, gotData, err := store.Read(row.ID, false)
	if err != nil {
		t.Fatalf("Read original: %v", err)
	}
	if gotRow != row || !bytes.Equal(gotData, data) {
		t.Fatalf("original read mismatch: row=%+v", gotRow)
	}
	assertThumbnail(t, store, row.ID, 320, 180)

	// Listing: full counters and total.
	listing, err := store.Listing(50, 10)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 1 || len(listing.Items) != 1 || listing.Items[0] != row || listing.Limit != 50 {
		t.Fatalf("unexpected listing: %+v", listing)
	}
	wantCounts := Counts{Generated: 1, Uploaded: 1}
	if listing.Counts != wantCounts {
		t.Fatalf("counts = %+v, want %+v", listing.Counts, wantCounts)
	}

	// The index contains the row and counters, and Opening again reloads it.
	file := readIndex(t, root)
	if file.Version != indexVersion || len(file.Rows) != 1 || file.Rows[0] != row || file.Counters != wantCounts {
		t.Fatalf("unexpected index contents: %+v", file)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if reopened != store {
		t.Fatalf("Open should return the shared store for a root")
	}
	reloaded, err := reopened.Listing(50, 10)
	if err != nil || len(reloaded.Items) != 1 || reloaded.Counts != wantCounts {
		t.Fatalf("reloaded listing: %+v err=%v", reloaded, err)
	}
}

func TestThumbnailFitAndFormat(t *testing.T) {
	store, _ := newTestStore(t)

	cases := []struct {
		name         string
		format       string
		data         []byte
		wantW, wantH int
		wantSuffix   string
	}{
		{"landscape downscale", "jpeg", jpegData(t, 1920, 1080, color.RGBA{R: 10, G: 20, B: 30, A: 0xff}), 640, 360, "jpg"},
		{"portrait downscale", "jpeg", jpegData(t, 500, 1000, color.RGBA{R: 40, G: 50, B: 60, A: 0xff}), 180, 360, "jpg"},
		{"no upscale", "jpeg", jpegData(t, 320, 180, color.RGBA{R: 70, G: 80, B: 90, A: 0xff}), 320, 180, "jpg"},
		{"png", "apng", pngData(t, 800, 800, color.NRGBA{R: 120, G: 130, B: 140, A: 0xff}), 360, 360, "png"},
		{"gif", "gif", gifData(t, 640, 360, color.RGBA{R: 11, G: 22, B: 33, A: 0xff}, color.RGBA{R: 44, G: 55, B: 66, A: 0xff}), 640, 360, "gif"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row, err := store.Add(Row{ServerID: "s", LibraryID: tc.name, Status: "updated", Format: tc.format}, tc.data, true, 10)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if row.Suffix != tc.wantSuffix {
				t.Fatalf("suffix = %q, want %q", row.Suffix, tc.wantSuffix)
			}
			assertThumbnail(t, store, row.ID, tc.wantW, tc.wantH)
			// The thumbnail must be a JPEG file on disk.
			thumb, err := os.ReadFile(filepath.Join(historyDir(store.root), row.ID+".thumb.jpg"))
			if err != nil {
				t.Fatalf("read thumbnail from disk: %v", err)
			}
			if len(thumb) < 2 || thumb[0] != 0xff || thumb[1] != 0xd8 {
				t.Fatalf("thumbnail on disk is not JPEG")
			}
		})
	}
}

func TestAnimatedGIFAndPNG(t *testing.T) {
	store, _ := newTestStore(t)

	gifBytes := gifData(t, 320, 180,
		color.RGBA{R: 220, G: 20, B: 20, A: 0xff},
		color.RGBA{R: 20, G: 220, B: 20, A: 0xff},
		color.RGBA{R: 20, G: 20, B: 220, A: 0xff},
	)
	gifRow, err := store.Add(Row{ServerID: "s", LibraryID: "gif", Format: "gif", Status: "updated"}, gifBytes, true, 10)
	if err != nil {
		t.Fatalf("Add animated GIF: %v", err)
	}
	if !gifRow.Animated || gifRow.Suffix != "gif" || gifRow.Resolution != "320×180" {
		t.Fatalf("animated GIF row: %+v", gifRow)
	}
	_, gifRead, err := store.Read(gifRow.ID, false)
	if err != nil {
		t.Fatalf("Read GIF bytes: %v", err)
	}
	if !bytes.Equal(gifRead, gifBytes) {
		t.Fatalf("GIF original bytes changed")
	}
	decoded, err := gif.DecodeAll(bytes.NewReader(gifRead))
	if err != nil || len(decoded.Image) != 3 {
		t.Fatalf("GIF round trip: err=%v frames=%d", err, len(decoded.Image))
	}
	assertThumbnail(t, store, gifRow.ID, 320, 180)

	// A single-frame GIF is not animated.
	stillGIF := gifData(t, 100, 50, color.RGBA{R: 1, G: 2, B: 3, A: 0xff})
	stillRow, err := store.Add(Row{ServerID: "s", LibraryID: "gif-still", Format: "gif", Status: "updated"}, stillGIF, true, 10)
	if err != nil {
		t.Fatalf("Add still GIF: %v", err)
	}
	if stillRow.Animated {
		t.Fatalf("single-frame GIF must not be animated")
	}
	assertThumbnail(t, store, stillRow.ID, 100, 50)

	// APNG: acTL presence marks the cover as animated although image/png only
	// decodes the default image for the thumbnail.
	apng := apngData(t, 320, 180, color.NRGBA{R: 90, G: 100, B: 110, A: 0xff})
	apngRow, err := store.Add(Row{ServerID: "s", LibraryID: "apng", Format: "apng", Status: "updated"}, apng, true, 10)
	if err != nil {
		t.Fatalf("Add APNG: %v", err)
	}
	if !apngRow.Animated || apngRow.Suffix != "png" || apngRow.Format != "apng" {
		t.Fatalf("APNG row: %+v", apngRow)
	}
	assertThumbnail(t, store, apngRow.ID, 320, 180)

	// A still PNG under the apng format is accepted but not animated.
	stillPNG := pngData(t, 120, 60, color.NRGBA{R: 5, G: 6, B: 7, A: 0xff})
	stillPNGRow, err := store.Add(Row{ServerID: "s", LibraryID: "png", Format: "apng", Status: "updated"}, stillPNG, true, 10)
	if err != nil {
		t.Fatalf("Add still PNG: %v", err)
	}
	if stillPNGRow.Animated {
		t.Fatalf("still PNG must not be animated")
	}
}

func TestAnimatedWebP(t *testing.T) {
	asset := filepath.Join("..", "ui", "assets", "samples", "sample-animated.webp")
	data, err := os.ReadFile(asset)
	if err != nil {
		t.Skipf("bundled animated WebP sample unavailable: %v", err)
	}
	store, _ := newTestStore(t)
	row, err := store.Add(Row{ServerID: "s", LibraryID: "webp", Format: "webp", Status: "updated"}, data, true, 10)
	if err != nil {
		t.Fatalf("Add animated WebP: %v", err)
	}
	if !row.Animated || row.Suffix != "webp" || row.Format != "webp" {
		t.Fatalf("animated WebP row: %+v", row)
	}
	if row.Resolution != "1280×720" {
		t.Fatalf("animated WebP resolution = %q, want 1280×720", row.Resolution)
	}
	_, got, err := store.Read(row.ID, false)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("animated WebP original read: err=%v same=%v", err, bytes.Equal(got, data))
	}
	assertThumbnail(t, store, row.ID, 640, 360)

	// Truncated / structurally invalid WebP must be rejected with a clear error.
	if _, err := store.Add(Row{ServerID: "s", LibraryID: "bad-webp", Format: "webp", Status: "updated"}, data[:len(data)/2], true, 10); err == nil {
		t.Fatalf("truncated WebP should fail")
	}
	if _, err := store.Add(Row{ServerID: "s", LibraryID: "bad-webp-2", Format: "webp", Status: "updated"}, []byte("RIFF\x04\x00\x00\x00WEBP"), true, 10); err == nil {
		t.Fatalf("WebP without frames should fail")
	}
}

func TestStaticWebP(t *testing.T) {
	asset := filepath.Join("..", "ui", "assets", "samples", "sample-animated.webp")
	data, err := os.ReadFile(asset)
	if err != nil {
		t.Skipf("bundled animated WebP sample unavailable: %v", err)
	}
	info, err := parseWebP(data)
	if err != nil || info.first == nil {
		t.Fatalf("parse animated WebP sample: info=%+v err=%v", info, err)
	}
	// Re-wrap the first animation frame as a still WebP. This exercises the
	// static WebP path (no ANIM/ANMF) in Add/inspectWebP.
	still, err := buildStillWebP(info.first)
	if err != nil {
		t.Fatalf("build still WebP: %v", err)
	}
	store, _ := newTestStore(t)
	row, err := store.Add(Row{ServerID: "s", LibraryID: "webp-static", Format: "webp", Status: "updated"}, still, true, 10)
	if err != nil {
		t.Fatalf("Add static WebP: %v", err)
	}
	if row.Animated {
		t.Fatalf("static WebP must not be animated")
	}
	if row.Suffix != "webp" || row.Resolution != fmt.Sprintf("%d×%d", info.width, info.height) {
		t.Fatalf("static WebP row: %+v (want %dx%d)", row, info.width, info.height)
	}
	if _, got, err := store.Read(row.ID, false); err != nil || !bytes.Equal(got, still) {
		t.Fatalf("static WebP original read: err=%v", err)
	}
	assertThumbnail(t, store, row.ID, 640, 360)
}

func TestAddValidation(t *testing.T) {
	store, _ := newTestStore(t)
	goodJPEG := jpegData(t, 64, 36, color.RGBA{R: 1, G: 2, B: 3, A: 0xff})
	goodPNG := pngData(t, 64, 36, color.NRGBA{R: 1, G: 2, B: 3, A: 0xff})

	huge := make([]byte, maxCoverBytes+1)
	cases := []struct {
		name string
		row  Row
		data []byte
	}{
		{"empty data", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, nil},
		{"oversized data", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, huge},
		{"unsupported format", Row{ServerID: "s", LibraryID: "l", Format: "bmp", Status: "updated"}, goodJPEG},
		{"format mismatch jpeg/png", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, goodPNG},
		{"format mismatch apng/jpeg", Row{ServerID: "s", LibraryID: "l", Format: "apng", Status: "updated"}, goodJPEG},
		{"format mismatch gif/jpeg", Row{ServerID: "s", LibraryID: "l", Format: "gif", Status: "updated"}, goodJPEG},
		{"format mismatch webp/jpeg", Row{ServerID: "s", LibraryID: "l", Format: "webp", Status: "updated"}, goodJPEG},
		{"invalid status", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "failed"}, goodJPEG},
		{"invalid created_at", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated", CreatedAt: "yesterday"}, goodJPEG},
		{"corrupt jpeg", Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x01}},
		{"corrupt gif", Row{ServerID: "s", LibraryID: "l", Format: "gif", Status: "updated"}, []byte("GIF89a\x01\x00\x01\x00")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Add(tc.row, tc.data, true, 10); err == nil {
				t.Fatalf("Add should fail")
			}
		})
	}

	// Failed Adds must not write rows, files, or counters.
	listing, err := store.Listing(50, 10)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 0 || listing.Counts != (Counts{}) {
		t.Fatalf("failed Add mutated store: %+v", listing)
	}
	entries, _ := os.ReadDir(historyDir(store.root))
	if len(entries) != 0 {
		t.Fatalf("failed Add left files behind: %v", entries)
	}

	// Empty Format defaults to jpeg, matching upstream result.get("format", "jpeg").
	row, err := store.Add(Row{ServerID: "s", LibraryID: "default-format", Status: "updated"}, goodJPEG, true, 10)
	if err != nil {
		t.Fatalf("Add with empty format: %v", err)
	}
	if row.Format != "jpeg" || row.Suffix != "jpg" {
		t.Fatalf("default format = %q/%q", row.Format, row.Suffix)
	}
}

func TestTimestampNormalization(t *testing.T) {
	store, _ := newTestStore(t)
	data := jpegData(t, 64, 36, color.RGBA{R: 9, G: 8, B: 7, A: 0xff})
	row, err := store.Add(Row{
		ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated",
		CreatedAt: "2025-01-01T08:00:00+08:00",
	}, data, true, 10)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if row.CreatedAt != "2025-01-01T00:00:00.000000000Z" {
		t.Fatalf("created_at not normalized to UTC: %q", row.CreatedAt)
	}
	if _, err := time.Parse(time.RFC3339, row.CreatedAt); err != nil {
		t.Fatalf("normalized created_at is not RFC3339: %v", err)
	}
}

// --------------------------------------------------------------------------
// save_recent_covers=false, counters, dedupe
// --------------------------------------------------------------------------

func TestSaveRecentDisabledCountsOnly(t *testing.T) {
	store, root := newTestStore(t)
	data := jpegData(t, 320, 180, color.RGBA{R: 33, G: 66, B: 99, A: 0xff})

	row, err := store.Add(Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, data, false, 10)
	if err != nil {
		t.Fatalf("Add saveRecent=false: %v", err)
	}
	if !isValidID(row.ID) || row.SHA256 == "" || row.Resolution != "320×180" || row.Bytes != int64(len(data)) {
		t.Fatalf("saveRecent=false row is not complete: %+v", row)
	}
	listing, err := store.Listing(50, 10)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 0 || len(listing.Items) != 0 {
		t.Fatalf("saveRecent=false must not persist rows: %+v", listing)
	}
	if listing.Counts != (Counts{Generated: 1, Uploaded: 1}) {
		t.Fatalf("saveRecent=false counts = %+v", listing.Counts)
	}
	// No image files may exist; only the index pair is allowed.
	entries, _ := os.ReadDir(historyDir(root))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".jpg") || strings.HasSuffix(entry.Name(), ".png") ||
			strings.HasSuffix(entry.Name(), ".gif") || strings.HasSuffix(entry.Name(), ".webp") {
			t.Fatalf("saveRecent=false wrote a cover file: %s", entry.Name())
		}
	}

	// Counter increments do not depend on saveRecent.
	if _, err := store.Add(Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "preview"}, data, false, 10); err != nil {
		t.Fatalf("second Add saveRecent=false: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 1, Preview: 1}) {
		t.Fatalf("counts after two disabled adds = %+v", listing.Counts)
	}

	// Enabling retention later can save the same content (nothing was recorded).
	saved, err := store.Add(Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"}, data, true, 10)
	if err != nil {
		t.Fatalf("Add saveRecent=true: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Total != 1 || listing.Items[0].ID != saved.ID {
		t.Fatalf("retention re-enabled: %+v", listing)
	}
	if listing.Counts != (Counts{Generated: 3, Uploaded: 2, Preview: 1}) {
		t.Fatalf("counts after enabling retention = %+v", listing.Counts)
	}
	if _, _, err := store.Read(saved.ID, false); err != nil {
		t.Fatalf("Read saved row: %v", err)
	}
}

func TestDedupeCountersPromotionAndHealing(t *testing.T) {
	store, _ := newTestStore(t)
	dataX := jpegData(t, 320, 180, color.RGBA{R: 10, G: 20, B: 30, A: 0xff})
	dataY := jpegData(t, 320, 180, color.RGBA{R: 40, G: 50, B: 60, A: 0xff})
	base := Row{ServerID: "s", LibraryID: "lib", Style: "single", Format: "jpeg", Name: "电影"}

	preview := base
	preview.Status = "preview"
	first, err := store.Add(preview, dataX, true, 10)
	if err != nil {
		t.Fatalf("Add preview: %v", err)
	}
	second, err := store.Add(preview, dataX, true, 10)
	if err != nil {
		t.Fatalf("Add duplicate preview: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("duplicate content got a new ID: %s vs %s", second.ID, first.ID)
	}
	listing, _ := store.Listing(50, 10)
	if listing.Total != 1 || listing.Counts != (Counts{Generated: 2, Preview: 2}) {
		t.Fatalf("after duplicate previews: %+v", listing)
	}

	// Same content generated for upload: same row is promoted, counters count
	// both Add events (upstream increments generated/uploaded/preview on add).
	updated := base
	updated.Status = "updated"
	promoted, err := store.Add(updated, dataX, true, 10)
	if err != nil {
		t.Fatalf("Add updated duplicate: %v", err)
	}
	if promoted.ID != first.ID || promoted.Status != "updated" {
		t.Fatalf("preview row not promoted in place: %+v", promoted)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Total != 1 || listing.Items[0].Status != "updated" {
		t.Fatalf("listing after promotion: %+v", listing)
	}
	if listing.Counts != (Counts{Generated: 3, Uploaded: 1, Preview: 2}) {
		t.Fatalf("counts after promotion = %+v", listing.Counts)
	}

	// Repeating the updated Add still increments counters but keeps one row.
	if _, err := store.Add(updated, dataX, true, 10); err != nil {
		t.Fatalf("Add duplicate updated: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Total != 1 || listing.Counts != (Counts{Generated: 4, Uploaded: 2, Preview: 2}) {
		t.Fatalf("after duplicate updated: %+v", listing)
	}

	// A later preview add never demotes an updated row; the preview event is
	// still counted, like an upstream preview row would increment preview.
	if _, err := store.Add(preview, dataX, true, 10); err != nil {
		t.Fatalf("Add preview after updated: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Total != 1 || listing.Items[0].Status != "updated" {
		t.Fatalf("updated row must not be demoted: %+v", listing.Items)
	}
	if listing.Counts != (Counts{Generated: 5, Uploaded: 2, Preview: 3}) {
		t.Fatalf("counts after later preview = %+v", listing.Counts)
	}

	// Different bytes create a new row.
	rowY, err := store.Add(updated, dataY, true, 10)
	if err != nil {
		t.Fatalf("Add different content: %v", err)
	}
	if rowY.ID == first.ID {
		t.Fatalf("different content reused the ID")
	}
	// Same bytes in another library are scoped separately.
	otherLib := updated
	otherLib.LibraryID = "other"
	otherRow, err := store.Add(otherLib, dataX, true, 10)
	if err != nil {
		t.Fatalf("Add other library: %v", err)
	}
	if otherRow.ID == first.ID {
		t.Fatalf("server:library scoping lost in dedupe")
	}
	listing, _ = store.Listing(50, 10)
	if listing.Total != 3 {
		t.Fatalf("expected 3 rows after different scope/content, got %+v", listing)
	}

	// Deleting allows the same content to be recorded again.
	if _, err := store.Delete([]string{rowY.ID}); err != nil {
		t.Fatalf("Delete Y: %v", err)
	}
	rowY2, err := store.Add(updated, dataY, true, 10)
	if err != nil {
		t.Fatalf("re-add Y: %v", err)
	}
	if rowY2.ID == rowY.ID {
		t.Fatalf("re-add after delete should create a fresh ID")
	}

	// A duplicate whose original file disappeared is healed from the new data.
	originalPath := filepath.Join(historyDir(store.root), rowY2.ID+".jpg")
	if err := os.Remove(originalPath); err != nil {
		t.Fatalf("remove original for healing test: %v", err)
	}
	healed, err := store.Add(updated, dataY, true, 10)
	if err != nil {
		t.Fatalf("Add healing duplicate: %v", err)
	}
	if healed.ID != rowY2.ID {
		t.Fatalf("healing duplicate created a new row")
	}
	_, got, err := store.Read(rowY2.ID, false)
	if err != nil || !bytes.Equal(got, dataY) {
		t.Fatalf("healed original unreadable: err=%v", err)
	}
}

// --------------------------------------------------------------------------
// retention
// --------------------------------------------------------------------------

func TestPrunePerLibraryAndKeepScope(t *testing.T) {
	store, root := newTestStore(t)
	base := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	addAt := func(server, library string, i int, limit int) Row {
		t.Helper()
		row, err := store.Add(Row{
			ServerID: server, LibraryID: library, Format: "jpeg", Status: "updated",
			CreatedAt: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}, jpegData(t, 320, 180, variantColor(i)), true, limit)
		if err != nil {
			t.Fatalf("Add %s/%s #%d: %v", server, library, i, err)
		}
		return row
	}

	// five rows in s1/lib1 with a limit of three -> keep the newest three
	var kept []string
	var pruned []string
	for i := 0; i < 5; i++ {
		row := addAt("s1", "lib1", i, 3)
		if i < 2 {
			pruned = append(pruned, row.ID)
		} else {
			kept = append(kept, row.ID)
		}
	}
	for _, id := range pruned {
		for _, suffix := range []string{".jpg", ".thumb.jpg"} {
			if _, err := os.Stat(filepath.Join(historyDir(root), id+suffix)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pruned file still exists: %s%s (err=%v)", id, suffix, err)
			}
		}
		if _, _, err := store.Read(id, false); err == nil {
			t.Fatalf("pruned row still readable: %s", id)
		}
	}
	for _, id := range kept {
		if _, _, err := store.Read(id, false); err != nil {
			t.Fatalf("kept row unreadable: %s: %v", id, err)
		}
	}

	// Other scopes are untouched by a prune in s1/lib1.
	addAt("s1", "lib2", 100, 1)
	addAt("s1", "lib2", 101, 1) // prunes #100
	addAt("s2", "lib1", 200, 5)
	addAt("s2", "lib1", 201, 5)

	// A config change does not prune until the next Add for that scope.
	listing, _ := store.Listing(500, 1)
	if got := len(listing.Items); got != 3+1+2 {
		t.Fatalf("rows after scoped adds = %d, want 6: %+v", got, listing)
	}
	if got := countScope(listing, "s1", "lib1"); got != 3 {
		t.Fatalf("s1/lib1 should still have 3 rows, got %d", got)
	}

	// Listing's perLibraryLimit never prunes (upstream listing is read-only).
	if _, err := store.Listing(500, 1); err != nil {
		t.Fatalf("Listing: %v", err)
	}
	listing, _ = store.Listing(500, 1)
	if got := countScope(listing, "s1", "lib1"); got != 3 {
		t.Fatalf("Listing pruned rows unexpectedly: %d", got)
	}

	// Adding again with limit 1 trims only that scope.
	final := addAt("s1", "lib1", 6, 1)
	listing, _ = store.Listing(500, 1)
	if got := countScope(listing, "s1", "lib1"); got != 1 {
		t.Fatalf("s1/lib1 after limit-1 add = %d, want 1", got)
	}
	if listing.Items[0].ID != final.ID && !containsRow(listing, final.ID) {
		t.Fatalf("newest row missing after prune: %+v", listing.Items)
	}
	if got := countScope(listing, "s2", "lib1"); got != 2 {
		t.Fatalf("other scope pruned: %d", got)
	}

	// Counters are lifetime counters: pruning never decrements them.
	if listing.Counts.Generated != 5+2+2+1 || listing.Counts.Uploaded != 5+2+2+1 {
		t.Fatalf("unexpected counters after pruning: %+v", listing.Counts)
	}
	// On-disk cover files match the retained rows (2 files each).
	entries, _ := os.ReadDir(historyDir(root))
	imageFiles := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".jpg") {
			imageFiles++
		}
	}
	if imageFiles != 2*len(listing.Items) {
		t.Fatalf("image files = %d, rows = %d (expected 2 files per row)", imageFiles, len(listing.Items))
	}
	if note := store.RecoveryNote(); note != "" {
		t.Fatalf("clean prune set recovery note: %q", note)
	}
}

func TestPerLibraryLimitDefaultsAndClamps(t *testing.T) {
	// limit 0 means upstream default 10
	store, _ := newTestStore(t)
	for i := 0; i < 12; i++ {
		addJPEG(t, store, "s", "default", i, "updated", 0)
	}
	listing, _ := store.Listing(500, 10)
	if got := countScope(listing, "s", "default"); got != 10 {
		t.Fatalf("limit 0 should default to 10, got %d", got)
	}

	// negative limit clamps to 1
	for i := 0; i < 2; i++ {
		addJPEG(t, store, "s", "negative", i, "updated", -5)
	}
	listing, _ = store.Listing(500, 10)
	if got := countScope(listing, "s", "negative"); got != 1 {
		t.Fatalf("negative limit should clamp to 1, got %d", got)
	}

	// limit > 100 clamps to 100; adding 5 keeps them all.
	for i := 0; i < 5; i++ {
		addJPEG(t, store, "s", "large", i, "updated", 500)
	}
	listing, _ = store.Listing(500, 10)
	if got := countScope(listing, "s", "large"); got != 5 {
		t.Fatalf("limit 500 should keep all 5 rows, got %d", got)
	}
}

func countScope(listing *Listing, server, library string) int {
	n := 0
	for _, row := range listing.Items {
		if row.ServerID == server && row.LibraryID == library {
			n++
		}
	}
	return n
}

func containsRow(listing *Listing, id string) bool {
	for _, row := range listing.Items {
		if row.ID == id {
			return true
		}
	}
	return false
}

// --------------------------------------------------------------------------
// listing order / limits
// --------------------------------------------------------------------------

func TestListingOrderLimitsAndTotal(t *testing.T) {
	store, _ := newTestStore(t)
	base := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
	var added []Row
	for i := 0; i < 15; i++ {
		created := base.Add(time.Duration(i/2) * time.Second) // pairs share a timestamp
		row, err := store.Add(Row{
			ServerID: "s", LibraryID: fmt.Sprintf("lib-%02d", i), Format: "jpeg",
			Status:    map[bool]string{true: "preview", false: "updated"}[i%3 == 0],
			CreatedAt: created.Format(time.RFC3339),
		}, jpegData(t, 320, 180, variantColor(i)), true, 10)
		if err != nil {
			t.Fatalf("Add #%d: %v", i, err)
		}
		added = append(added, row)
	}
	store.Failure()
	store.Failure()

	// Expected order: created_at desc, then id desc (upstream key).
	sorted := append([]Row(nil), added...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].CreatedAt != sorted[j].CreatedAt {
			return sorted[i].CreatedAt > sorted[j].CreatedAt
		}
		return sorted[i].ID > sorted[j].ID
	})

	listing, err := store.Listing(50, 10)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 15 || len(listing.Items) != 15 || listing.Limit != 50 {
		t.Fatalf("unexpected listing: limit=%d total=%d items=%d", listing.Limit, listing.Total, len(listing.Items))
	}
	for i := range sorted {
		if listing.Items[i].ID != sorted[i].ID {
			t.Fatalf("order mismatch at %d: got %s want %s (created %s/%s)", i, listing.Items[i].ID, sorted[i].ID, listing.Items[i].CreatedAt, sorted[i].CreatedAt)
		}
	}
	wantCounts := Counts{Generated: 15, Uploaded: 10, Preview: 5, Failed: 2}
	if listing.Counts != wantCounts {
		t.Fatalf("counts = %+v, want %+v", listing.Counts, wantCounts)
	}

	// Limit clamping: 0 -> 50, 5 -> 10, 600 -> 500. Total stays the full count.
	for _, tc := range []struct {
		in, wantLimit int
		wantItems     int
	}{
		{0, 50, 15},
		{5, 10, 10},
		{10, 10, 10},
		{600, 500, 15},
		{-3, 10, 10},
	} {
		got, err := store.Listing(tc.in, 10)
		if err != nil {
			t.Fatalf("Listing(%d): %v", tc.in, err)
		}
		if got.Limit != tc.wantLimit || len(got.Items) != tc.wantItems || got.Total != 15 {
			t.Fatalf("Listing(%d) = limit %d, items %d, total %d; want limit %d, items %d, total 15",
				tc.in, got.Limit, len(got.Items), got.Total, tc.wantLimit, tc.wantItems)
		}
		for i := range got.Items {
			if got.Items[i].ID != sorted[i].ID {
				t.Fatalf("Listing(%d) order mismatch at %d", tc.in, i)
			}
		}
	}
}

// --------------------------------------------------------------------------
// Delete
// --------------------------------------------------------------------------

func TestDelete(t *testing.T) {
	store, root := newTestStore(t)
	rows := []Row{
		addJPEG(t, store, "s", "lib1", 1, "updated", 10),
		addJPEG(t, store, "s", "lib1", 2, "updated", 10),
		addJPEG(t, store, "s", "lib1", 3, "updated", 10),
	}
	victim := filepath.Join(root, "victim.jpg")
	if err := os.WriteFile(victim, []byte("do-not-delete"), 0o644); err != nil {
		t.Fatalf("write victim: %v", err)
	}

	invalid := [][]string{
		nil,
		{},
		{"../../victim"},
		{"../victim"},
		{victim},
		{strings.ToUpper(rows[0].ID)},
		{rows[0].ID[:31]},
		{rows[0].ID + "0"},
		{rows[0].ID, "not-an-id"},
	}
	for _, ids := range invalid {
		if _, err := store.Delete(ids); err == nil {
			t.Fatalf("Delete(%v) should fail", ids)
		}
	}
	// 501 ids is rejected before any deletion.
	tooMany := make([]string, 501)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%032x", i+1)
	}
	if _, err := store.Delete(tooMany); err == nil {
		t.Fatalf("Delete with 501 ids should fail")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("path traversal attempt harmed an outside file: %v", err)
	}

	// Deleting one ID removes its two files and its row, leaving counters alone.
	deleted, err := store.Delete([]string{rows[0].ID})
	if err != nil || deleted != 1 {
		t.Fatalf("Delete one: deleted=%d err=%v", deleted, err)
	}
	for _, suffix := range []string{".jpg", ".thumb.jpg"} {
		if _, err := os.Stat(filepath.Join(historyDir(root), rows[0].ID+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted file still present: %s%s", rows[0].ID, suffix)
		}
	}
	if _, _, err := store.Read(rows[0].ID, false); err == nil {
		t.Fatalf("deleted row still readable")
	}
	listing, _ := store.Listing(50, 10)
	if listing.Total != 2 || listing.Counts != (Counts{Generated: 3, Uploaded: 3}) {
		t.Fatalf("listing after delete: %+v", listing)
	}
	if _, _, err := store.Read(rows[1].ID, false); err != nil {
		t.Fatalf("untouched row unreadable: %v", err)
	}

	// Duplicate IDs count once; unknown valid IDs are ignored.
	missingID := strings.Repeat("0", 32)
	deleted, err = store.Delete([]string{rows[1].ID, rows[1].ID, missingID})
	if err != nil || deleted != 1 {
		t.Fatalf("Delete duplicate/missing: deleted=%d err=%v", deleted, err)
	}
	deleted, err = store.Delete([]string{missingID})
	if err != nil || deleted != 0 {
		t.Fatalf("Delete missing: deleted=%d err=%v", deleted, err)
	}
	// 500 IDs is accepted (all unknown here).
	fiveHundred := make([]string, 500)
	for i := range fiveHundred {
		fiveHundred[i] = fmt.Sprintf("%032x", i+1000)
	}
	if _, err := store.Delete(fiveHundred); err != nil {
		t.Fatalf("Delete with 500 ids should be accepted: %v", err)
	}

	// Delete the last row; counters persist across reopen.
	if _, err := store.Delete([]string{rows[2].ID}); err != nil {
		t.Fatalf("Delete last: %v", err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	listing, _ = reopened.Listing(50, 10)
	if listing.Total != 0 || listing.Counts != (Counts{Generated: 3, Uploaded: 3}) {
		t.Fatalf("after deleting all: %+v", listing)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("victim file should still exist: %v", err)
	}
}

// --------------------------------------------------------------------------
// Read errors / path safety
// --------------------------------------------------------------------------

func TestReadErrorsAndTamperDetection(t *testing.T) {
	store, root := newTestStore(t)
	row := addJPEG(t, store, "s", "lib", 1, "updated", 10)
	data, err := os.ReadFile(filepath.Join(historyDir(root), row.ID+".jpg"))
	if err != nil {
		t.Fatalf("read seeded file: %v", err)
	}

	// Invalid IDs never touch the filesystem.
	for _, id := range []string{
		"", "abc", "../../victim", strings.ToUpper(row.ID), row.ID[:31], row.ID + "0",
		"0123456789abcdef0123456789abcdef",
	} {
		if _, _, err := store.Read(id, false); err == nil {
			t.Fatalf("Read(%q) should fail", id)
		}
	}

	// Missing thumbnail is a clear error; the original still works.
	if err := os.Remove(filepath.Join(historyDir(root), row.ID+".thumb.jpg")); err != nil {
		t.Fatalf("remove thumb: %v", err)
	}
	if _, _, err := store.Read(row.ID, true); err == nil || !strings.Contains(err.Error(), "缩略图") {
		t.Fatalf("missing thumbnail error = %v", err)
	}
	if _, _, err := store.Read(row.ID, false); err != nil {
		t.Fatalf("original should still be readable: %v", err)
	}

	// Corrupt thumbnail: valid file size but not JPEG.
	if err := os.WriteFile(filepath.Join(historyDir(root), row.ID+".thumb.jpg"), []byte("not-a-jpeg"), 0o644); err != nil {
		t.Fatalf("corrupt thumb: %v", err)
	}
	if _, _, err := store.Read(row.ID, true); err == nil || !strings.Contains(err.Error(), "缩略图") {
		t.Fatalf("corrupt thumbnail error = %v", err)
	}

	// Same-size tampering is caught by the stored SHA-256.
	tampered := bytes.Repeat([]byte{0xaa}, len(data))
	if err := os.WriteFile(filepath.Join(historyDir(root), row.ID+".jpg"), tampered, 0o644); err != nil {
		t.Fatalf("tamper original: %v", err)
	}
	if _, _, err := store.Read(row.ID, false); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("tampered original error = %v", err)
	}

	// Truncation is caught by size/SHA checks.
	if err := os.WriteFile(filepath.Join(historyDir(root), row.ID+".jpg"), data[:len(data)-5], 0o644); err != nil {
		t.Fatalf("truncate original: %v", err)
	}
	if _, _, err := store.Read(row.ID, false); err == nil {
		t.Fatalf("truncated original should fail")
	}

	// Restore the valid bytes and confirm recovery.
	if err := os.WriteFile(filepath.Join(historyDir(root), row.ID+".jpg"), data, 0o644); err != nil {
		t.Fatalf("restore original: %v", err)
	}
	if _, got, err := store.Read(row.ID, false); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("restored original unreadable: %v", err)
	}

	// Missing original reports a clear error.
	if err := os.Remove(filepath.Join(historyDir(root), row.ID+".jpg")); err != nil {
		t.Fatalf("remove original: %v", err)
	}
	if _, _, err := store.Read(row.ID, false); err == nil || !strings.Contains(err.Error(), "丢失") {
		t.Fatalf("missing original error = %v", err)
	}

	// A path-traversal ID that happens to name a real outside file is still
	// rejected before any path is built.
	outside := filepath.Join(root, "outside.jpg")
	if err := os.WriteFile(outside, data, 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	for _, id := range []string{"../outside", strings.TrimSuffix(outside, ".jpg")} {
		if _, _, err := store.Read(id, false); err == nil {
			t.Fatalf("traversal read %q should fail", id)
		}
	}
}

func TestMaliciousIndexRowsAreIgnored(t *testing.T) {
	root := t.TempDir()
	dir := historyDir(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	goodID := strings.Repeat("a", 32)
	good := Row{
		ID: goodID, ServerID: "s", LibraryID: "lib", Suffix: "jpg", Format: "jpeg",
		Status: "updated", CreatedAt: "2025-01-02T00:00:00Z", SHA256: strings.Repeat("1", 64),
		Bytes: 10, Resolution: "10×10",
	}
	file := indexFile{
		Version: indexVersion,
		Rows: []Row{
			good,
			{ID: "../../evil", Suffix: "jpg", Format: "jpeg", Status: "updated", CreatedAt: "2025-01-01T00:00:00Z"},
			{ID: strings.Repeat("b", 32), Suffix: "../jpg", Format: "jpeg", Status: "updated", CreatedAt: "2025-01-01T00:00:00Z"},
			{ID: strings.Repeat("c", 32), Suffix: "jpg", Format: "gif", Status: "updated", CreatedAt: "2025-01-01T00:00:00Z"},
			{ID: strings.Repeat("d", 32), Suffix: "png", Format: "apng", Status: "weird", CreatedAt: "2025-01-01T00:00:00Z"},
			{ID: strings.Repeat("e", 32), Suffix: "png", Format: "apng", Status: "updated", CreatedAt: "not-a-time"},
			{ID: strings.Repeat("f", 32), Suffix: "jpg", Format: "jpeg", Status: "updated", CreatedAt: "2025-01-01T00:00:00Z", SHA256: "xyz"},
		},
		Counters: Counts{Generated: -5, Uploaded: 3, Preview: -2, Failed: 4},
	}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatalf("marshal crafted index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), raw, 0o644); err != nil {
		t.Fatalf("write crafted index: %v", err)
	}

	store, err := Open(root)
	if err != nil {
		t.Fatalf("Open should recover from bad rows: %v", err)
	}
	listing, err := store.Listing(50, 10)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 1 || len(listing.Items) != 1 || listing.Items[0].ID != goodID {
		t.Fatalf("only the good row should survive: %+v", listing.Items)
	}
	if listing.Counts != (Counts{Generated: 0, Uploaded: 3, Preview: 0, Failed: 4}) {
		t.Fatalf("negative counters should clamp to 0: %+v", listing.Counts)
	}
	note := store.RecoveryNote()
	if note == "" || !strings.Contains(note, "无效") {
		t.Fatalf("recovery note should mention dropped rows: %q", note)
	}
	// The raw invalid index is preserved for inspection (quarantine file), and
	// malicious entries never resolve to files outside the history directory.
	entries, _ := os.ReadDir(dir)
	foundQuarantine := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "index.invalid-") {
			foundQuarantine = true
			content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil || !bytes.Equal(content, raw) {
				t.Fatalf("quarantine content mismatch: %v", err)
			}
		}
	}
	if !foundQuarantine {
		t.Fatalf("expected an index.invalid-* quarantine file, entries=%v", entryNames(entries))
	}
	if _, _, err := store.Read("../../evil", false); err == nil {
		t.Fatalf("malicious row became readable")
	}
	// The rewritten index no longer contains the bad rows.
	repaired := readIndex(t, root)
	if len(repaired.Rows) != 1 || repaired.Rows[0].ID != goodID {
		t.Fatalf("repaired index still has bad rows: %+v", repaired.Rows)
	}
}

func entryNames(entries []os.DirEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

// --------------------------------------------------------------------------
// Applied / Failure
// --------------------------------------------------------------------------

func TestAppliedMovesPreviewToUploaded(t *testing.T) {
	store, root := newTestStore(t)
	preview := addJPEG(t, store, "s", "lib", 1, "preview", 10)
	updated := addJPEG(t, store, "s", "lib", 2, "updated", 10)

	listing, _ := store.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 1, Preview: 1}) {
		t.Fatalf("seed counts: %+v", listing.Counts)
	}

	if err := store.Applied(preview.ID); err != nil {
		t.Fatalf("Applied: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 2, Preview: 0}) {
		t.Fatalf("after Applied: %+v", listing.Counts)
	}
	for _, row := range listing.Items {
		if row.ID == preview.ID && row.Status != "updated" {
			t.Fatalf("preview row not promoted: %+v", row)
		}
	}

	// Idempotent: applying again changes neither row nor counters.
	if err := store.Applied(preview.ID); err != nil {
		t.Fatalf("Applied again: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 2, Preview: 0}) {
		t.Fatalf("counters changed on repeated Applied: %+v", listing.Counts)
	}
	if err := store.Applied(updated.ID); err != nil {
		t.Fatalf("Applied on already-updated row: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 2, Preview: 0}) {
		t.Fatalf("counters changed on already-updated row: %+v", listing.Counts)
	}

	// Persisted: a fresh Open sees the migrated row and counters.
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	listing, _ = reopened.Listing(50, 10)
	if listing.Counts != (Counts{Generated: 2, Uploaded: 2, Preview: 0}) {
		t.Fatalf("persisted counts: %+v", listing.Counts)
	}
	found := false
	for _, row := range listing.Items {
		if row.ID == preview.ID {
			found = true
			if row.Status != "updated" {
				t.Fatalf("persisted row still preview: %+v", row)
			}
		}
	}
	if !found {
		t.Fatalf("applied row missing after reopen")
	}

	// Invalid id is rejected; a well-formed but unknown id is a silent no-op
	// (upstream returns without error for a missing row).
	if err := store.Applied("../../evil"); err == nil {
		t.Fatalf("Applied with invalid id should fail")
	}
	if err := store.Applied(strings.Repeat("0", 32)); err != nil {
		t.Fatalf("Applied on unknown id should be a no-op: %v", err)
	}
}

func TestPreviewCounterFloorsAtZero(t *testing.T) {
	store, root := newTestStore(t)
	row := addJPEG(t, store, "s", "lib", 1, "preview", 10)
	// Simulate a stale/incorrect index where preview is already 0 but the row
	// is still a preview (upstream does max(0, value-1)).
	file := readIndex(t, root)
	file.Counters.Preview = 0
	raw, _ := json.MarshalIndent(file, "", "  ")
	if err := os.WriteFile(filepath.Join(historyDir(root), "index.json"), raw, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	if _, err := Open(root); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := store.Applied(row.ID); err != nil {
		t.Fatalf("Applied: %v", err)
	}
	listing, _ := store.Listing(50, 10)
	if listing.Counts.Preview != 0 || listing.Counts.Uploaded != 1 {
		t.Fatalf("preview should floor at 0, uploaded increment: %+v", listing.Counts)
	}
}

func TestFailurePersists(t *testing.T) {
	store, root := newTestStore(t)
	store.Failure()
	store.Failure()
	store.Failure()
	listing, _ := store.Listing(50, 10)
	if listing.Counts.Failed != 3 || listing.Total != 0 {
		t.Fatalf("after failures: %+v", listing)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	listing, _ = reopened.Listing(50, 10)
	if listing.Counts.Failed != 3 {
		t.Fatalf("failed counter not persisted: %+v", listing.Counts)
	}
	// A concurrent Add after failures keeps the failed counter.
	if _, err := store.Add(Row{ServerID: "s", LibraryID: "l", Format: "jpeg", Status: "updated"},
		jpegData(t, 64, 36, color.RGBA{R: 1, G: 1, B: 1, A: 0xff}), true, 10); err != nil {
		t.Fatalf("Add: %v", err)
	}
	listing, _ = store.Listing(50, 10)
	if listing.Counts.Failed != 3 || listing.Counts.Generated != 1 || listing.Counts.Uploaded != 1 {
		t.Fatalf("counters after Add: %+v", listing.Counts)
	}
}

// --------------------------------------------------------------------------
// index recovery
// --------------------------------------------------------------------------

func TestIndexRecoveryFromBackupAndEmptyRebuild(t *testing.T) {
	t.Run("corrupt main recovers from mirror", func(t *testing.T) {
		store, root := newTestStore(t)
		a := addJPEG(t, store, "s", "lib", 1, "updated", 10)
		b := addJPEG(t, store, "s", "lib", 2, "updated", 10)
		indexPath := filepath.Join(historyDir(root), "index.json")
		if err := os.WriteFile(indexPath, []byte("{broken json"), 0o644); err != nil {
			t.Fatalf("corrupt index: %v", err)
		}
		reopened, err := Open(root)
		if err != nil {
			t.Fatalf("Open after corruption: %v", err)
		}
		note := reopened.RecoveryNote()
		if note == "" || !strings.Contains(note, "恢复") {
			t.Fatalf("recovery note = %q", note)
		}
		listing, _ := reopened.Listing(50, 10)
		if listing.Total != 2 || listing.Counts.Generated != 2 {
			t.Fatalf("rows not recovered from mirror: %+v", listing)
		}
		for _, id := range []string{a.ID, b.ID} {
			if _, _, err := reopened.Read(id, false); err != nil {
				t.Fatalf("recovered row unreadable: %v", err)
			}
		}
		// The damaged raw file is preserved.
		entries, _ := os.ReadDir(historyDir(root))
		quarantined := false
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "index.corrupt-") {
				quarantined = true
			}
		}
		if !quarantined {
			t.Fatalf("corrupt index was not quarantined: %v", entryNames(entries))
		}
	})

	t.Run("missing main restores from mirror", func(t *testing.T) {
		store, root := newTestStore(t)
		a := addJPEG(t, store, "s", "lib", 1, "updated", 10)
		if err := os.Remove(filepath.Join(historyDir(root), "index.json")); err != nil {
			t.Fatalf("remove index: %v", err)
		}
		reopened, err := Open(root)
		if err != nil {
			t.Fatalf("Open after missing index: %v", err)
		}
		if !strings.Contains(reopened.RecoveryNote(), "缺失") {
			t.Fatalf("recovery note = %q", reopened.RecoveryNote())
		}
		listing, _ := reopened.Listing(50, 10)
		if listing.Total != 1 || listing.Items[0].ID != a.ID {
			t.Fatalf("row not restored: %+v", listing)
		}
		if _, err := os.Stat(filepath.Join(historyDir(root), "index.json")); err != nil {
			t.Fatalf("index.json not recreated: %v", err)
		}
	})

	t.Run("both copies corrupt rebuilds empty history", func(t *testing.T) {
		store, root := newTestStore(t)
		addJPEG(t, store, "s", "lib", 1, "updated", 10)
		for _, name := range []string{"index.json", "index.json.bak"} {
			if err := os.WriteFile(filepath.Join(historyDir(root), name), []byte("not-json"), 0o644); err != nil {
				t.Fatalf("corrupt %s: %v", name, err)
			}
		}
		reopened, err := Open(root)
		if err != nil {
			t.Fatalf("Open after total index loss: %v", err)
		}
		note := reopened.RecoveryNote()
		if note == "" || !strings.Contains(note, "空历史") {
			t.Fatalf("recovery note = %q", note)
		}
		listing, _ := reopened.Listing(50, 10)
		if listing.Total != 0 || listing.Counts != (Counts{}) {
			t.Fatalf("expected empty history: %+v", listing)
		}
		// The store still works afterwards.
		newRow := addJPEG(t, reopened, "s", "lib", 2, "updated", 10)
		listing, _ = reopened.Listing(50, 10)
		if listing.Total != 1 || listing.Items[0].ID != newRow.ID {
			t.Fatalf("store unusable after rebuild: %+v", listing)
		}
		// Both damaged files were preserved.
		corrupts := 0
		entries, _ := os.ReadDir(historyDir(root))
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "index.corrupt-") {
				corrupts++
			}
		}
		if corrupts < 2 {
			t.Fatalf("expected both damaged copies quarantined, got %d: %v", corrupts, entryNames(entries))
		}
	})

	t.Run("valid JSON without rows is fine", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(historyDir(root), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(historyDir(root), "index.json"), []byte(`{"version":1}`), 0o644); err != nil {
			t.Fatalf("write index: %v", err)
		}
		store, err := Open(root)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if note := store.RecoveryNote(); note != "" {
			t.Fatalf("valid empty index should not be a recovery: %q", note)
		}
		listing, _ := store.Listing(50, 10)
		if listing.Total != 0 {
			t.Fatalf("unexpected rows: %+v", listing)
		}
	})
}

func TestIndexSymlinkRejected(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(target, []byte(`{"version":1,"rows":[],"counters":{}}`), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.MkdirAll(historyDir(root), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(historyDir(root), "index.json")); err != nil {
		t.Skipf("symlinks unavailable on this platform: %v", err)
	}
	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "链接") {
		t.Fatalf("symlinked index must be rejected, got %v", err)
	}
}

func TestHistoryDirSymlinkRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, historyDir(root)); err != nil {
		t.Skipf("symlinks unavailable on this platform: %v", err)
	}
	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "链接") {
		t.Fatalf("symlinked history directory must be rejected, got %v", err)
	}
}

// --------------------------------------------------------------------------
// concurrency
// --------------------------------------------------------------------------

func TestConcurrentAccess(t *testing.T) {
	store, root := newTestStore(t)
	stable, err := store.Add(Row{
		ServerID: "s", LibraryID: "concurrent", Format: "jpeg", Status: "preview", Name: "stable",
	}, jpegData(t, 320, 180, color.RGBA{R: 250, G: 250, B: 250, A: 0xff}), true, 100)
	if err != nil {
		t.Fatalf("seed stable row: %v", err)
	}

	const writers = 6
	const perWriter = 10
	var wg sync.WaitGroup
	errCh := make(chan error, writers*perWriter+64)
	var mu sync.Mutex
	ids := map[string]struct{}{}

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < perWriter; j++ {
				i := w*perWriter + j
				status := "updated"
				if i%2 == 0 {
					status = "preview"
				}
				row, err := store.Add(Row{
					ServerID: "s", LibraryID: "concurrent", Format: "jpeg", Status: status,
					Name: fmt.Sprintf("row-%d", i),
				}, jpegData(t, 320, 180, variantColor(i)), true, 100)
				if err != nil {
					errCh <- fmt.Errorf("writer %d/%d: %w", w, j, err)
					return
				}
				mu.Lock()
				if _, dup := ids[row.ID]; dup {
					mu.Unlock()
					errCh <- fmt.Errorf("duplicate ID %s", row.ID)
					return
				}
				ids[row.ID] = struct{}{}
				mu.Unlock()
			}
		}(w)
	}

	// Failure counter writer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			store.Failure()
		}
	}()

	// Reader goroutines: listing, reading original/thumbnail, Applying the
	// stable preview row. None may return an error.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if _, err := store.Listing(500, 100); err != nil {
				errCh <- fmt.Errorf("listing: %w", err)
				return
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if _, _, err := store.Read(stable.ID, false); err != nil {
				errCh <- fmt.Errorf("read stable: %w", err)
				return
			}
			if _, _, err := store.Read(stable.ID, true); err != nil {
				errCh <- fmt.Errorf("read stable thumbnail: %w", err)
				return
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := store.Applied(stable.ID); err != nil {
				errCh <- fmt.Errorf("applied stable: %w", err)
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent access error: %v", err)
	}

	if len(ids) != writers*perWriter {
		t.Fatalf("expected %d unique added IDs, got %d", writers*perWriter, len(ids))
	}
	listing, err := store.Listing(500, 100)
	if err != nil {
		t.Fatalf("final Listing: %v", err)
	}
	if listing.Total != 1+writers*perWriter || len(listing.Items) != listing.Total {
		t.Fatalf("final rows: total=%d items=%d", listing.Total, len(listing.Items))
	}
	// stable Add: generated=1, preview=1; 60 adds: 30 preview + 30 updated;
	// 10 failures; Applied(stable) moves one preview to uploaded exactly once.
	wantCounts := Counts{Generated: 61, Uploaded: 30 + 1, Preview: 1 + 30 - 1, Failed: 10}
	if listing.Counts != wantCounts {
		t.Fatalf("final counts = %+v, want %+v", listing.Counts, wantCounts)
	}
	stableRow, ok := findRow(listing, stable.ID)
	if !ok || stableRow.Status != "updated" {
		t.Fatalf("stable row not promoted: %+v ok=%v", stableRow, ok)
	}
	// Every remaining row must have readable files; the index must reload.
	for _, row := range listing.Items {
		if _, _, err := store.Read(row.ID, false); err != nil {
			t.Fatalf("final Read %s: %v", row.ID, err)
		}
		if _, _, err := store.Read(row.ID, true); err != nil {
			t.Fatalf("final Read thumbnail %s: %v", row.ID, err)
		}
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	reloaded, err := reopened.Listing(500, 100)
	if err != nil || reloaded.Counts != wantCounts || reloaded.Total != listing.Total {
		t.Fatalf("reloaded state mismatch: %+v err=%v", reloaded, err)
	}
	assertNoTempFiles(t, historyDir(root))
}

func TestConcurrentDeleteAndAdd(t *testing.T) {
	store, root := newTestStore(t)
	seeded := make([]Row, 20)
	for i := range seeded {
		seeded[i] = addJPEG(t, store, "s", "race", i, "updated", 100)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := 0; g < 2; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			// Delete 5 seeded rows per goroutine.
			ids := make([]string, 0, 5)
			for i := 0; i < 5; i++ {
				ids = append(ids, seeded[g*5+i].ID)
			}
			if _, err := store.Delete(ids); err != nil {
				errCh <- fmt.Errorf("delete %d: %w", g, err)
			}
		}(g)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				idx := 1000 + g*10 + i
				if _, err := store.Add(Row{
					ServerID: "s", LibraryID: "race", Format: "jpeg", Status: "updated",
				}, jpegData(t, 320, 180, variantColor(idx)), true, 100); err != nil {
					errCh <- fmt.Errorf("add %d/%d: %w", g, i, err)
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent add/delete: %v", err)
	}

	reopened, err := Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	listing, err := reopened.Listing(500, 100)
	if err != nil {
		t.Fatalf("Listing: %v", err)
	}
	if listing.Total != 30 {
		t.Fatalf("rows after 20 seed - 10 deleted + 20 added = %d, want 30", listing.Total)
	}
	if listing.Counts.Generated != 40 || listing.Counts.Uploaded != 40 {
		t.Fatalf("counters after race: %+v", listing.Counts)
	}
	for _, row := range listing.Items {
		if _, _, err := reopened.Read(row.ID, false); err != nil {
			t.Fatalf("row %s points at unreadable data: %v", row.ID, err)
		}
		if _, _, err := reopened.Read(row.ID, true); err != nil {
			t.Fatalf("row %s thumbnail unreadable: %v", row.ID, err)
		}
	}
	entries, _ := os.ReadDir(historyDir(root))
	// Each row owns exactly two files; index files are the only extras.
	imageFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "index.") {
			continue
		}
		imageFiles++
	}
	if imageFiles != 2*listing.Total {
		t.Fatalf("image files = %d, want %d", imageFiles, 2*listing.Total)
	}
	assertNoTempFiles(t, historyDir(root))
}

func findRow(listing *Listing, id string) (Row, bool) {
	for _, row := range listing.Items {
		if row.ID == id {
			return row, true
		}
	}
	return Row{}, false
}
