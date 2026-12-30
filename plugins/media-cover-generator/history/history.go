// Package history implements the MediaCoverGenerator's plugin-owned, immutable
// cover history.
//
// Layout (under the covers root supplied to Open):
//
//	<root>/history/index.json       JSON index: rows + lifetime counters (atomic writes)
//	<root>/history/index.json.bak   mirror of the last successfully written index
//	<root>/history/<id>.<suffix>    original cover bytes (jpg|png|gif|webp)
//	<root>/history/<id>.thumb.jpg   640x360 "fit" JPEG thumbnail (quality 85, no upscale)
//
// Upstream uses SQLite plus a file lock. The Go plugin is a single process, so
// this package uses a process-local mutex and atomic whole-file rewrites. All
// exported methods on a Store are safe for concurrent use by goroutines.
//
// Open is idempotent per covers root within one process: it returns the shared
// Store for that root and reloads index.json under the store lock. This lets
// the HTTP API open (and close nothing) per request while still observing
// writes made through other Store values, and lets a later Open notice an
// index that was damaged or replaced on disk. It is not safe for multiple
// plugin processes sharing one data directory.
//
// Behaviour notes checked against upstream history.py:
//
//   - Counters are lifetime event counters. Every Add increments "generated"
//     and either "uploaded" (status=updated) or "preview" (status=preview),
//     even when saveRecent=false writes nothing and even when the content is
//     deduplicated. Delete never changes counters; Applied moves one preview
//     event to uploaded.
//   - Rows are retained per server_id+library_id, newest perLibraryLimit rows.
//     Pruning happens on Add only, like upstream. Listing accepts
//     perLibraryLimit for API symmetry but never prunes (upstream listing does
//     not prune either).
//   - Listing.Total is the number of retained rows (upstream: len(rows)), not
//     the number of rows returned in Items; Items is truncated to the clamped
//     page limit (10..500, 0 means the upstream default 50).
//   - Upstream's "imported" token (server:library:sha256) only guards the
//     legacy import_latest path; a regular upstream add still appends a row.
//     This package has no import API. Per the port contract, Add deduplicates
//     against rows that are still present: a second Add for the same
//     server_id+library_id+sha256 does not append another row (counters still
//     increment). An existing preview row is promoted to updated when the same
//     content is later added as updated; an updated row is never demoted.
//     Deleting a row allows the same content to be recorded again.
//   - A damaged index is quarantined (index.corrupt-<timestamp>.json) and
//     recovered from index.json.bak when possible; otherwise the store starts
//     with an empty index. Individually malformed rows are skipped and the
//     original index is kept as index.invalid-<timestamp>.json. RecoveryNote
//     reports what happened.
package history

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	indexVersion = 1

	indexFileName = "index.json"
	indexBackup   = "index.json.bak"

	defaultPageLimit  = 50
	minPageLimit      = 10
	maxPageLimit      = 500
	defaultLibraryCap = 10
	minLibraryCap     = 1
	maxLibraryCap     = 100

	// maxCoverBytes is the host upload ceiling mirrored from upstream
	// encoding.py (MAX_FILE_BYTES = 20 MiB). History files are never larger.
	maxCoverBytes = 20 * 1024 * 1024
	// maxReadBytes also caps reads of thumbnails; a thumbnail is tiny in
	// practice, but the same ceiling keeps a tampered index/file harmless.
	maxReadBytes = 20 * 1024 * 1024

	// historyTimeFormat is RFC3339 in UTC with a fixed-width fractional part.
	// The fixed width keeps lexicographic order equal to chronological order,
	// which upstream relies on when sorting by created_at.
	historyTimeFormat = "2006-01-02T15:04:05.000000000Z"

	statusPreview = "preview"
	statusUpdated = "updated"
)

// formatSuffix maps the generator's format names to history file suffixes,
// exactly like upstream history.py (jpeg->jpg, apng->png, gif->gif, webp->webp).
var formatSuffix = map[string]string{
	"jpeg": "jpg",
	"apng": "png",
	"gif":  "gif",
	"webp": "webp",
}

// suffixFormat is the inverse of formatSuffix. A static PNG history row is
// stored as format=apng (the upstream format name for all PNG output) with
// suffix=png; the Animated flag carries the actual animation state.
var suffixFormat = map[string]string{
	"jpg":  "jpeg",
	"png":  "apng",
	"gif":  "gif",
	"webp": "webp",
}

