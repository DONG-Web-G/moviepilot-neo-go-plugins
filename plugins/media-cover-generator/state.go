package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// coverRecord 对应上游 context.items 中按 server:library 保存的最新记录，
// 用于跳过未变化封面、源签名快速跳过以及历史导入/重新应用。
type coverRecord struct {
	Status          string `json:"status"`
	OutputPath      string `json:"output_path,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Bytes           int64  `json:"bytes,omitempty"`
	SourceImages    int    `json:"source_images,omitempty"`
	SourceSignature string `json:"source_signature,omitempty"`
	ItemCount       int    `json:"item_count,omitempty"`
	Name            string `json:"name,omitempty"`
	Style           string `json:"style,omitempty"`
	Format          string `json:"format,omitempty"`
	Resolution      string `json:"resolution,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	Error           string `json:"error,omitempty"`
}

type stateStore struct {
	mu      sync.Mutex
	path    string
	records map[string]coverRecord
}

func stateRecordKey(serverID, libraryID string) string {
	return serverID + ":" + libraryID
}

func newStateStore(dataDir string) (*stateStore, error) {
	if dataDir == "" {
		return nil, errors.New("插件数据目录未初始化")
	}
	coversDir := filepath.Join(dataDir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建封面数据目录失败: %w", err)
	}
	s := &stateStore{
		path:    filepath.Join(coversDir, "state.json"),
		records: map[string]coverRecord{},
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("读取封面状态失败: %w", err)
	}
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.records); err != nil {
		// 状态损坏不应阻塞插件运行：备份后按空状态继续。
		_ = os.Rename(s.path, s.path+".corrupt")
		s.records = map[string]coverRecord{}
		return s, nil
	}
	if s.records == nil {
		s.records = map[string]coverRecord{}
	}
	return s, nil
}

func (s *stateStore) Get(serverID, libraryID string) (coverRecord, bool) {
	if s == nil {
		return coverRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[stateRecordKey(serverID, libraryID)]
	return rec, ok
}

func (s *stateStore) Set(serverID, libraryID string, rec coverRecord) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[stateRecordKey(serverID, libraryID)] = rec
	return s.saveLocked()
}

func (s *stateStore) saveLocked() error {
	data, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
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
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	return nil
}

func (s *stateStore) markedUpdated(serverID, libraryID, sha string) {
	rec, ok := s.Get(serverID, libraryID)
	if !ok {
		return
	}
	rec.Status = "updated"
	rec.SHA256 = sha
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = s.Set(serverID, libraryID, rec)
}
