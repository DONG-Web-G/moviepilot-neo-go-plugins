package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	sourceCacheMaxItems = 128
	sourceCacheMaxBytes = 48 << 20
	sourceCacheMaxFile  = 8 << 20
)

// sourceCache 对应上游 source_images.py 的按 tag 图片二级缓存。
type sourceCache struct {
	mu   sync.Mutex
	root string
}

func newSourceCache(dataDir string) (*sourceCache, error) {
	root := filepath.Join(dataDir, "covers", "source-cache")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &sourceCache{root: root}, nil
}

func sourceCacheKey(serverID, itemID, imageType, tag string) string {
	return sha256Hex([]byte(serverID + "\x00" + itemID + "\x00" + imageType + "\x00" + tag))
}

func (c *sourceCache) pathFor(key string) (string, error) {
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		return "", errors.New("图片缓存键无效")
	}
	return filepath.Join(c.root, key+".img"), nil
}

func (c *sourceCache) read(key string) ([]byte, bool) {
	path, err := c.pathFor(key)
	if err != nil {
		return nil, false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > sourceCacheMaxFile {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > sourceCacheMaxFile {
		return nil, false
	}
	return data, true
}

func (c *sourceCache) write(key string, data []byte) error {
	if len(data) == 0 || len(data) > sourceCacheMaxFile {
		return nil
	}
	path, err := c.pathFor(key)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tmp, err := os.CreateTemp(c.root, ".img-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	c.pruneLocked()
	return nil
}

func (c *sourceCache) pruneLocked() {
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return
	}
	type item struct {
		name string
		mod  int64
		size int64
	}
	items := make([]item, 0, len(entries))
	var total int64
	for _, e := range entries {
		if !isSourceCacheFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{name: e.Name(), mod: info.ModTime().UnixNano(), size: info.Size()})
		total += info.Size()
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mod == items[j].mod {
			return items[i].name < items[j].name
		}
		return items[i].mod < items[j].mod
	})
	for len(items) > sourceCacheMaxItems || total > sourceCacheMaxBytes {
		old := items[0]
		items = items[1:]
		if err := os.Remove(filepath.Join(c.root, old.name)); err == nil {
			total -= old.size
		}
	}
}

func (c *sourceCache) clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := os.ReadDir(c.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var firstErr error
	for _, e := range entries {
		if !isSourceCacheFileName(e.Name()) {
			continue
		}
		path := filepath.Join(c.root, e.Name())
		info, lerr := os.Lstat(path)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// isSourceCacheFileName 对应上游 _CACHE_NAME：严格 64 位小写十六进制 + .img。
func isSourceCacheFileName(name string) bool {
	if !strings.HasSuffix(name, ".img") || len(name) != 68 {
		return false
	}
	for _, r := range name[:64] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