// Row is one immutable cover record as exposed to the API and persisted in the
// index. The json shape matches the upstream payload (minus output_path).
type Row struct {
	ID           string `json:"id"`
	ServerID     string `json:"server_id"`
	Suffix       string `json:"suffix"` // jpg|png|gif|webp
	Animated     bool   `json:"animated"`
	CreatedAt    string `json:"created_at"` // UTC RFC3339
	Resolution   string `json:"resolution"` // W×H (upstream uses the multiplication sign)
	Bytes        int64  `json:"bytes"`
	SHA256       string `json:"sha256"`
	Status       string `json:"status"` // preview|updated
	Style        string `json:"style"`
	Format       string `json:"format"`
	LibraryID    string `json:"library_id"`
	Name         string `json:"name"`
	SourceImages int    `json:"source_images,omitempty"`
	ItemCount    int    `json:"item_count,omitempty"`
}

// Counts are lifetime event counters, mirroring upstream's counters table.
type Counts struct {
	Generated int `json:"generated"`
	Uploaded  int `json:"uploaded"`
	Preview   int `json:"preview"`
	Failed    int `json:"failed"`
}

// Listing is the /history payload. Items is truncated to Limit; Total is the
// number of retained history rows before truncation (upstream: len(rows)).
type Listing struct {
	Items  []Row  `json:"items"`
	Limit  int    `json:"limit"`
	Total  int    `json:"total"`
	Counts Counts `json:"counts"`
}

// indexFile is the on-disk index format. Unknown JSON fields are ignored on
// load so a future version can add data without breaking this reader.
type indexFile struct {
	Version  int    `json:"version"`
	Rows     []Row  `json:"rows"`
	Counters Counts `json:"counters"`
}

// Store is the history store for one covers root. See the package comment.
type Store struct {
	mu sync.Mutex

	root       string // absolute covers root
	dir        string // <root>/history
	indexPath  string
	backupPath string

	rows   []Row // sorted by CreatedAt desc, then ID desc
	counts Counts

	recovery string
}

var errNilStore = errors.New("历史存储未初始化")

var (
	errIDInvalid      = errors.New("历史封面标识无效")
	errPathInvalid    = errors.New("历史封面路径无效")
	errListingMissing = errors.New("历史封面已清理，请刷新列表")
)

var (
	storeRegistryMu sync.Mutex
	storeRegistry   = map[string]*Store{}
)

// Open creates or opens the history under coversRoot (the plugin's
// <dataDir>/covers directory), reloads index.json, and recovers it if needed.
// A damaged index is quarantined and restored from index.json.bak when
// possible; a corrupt index without a usable backup is replaced by an empty
// index rather than blocking the plugin. RecoveryNote reports what happened.
//
// For one covers root the same Store is returned to every caller in this
// process (the root package opens per request). Each Open reloads the index,
// so independent Store handles stay consistent with writes already committed
// through any of them.
func Open(coversRoot string) (*Store, error) {
	coversRoot = strings.TrimSpace(coversRoot)
	if coversRoot == "" {
		return nil, errors.New("历史封面根目录不能为空")
	}
	abs, err := filepath.Abs(coversRoot)
	if err != nil {
		return nil, fmt.Errorf("解析历史封面根目录失败: %w", err)
	}
	key := abs
	if runtime.GOOS == "windows" {
		// Windows paths are case-insensitive; share state even if callers
		// spell the same directory with different casing.
		key = strings.ToLower(abs)
	}
	storeRegistryMu.Lock()
	s := storeRegistry[key]
	if s == nil {
		s = &Store{
			root:       abs,
			dir:        filepath.Join(abs, "history"),
			indexPath:  filepath.Join(abs, "history", indexFileName),
			backupPath: filepath.Join(abs, "history", indexBackup),
		}
		storeRegistry[key] = s
	}
	storeRegistryMu.Unlock()

	// Serialize with all store operations and reload from disk. The index is
	// small; reloading on Open is what makes per-request handles consistent.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ensureDir(s.dir); err != nil {
		return nil, err
	}
	s.recovery = ""
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// ensureDir creates dir, refusing a symlink or non-directory at the final
// component (upstream: "历史目录不能是链接").
func ensureDir(dir string) error {
	if st, err := os.Lstat(dir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return errors.New("历史目录不能是链接")
		}
		if !st.IsDir() {
			return fmt.Errorf("历史目录不可用：%s 不是目录", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取历史目录失败: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建历史目录失败: %w", err)
	}
	// Re-check after MkdirAll so a pre-existing link is never accepted.
	if st, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("读取历史目录失败: %w", err)
	} else if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("历史目录不能是链接")
	}
	return nil
}

// RecoveryNote returns a human-readable description of any index recovery or
// row repair performed by Open, or "" when the index loaded cleanly.
func (s *Store) RecoveryNote() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recovery
}

// load reads the index, applying recovery rules. Called by Open before the
// store is published to other goroutines.
func (s *Store) load() error {
	raw, err := readRegularFile(s.indexPath, 0)
	switch {
	case err == nil:
		parsed, perr := parseIndex(raw)
		if perr == nil {
			if parsed.dropped == 0 && !parsed.repaired {
				s.rows, s.counts = parsed.rows, parsed.counts
				return nil
			}
			qpath, qerr := s.quarantine(raw, "invalid")
			if qerr != nil {
				return fmt.Errorf("历史索引含 %d 条无效记录，且无法备份原文件: %w", parsed.dropped, qerr)
			}
			s.rows, s.counts = parsed.rows, parsed.counts
			if parsed.dropped > 0 {
				s.appendNote(fmt.Sprintf("历史索引含 %d 条无效记录，已忽略；原文件备份为 %s", parsed.dropped, filepath.Base(qpath)))
			}
			if parsed.repaired {
				s.appendNote("历史计数包含负值，已按 0 修正")
			}
			if err := s.persistLocked(s.rows, s.counts); err != nil {
				return fmt.Errorf("重写修复后的历史索引失败: %w", err)
			}
			return nil
		}
		return s.recoverCorruptIndex(raw, perr)

	case errors.Is(err, os.ErrNotExist):
		// No primary index. Restore from the mirror if it is usable.
		braw, berr := readRegularFile(s.backupPath, 0)
		if berr == nil {
			if parsed, perr := parseIndex(braw); perr == nil {
				s.rows, s.counts = parsed.rows, parsed.counts
				s.appendNote("历史索引缺失，已从 " + indexBackup + " 恢复")
				if parsed.dropped > 0 {
					s.appendNote(fmt.Sprintf("备份含 %d 条无效记录，已忽略", parsed.dropped))
				}
				if err := s.persistLocked(s.rows, s.counts); err != nil {
					return fmt.Errorf("恢复历史索引失败: %w", err)
				}
				return nil
			}
			s.appendNote("历史索引与备份均已损坏，已按空历史启动")
		} else if !errors.Is(berr, os.ErrNotExist) {
			return fmt.Errorf("读取历史索引备份失败: %w", berr)
		}
		s.rows, s.counts = []Row{}, Counts{}
		return nil

	default:
		return fmt.Errorf("读取历史索引失败: %w", err)
	}
}

// recoverCorruptIndex quarantines an unparseable index and recovers from the
// mirror. Without a usable mirror it starts with an empty history and rebuilds
// the index, so a damaged file never prevents the plugin from running.
func (s *Store) recoverCorruptIndex(raw []byte, cause error) error {
	qpath, qerr := s.quarantine(raw, "corrupt")
	if qerr != nil {
		return fmt.Errorf("历史索引损坏（%v），且无法备份原文件: %w", cause, qerr)
	}
	note := fmt.Sprintf("历史索引损坏，原文件已备份为 %s", filepath.Base(qpath))

	braw, berr := readRegularFile(s.backupPath, 0)
	if berr == nil {
		if parsed, perr := parseIndex(braw); perr == nil {
			s.rows, s.counts = parsed.rows, parsed.counts
			note += "，已从 " + indexBackup + " 恢复"
			if parsed.dropped > 0 {
				note += fmt.Sprintf("（备份中 %d 条无效记录已忽略）", parsed.dropped)
			}
			s.recovery = note
			if err := s.persistLocked(s.rows, s.counts); err != nil {
				return fmt.Errorf("恢复历史索引失败: %w", err)
			}
			return nil
		}
		// A second copy of the damaged file is kept before it is replaced.
		if bq, bqerr := s.quarantine(braw, "corrupt"); bqerr == nil {
			note += "；备份同样损坏，已备份为 " + filepath.Base(bq)
		}
	} else if !errors.Is(berr, os.ErrNotExist) {
		return fmt.Errorf("读取历史索引备份失败: %w", berr)
	}

	s.rows, s.counts = []Row{}, Counts{}
	s.recovery = note + "，已按空历史重建"
	if err := s.persistLocked(s.rows, s.counts); err != nil {
		return fmt.Errorf("重建历史索引失败: %w", err)
	}
	return nil
}

func (s *Store) appendNote(note string) {
	if note == "" {
		return
	}
	if s.recovery == "" {
		s.recovery = note
		return
	}
	s.recovery += "；" + note
}

// quarantine writes raw bytes to a unique index.<kind>-<timestamp>.json file
// so a damaged index is preserved for inspection.
func (s *Store) quarantine(raw []byte, kind string) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("index.%s-%s.json", kind, stamp)
		if i > 0 {
			name = fmt.Sprintf("index.%s-%s-%d.json", kind, stamp, i)
		}
		path := filepath.Join(s.dir, name)
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := writeFileAtomic(path, raw, 0o644); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", errors.New("无法生成唯一的索引备份文件名")
}

// readRegularFile reads path without following a final-component symlink and
// without reading directories. maxBytes <= 0 means no size limit.
func readRegularFile(path string, maxBytes int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("历史索引不能是链接")
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("历史索引不是普通文件：%s", filepath.Base(path))
	}
	if maxBytes > 0 && st.Size() > maxBytes {
		return nil, fmt.Errorf("文件超过大小上限（%d 字节）", maxBytes)
	}
	return os.ReadFile(path)
}

// parsedIndex is the validated form of an index file.
type parsedIndex struct {
	rows     []Row
	counts   Counts
	dropped  int  // malformed or duplicate-ID rows that were ignored
	repaired bool // counters contained negative values
}

// parseIndex decodes and validates the index. It never returns a nil rows
// slice. Rows are validated individually: structurally invalid entries are
// dropped (and counted) instead of failing the whole index.
func parseIndex(raw []byte) (*parsedIndex, error) {
	var file indexFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("索引不是有效的 JSON: %w", err)
	}
	parsed := &parsedIndex{
		rows:   make([]Row, 0, len(file.Rows)),
		counts: sanitizeCounts(file.Counters),
	}
	if parsed.counts != file.Counters {
		parsed.repaired = true
	}
	for _, row := range file.Rows {
		normalized, ok := normalizeRow(row)
		if !ok {
			parsed.dropped++
			continue
		}
		parsed.rows = append(parsed.rows, normalized)
	}
	sortRows(parsed.rows)
	// Keep the newest record for a duplicated ID (rows are newest first).
	seen := make(map[string]struct{}, len(parsed.rows))
	kept := parsed.rows[:0]
	for _, row := range parsed.rows {
		if _, dup := seen[row.ID]; dup {
			parsed.dropped++
			continue
		}
		seen[row.ID] = struct{}{}
		kept = append(kept, row)
	}
	parsed.rows = kept
	return parsed, nil
}

// normalizeRow validates and canonicalizes one persisted row. It returns false
// for rows that cannot be safely listed/served.
func normalizeRow(row Row) (Row, bool) {
	if !isValidID(row.ID) {
		return Row{}, false
	}
	suffix := strings.ToLower(strings.TrimSpace(row.Suffix))
	expectedFormat, ok := suffixFormat[suffix]
	if !ok {
		return Row{}, false
	}
	format := strings.ToLower(strings.TrimSpace(row.Format))
	if format == "" {
		format = expectedFormat
	}
	if mapped, ok := formatSuffix[format]; !ok || mapped != suffix {
		return Row{}, false
	}
	status := strings.ToLower(strings.TrimSpace(row.Status))
	if status == "" {
		status = statusPreview
	}
	if status != statusPreview && status != statusUpdated {
		return Row{}, false
	}
	created, ok := normalizeTimestamp(row.CreatedAt)
	if !ok {
		return Row{}, false
	}
	sha := strings.ToLower(strings.TrimSpace(row.SHA256))
	if sha != "" && !isHexSHA256(sha) {
		return Row{}, false
	}
	if row.Bytes < 0 {
		row.Bytes = 0
	}
	if row.SourceImages < 0 {
		row.SourceImages = 0
	}
	if row.ItemCount < 0 {
		row.ItemCount = 0
	}
	row.Suffix = suffix
	row.Format = format
	row.Status = status
	row.CreatedAt = created
	row.SHA256 = sha
	return row, true
}

func sanitizeCounts(c Counts) Counts {
	if c.Generated < 0 {
		c.Generated = 0
	}
	if c.Uploaded < 0 {
		c.Uploaded = 0
	}
	if c.Preview < 0 {
		c.Preview = 0
	}
	if c.Failed < 0 {
		c.Failed = 0
	}
	return c
}

func sortRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].CreatedAt != rows[j].CreatedAt {
			return rows[i].CreatedAt > rows[j].CreatedAt
		}
		return rows[i].ID > rows[j].ID
	})
}

// normalizeTimestamp parses RFC3339 (with or without fractional seconds) and
// returns the canonical UTC fixed-width form used for sorting. A few legacy
// layouts without a zone are accepted as UTC; everything else is invalid.
func normalizeTimestamp(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	layouts := []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05"}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC().Format(historyTimeFormat), true
		}
	}
	return "", false
}

func isValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidFileSuffix(suffix string) bool {
	switch suffix {
	case "jpg", "png", "gif", "webp", "thumb.jpg":
		return true
	}
	return false
}

// newUUID returns 32 lowercase hex digits from a random UUID v4.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:]), nil
}

// filePath returns the on-disk path for a validated id+suffix, refusing any
// separator, traversal or non-whitelisted suffix.
func (s *Store) filePath(id, suffix string) (string, error) {
	if !isValidID(id) {
		return "", errIDInvalid
	}
	if !isValidFileSuffix(suffix) {
		return "", errPathInvalid
	}
	path := filepath.Join(s.dir, id+"."+suffix)
	if filepath.Dir(path) != s.dir || filepath.Base(path) != id+"."+suffix {
		return "", errPathInvalid
	}
	return path, nil
}

// writeFileAtomic writes data to path via a temp file in the same directory,
// fsync and an atomic rename. Existing content is preserved on any failure.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".history-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	// Best-effort directory sync for crash durability; ignored where the
	// platform does not support syncing a directory handle.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// persistLocked atomically writes rows+counts to index.json and mirrors the
// same content to index.json.bak. Callers hold s.mu.
func (s *Store) persistLocked(rows []Row, counts Counts) error {
	if rows == nil {
		rows = []Row{}
	}
	data, err := json.MarshalIndent(indexFile{Version: indexVersion, Rows: rows, Counters: counts}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.indexPath, data, 0o644); err != nil {
		return err
	}
	// The primary index is already durable; a failed mirror only weakens
	// recovery for the next open and must not fail this operation.
	_ = writeFileAtomic(s.backupPath, data, 0o644)
	return nil
}

func (s *Store) findIndexLocked(id string) int {
	for i := range s.rows {
		if s.rows[i].ID == id {
			return i
		}
	}
	return -1
}

// findDuplicateLocked finds an existing row with the same server, library,
// content hash and suffix. The suffix check keeps a corrupt index from making
// us return a row whose file extension does not match the fresh bytes.
func (s *Store) findDuplicateLocked(row Row) int {
	if row.SHA256 == "" {
		return -1
	}
	for i := range s.rows {
		existing := &s.rows[i]
		if existing.ServerID == row.ServerID &&
			existing.LibraryID == row.LibraryID &&
			existing.SHA256 == row.SHA256 &&
			existing.Suffix == row.Suffix {
			return i
		}
	}
	return -1
}

func (s *Store) idInUseLocked(id string) bool {
	return s.findIndexLocked(id) >= 0
}

func (s *Store) fileExistsLocked(id, suffix string) bool {
	path, err := s.filePath(id, suffix)
	if err != nil {
		return true
	}
	_, err = os.Lstat(path)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func cloneRows(rows []Row) []Row {
	out := make([]Row, len(rows))
	copy(out, rows)
	return out
}

// mergeDuplicateRow refreshes display metadata from the new Add while keeping
// the immutable identity (ID, CreatedAt, content hash, scope). A preview row
// becomes updated when the same content is later generated for upload; an
// updated row is never demoted back to preview. Counters are handled by the
// caller and still reflect both Add events.
func mergeDuplicateRow(existing, fresh Row) Row {
	if existing.Status != statusUpdated && fresh.Status == statusUpdated {
		existing.Status = statusUpdated
	}
	existing.Name = fresh.Name
	existing.Style = fresh.Style
	existing.Resolution = fresh.Resolution
	existing.Bytes = fresh.Bytes
	existing.Animated = fresh.Animated
	existing.SourceImages = fresh.SourceImages
	existing.ItemCount = fresh.ItemCount
	return existing
}

// clampLibraryLimit mirrors upstream: missing/zero falls back to 10, then the
// value is clamped to 1..100.
func clampLibraryLimit(limit int) int {
	if limit == 0 {
		return defaultLibraryCap
	}
	if limit < minLibraryCap {
		return minLibraryCap
	}
	if limit > maxLibraryCap {
		return maxLibraryCap
	}
	return limit
}

func incrementCounts(counts *Counts, status string) {
	counts.Generated++
	if status == statusUpdated {
		counts.Uploaded++
	} else {
		counts.Preview++
	}
}

// pruneRows keeps the newest limit rows for serverID+libraryID and returns the
// kept rows plus the rounded-out rows. Rows are already sorted newest first.
func pruneRows(rows []Row, serverID, libraryID string, limit int) (kept, pruned []Row) {
	kept = make([]Row, 0, len(rows))
	seen := 0
	for _, row := range rows {
		if row.ServerID == serverID && row.LibraryID == libraryID {
			if seen >= limit {
				pruned = append(pruned, row)
				continue
			}
			seen++
		}
		kept = append(kept, row)
	}
	return kept, pruned
}

func (s *Store) writeRowFilesLocked(row Row, data, thumb []byte) error {
	originalPath, err := s.filePath(row.ID, row.Suffix)
	if err != nil {
		return err
	}
	thumbPath, err := s.filePath(row.ID, "thumb.jpg")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(originalPath, data, 0o644); err != nil {
		return fmt.Errorf("写入历史封面失败: %w", err)
	}
	if err := writeFileAtomic(thumbPath, thumb, 0o644); err != nil {
		_ = os.Remove(originalPath)
		return fmt.Errorf("写入历史缩略图失败: %w", err)
	}
	return nil
}

// removeRowFilesLocked deletes the original and thumbnail of a row. Missing
// files are ignored; symlinks and unexpected file types are refused rather
// than followed.
func (s *Store) removeRowFilesLocked(row Row) error {
	for _, suffix := range []string{row.Suffix, "thumb.jpg"} {
		path, err := s.filePath(row.ID, suffix)
		if err != nil {
			return err
		}
		st, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("读取历史封面文件失败: %w", err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return errPathInvalid
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("删除历史封面文件失败: %w", err)
		}
	}
	return nil
}

// filesHealthyLocked reports whether the duplicate row's original and
// thumbnail still exist as regular files. A missing file is repaired by Add
// from the freshly supplied bytes.
func (s *Store) filesHealthyLocked(row Row) bool {
	for _, suffix := range []string{row.Suffix, "thumb.jpg"} {
		path, err := s.filePath(row.ID, suffix)
		if err != nil {
			return false
		}
		st, err := os.Lstat(path)
		if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return false
		}
		if suffix == row.Suffix && row.Bytes > 0 && st.Size() != row.Bytes {
			return false
		}
	}
	return true
}

// prepareRow validates data/format/status, decodes the image for dimensions
// and animation state, and renders the thumbnail. It performs all expensive
// work outside the store lock.
func prepareRow(row Row, data []byte) (Row, []byte, error) {
	if len(data) == 0 {
		return Row{}, nil, errors.New("封面数据为空")
	}
	if len(data) > maxCoverBytes {
		return Row{}, nil, fmt.Errorf("封面数据超过 %d 字节上限", maxCoverBytes)
	}
	format := strings.ToLower(strings.TrimSpace(row.Format))
	if format == "" {
		format = "jpeg" // upstream result.get("format", "jpeg")
	}
	suffix, ok := formatSuffix[format]
	if !ok {
		return Row{}, nil, fmt.Errorf("不支持的封面格式：%q", row.Format)
	}
	status := strings.ToLower(strings.TrimSpace(row.Status))
	if status == "" {
		status = statusPreview
	}
	if status != statusPreview && status != statusUpdated {
		return Row{}, nil, fmt.Errorf("历史封面状态无效：%q", row.Status)
	}
	createdAt := row.CreatedAt
	if strings.TrimSpace(createdAt) == "" {
		createdAt = time.Now().UTC().Format(historyTimeFormat)
	} else {
		normalized, ok := normalizeTimestamp(createdAt)
		if !ok {
			return Row{}, nil, fmt.Errorf("历史封面创建时间不是有效的 RFC3339 时间：%q", row.CreatedAt)
		}
		createdAt = normalized
	}
	id, err := newUUID()
	if err != nil {
		return Row{}, nil, fmt.Errorf("生成历史封面标识失败: %w", err)
	}

	info, img, err := inspectCover(format, data)
	if err != nil {
		return Row{}, nil, err
	}
	thumb, err := makeThumbnail(img)
	if err != nil {
		return Row{}, nil, err
	}
	sum := sha256.Sum256(data)
	out := row
	out.ID = id
	out.Suffix = suffix
	out.Format = format
	out.Status = status
	out.CreatedAt = createdAt
	out.Animated = info.Animated
	out.Resolution = fmt.Sprintf("%d×%d", info.Width, info.Height)
	out.Bytes = int64(len(data))
	out.SHA256 = hex.EncodeToString(sum[:])
	if out.SourceImages < 0 {
		out.SourceImages = 0
	}
	if out.ItemCount < 0 {
		out.ItemCount = 0
	}
	return out, thumb, nil
}

// Add validates data, appends a history row (subject to deduplication and the
// per-library retention limit), writes the original and thumbnail atomically,
// and persists the index.
//
// It returns the completed Row (with ID, CreatedAt, Resolution, Bytes, SHA256
// and Animated filled in). When saveRecent is false only the counters are
// updated and the returned Row is not persisted. The returned row on a
// duplicate Add is the existing history row (its metadata refreshed and a
// preview promoted to updated), not a new record.
func (s *Store) Add(row Row, data []byte, saveRecent bool, perLibraryLimit int) (Row, error) {
	if s == nil {
		return Row{}, errNilStore
	}
	prepared, thumb, err := prepareRow(row, data)
	if err != nil {
		return Row{}, err
	}
	limit := clampLibraryLimit(perLibraryLimit)

	s.mu.Lock()
	defer s.mu.Unlock()

	nextCounts := s.counts
	incrementCounts(&nextCounts, prepared.Status)

	// save_recent_covers=false: count the event, write no row and no files.
	// Upstream returns before decoding; this API still validates/decodes so it
	// can return a complete Row, but the persisted result is identical.
	if !saveRecent {
		if err := s.persistLocked(s.rows, nextCounts); err != nil {
			return Row{}, fmt.Errorf("保存历史计数失败: %w", err)
		}
		s.counts = nextCounts
		return prepared, nil
	}

	// Same content already in history: do not append another row. Counters
	// still count this generation (upstream increments counters on every add).
	if idx := s.findDuplicateLocked(prepared); idx >= 0 {
		nextRows := cloneRows(s.rows)
		nextRows[idx] = mergeDuplicateRow(nextRows[idx], prepared)
		// Heal a duplicate whose files were removed or truncated externally.
		if !s.filesHealthyLocked(nextRows[idx]) {
			if err := s.writeRowFilesLocked(nextRows[idx], data, thumb); err != nil {
				return Row{}, err
			}
		}
		if err := s.persistLocked(nextRows, nextCounts); err != nil {
			return Row{}, fmt.Errorf("保存历史索引失败: %w", err)
		}
		s.rows, s.counts = nextRows, nextCounts
		return nextRows[idx], nil
	}

	// UUID collision is astronomically unlikely, but check index and files so
	// a damaged store can never have two rows share a file set.
	for attempt := 0; ; attempt++ {
		if !s.idInUseLocked(prepared.ID) &&
			!s.fileExistsLocked(prepared.ID, prepared.Suffix) &&
			!s.fileExistsLocked(prepared.ID, "thumb.jpg") {
			break
		}
		if attempt >= 8 {
			return Row{}, errors.New("无法生成唯一的历史封面标识，请重试")
		}
		id, idErr := newUUID()
		if idErr != nil {
			return Row{}, fmt.Errorf("生成历史封面标识失败: %w", idErr)
		}
		prepared.ID = id
	}

	all := make([]Row, 0, len(s.rows)+1)
	all = append(all, s.rows...)
	all = append(all, prepared)
	sortRows(all)
	kept, pruned := pruneRows(all, prepared.ServerID, prepared.LibraryID, limit)

	// A caller-supplied CreatedAt older than the retention window can cause
	// the fresh row to be pruned immediately. Do not write files in that case.
	keptNew := false
	for i := range kept {
		if kept[i].ID == prepared.ID {
			keptNew = true
			break
		}
	}
	if keptNew {
		if err := s.writeRowFilesLocked(prepared, data, thumb); err != nil {
			return Row{}, err
		}
	}
	if err := s.persistLocked(kept, nextCounts); err != nil {
		if keptNew {
			_ = s.removeRowFilesLocked(prepared)
		}
		return Row{}, fmt.Errorf("保存历史索引失败: %w", err)
	}
	s.rows, s.counts = kept, nextCounts

	// Delete rounded-out files only after the index no longer references
	// them. A failed cleanup leaves an unreferenced file, never a row that
	// points at a missing file.
	for _, old := range pruned {
		_ = s.removeRowFilesLocked(old)
	}
	return prepared, nil
}

// Failure increments the lifetime "failed" counter and persists it. Upstream
// has no error return here; if persisting fails the counter is still kept in
// memory and flushed by the next successful write.
func (s *Store) Failure() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	nextCounts := s.counts
	nextCounts.Failed++
	if err := s.persistLocked(s.rows, nextCounts); err != nil {
		s.counts = nextCounts
		return
	}
	s.counts = nextCounts
}

// Listing returns the newest rows truncated to the clamped page limit (10..500;
// 0 means the upstream default 50), the total number of retained rows, and the
// complete lifetime counters. perLibraryLimit is accepted for API symmetry
// with Add/the configuration; upstream listing does not prune, so it is not
// used here.
func (s *Store) Listing(pageLimit, perLibraryLimit int) (*Listing, error) {
	if s == nil {
		return nil, errNilStore
	}
	_ = perLibraryLimit
	limit := pageLimit
	if limit == 0 {
		limit = defaultPageLimit
	}
	if limit < minPageLimit {
		limit = minPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	count := len(s.rows)
	if count > limit {
		count = limit
	}
	items := make([]Row, count)
	copy(items, s.rows[:count])
	return &Listing{
		Items:  items,
		Limit:  limit,
		Total:  len(s.rows),
		Counts: s.counts,
	}, nil
}

// Delete removes 1..500 history rows and their original/thumbnail files and
// returns the number of rows actually removed. IDs must be 32 lowercase hex
// digits. Unknown IDs are ignored; duplicate IDs count once. Counters are not
// touched (upstream: "does not reset counters").
func (s *Store) Delete(ids []string) (int, error) {
	if s == nil {
		return 0, errNilStore
	}
	if len(ids) < 1 || len(ids) > 500 {
		return 0, errors.New("请选择要清理的历史封面")
	}
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if !isValidID(id) {
			return 0, errIDInvalid
		}
		wanted[id] = struct{}{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	nextRows := make([]Row, 0, len(s.rows))
	removed := make([]Row, 0, len(wanted))
	for _, row := range s.rows {
		if _, ok := wanted[row.ID]; ok {
			removed = append(removed, row)
			continue
		}
		nextRows = append(nextRows, row)
	}
	if len(removed) == 0 {
		return 0, nil
	}
	// Files first, as upstream does. Missing files are tolerated so a
	// half-cleaned store can still have its records cleared.
	for _, row := range removed {
		if err := s.removeRowFilesLocked(row); err != nil {
			return 0, err
		}
	}
	if err := s.persistLocked(nextRows, s.counts); err != nil {
		return 0, fmt.Errorf("保存历史索引失败: %w", err)
	}
	s.rows = nextRows
	return len(removed), nil
}

// Read returns a row and its original bytes, or its 640x360 JPEG thumbnail when
// thumbnail is true. The id is validated before any path is built, the file
// must be a regular non-symlink file inside the history directory, and the
// original is checked against the stored size and SHA-256 so truncated or
// tampered files produce a clear error instead of being served.
func (s *Store) Read(id string, thumbnail bool) (Row, []byte, error) {
	if s == nil {
		return Row{}, nil, errNilStore
	}
	if !isValidID(id) {
		return Row{}, nil, errIDInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findIndexLocked(id)
	if idx < 0 {
		return Row{}, nil, errListingMissing
	}
	row := s.rows[idx]
	if !isValidFileSuffix(row.Suffix) || row.Suffix == "thumb.jpg" {
		return Row{}, nil, errPathInvalid
	}
	suffix := row.Suffix
	label := "历史封面文件"
	if thumbnail {
		suffix = "thumb.jpg"
		label = "历史封面缩略图"
	}
	path, err := s.filePath(id, suffix)
	if err != nil {
		return Row{}, nil, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Row{}, nil, fmt.Errorf("%s已丢失，请重新生成", label)
		}
		return Row{}, nil, fmt.Errorf("读取%s失败: %w", label, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return Row{}, nil, errPathInvalid
	}
	if st.Size() <= 0 {
		return Row{}, nil, fmt.Errorf("%s为空或已损坏", label)
	}
	if st.Size() > maxReadBytes {
		return Row{}, nil, fmt.Errorf("%s超过 %d 字节读取上限", label, maxReadBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Row{}, nil, fmt.Errorf("读取%s失败: %w", label, err)
	}
	if int64(len(data)) != st.Size() {
		return Row{}, nil, fmt.Errorf("%s在读取期间发生变化，请重试", label)
	}
	if thumbnail {
		if err := validateMediaMagic("jpg", data); err != nil {
			return Row{}, nil, fmt.Errorf("%s已损坏", label)
		}
		if _, err := jpegConfig(data); err != nil {
			return Row{}, nil, fmt.Errorf("%s已损坏：无法解析 JPEG", label)
		}
		return row, data, nil
	}
	if row.Bytes > 0 && int64(len(data)) != row.Bytes {
		return Row{}, nil, fmt.Errorf("%s与索引记录的大小不一致，文件可能已损坏", label)
	}
	if row.SHA256 != "" {
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != row.SHA256 {
			return Row{}, nil, fmt.Errorf("%s与索引记录的 SHA-256 不一致，文件可能已损坏", label)
		}
	}
	if err := validateMediaMagic(row.Suffix, data); err != nil {
		return Row{}, nil, fmt.Errorf("%s已损坏：内容与格式不符", label)
	}
	return row, data, nil
}

// Applied marks a row as uploaded and moves one lifetime preview event to
// uploaded (upstream: uploaded+1, preview=max(0,preview-1)). It is idempotent:
// an already updated row causes no counter change and no write. A malformed id
// is rejected; a well-formed id that no longer exists is a no-op, matching
// upstream's silent return.
func (s *Store) Applied(id string) error {
	if s == nil {
		return errNilStore
	}
	if !isValidID(id) {
		return errIDInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findIndexLocked(id)
	if idx < 0 {
		return nil
	}
	if s.rows[idx].Status == statusUpdated {
		return nil
	}
	nextRows := cloneRows(s.rows)
	nextRows[idx].Status = statusUpdated
	nextCounts := s.counts
	nextCounts.Uploaded++
	if nextCounts.Preview > 0 {
		nextCounts.Preview--
	}
	if err := s.persistLocked(nextRows, nextCounts); err != nil {
		return fmt.Errorf("保存历史索引失败: %w", err)
	}
	s.rows, s.counts = nextRows, nextCounts
	return nil
}
