package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// browseDirEntryLimit 限制单次目录列表返回的子目录数量，避免超大目录拖垮 iframe。
const browseDirEntryLimit = 1000

type browsePathEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// localBrowseRoots 收集宿主已配置的本地根目录（下载/整理/监控），
// 与宿主 /host/v1/storage/list 的白名单口径一致；目录选择器只能从这些根进入。
func localBrowseRoots(mappings []pluginsdk.DirectoryMapping) []browsePathEntry {
	seen := map[string]bool{}
	out := make([]browsePathEntry, 0, len(mappings)*2)
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || !safePathText(raw) {
			return
		}
		clean := portableCleanPath(raw)
		if clean == "" || !isPortableAbsPath(clean) {
			return
		}
		key := pathKey(clean)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, browsePathEntry{Name: clean, Path: clean})
	}
	for _, d := range mappings {
		storage := strings.ToLower(strings.TrimSpace(d.Storage))
		libraryStorage := strings.ToLower(strings.TrimSpace(d.LibraryStorage))
		if storage == "" || storage == "local" {
			add(d.DownloadPath)
		}
		if libraryStorage == "" || libraryStorage == "local" {
			add(d.LibraryPath)
		}
		add(d.StrmPath)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Path) < strings.ToLower(out[j].Path)
	})
	return out
}

// browseDirectories 通过宿主受控接口列出本地目录，供 iframe 目录选择器消费。
// 不直接读取插件进程所在文件系统：只返回宿主白名单根及其子目录，路径越界由宿主再校验。
func (p *Plugin) browseDirectories(ctx context.Context, rawPath string) (map[string]any, error) {
	h := p.getHost()
	if h == nil {
		return nil, errors.New("宿主未初始化，无法浏览本地目录")
	}
	caps := p.capabilities(ctx)
	if !caps.BrowseDirectories.Supported {
		reason := strings.TrimSpace(caps.BrowseDirectories.Reason)
		if reason == "" {
			reason = "宿主未提供受控本地目录读取能力"
		}
		return nil, errors.New(reason)
	}
	mappings, err := h.ListDirectories(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取宿主本地目录配置失败: %w", err)
	}
	roots := localBrowseRoots(mappings)
	rootPaths := make([]string, 0, len(roots))
	for _, root := range roots {
		rootPaths = append(rootPaths, root.Path)
	}
	rootView := func(notice string) map[string]any {
		out := map[string]any{
			"current":   "/",
			"parent":    "",
			"home":      true,
			"root_view": true,
			"roots":     roots,
			"folders":   roots,
		}
		if notice != "" {
			out["notice"] = notice
		}
		return out
	}
	if len(roots) == 0 {
		return nil, errors.New("宿主尚未配置本地下载/整理/监控根目录，无法选择目录")
	}
	raw := strings.TrimSpace(rawPath)
	if raw == "" || raw == "/" || raw == `\` || raw == "." {
		return rootView(""), nil
	}
	if !safeAbsolutePath(raw) {
		return rootView("路径无效或不在宿主已配置的本地根目录内，已返回可用根目录"), nil
	}
	clean := portableCleanPath(raw)
	if clean == "" || isFilesystemRoot(clean) {
		return rootView("路径无效或不在宿主已配置的本地根目录内，已返回可用根目录"), nil
	}
	// 不在此处按字面根路径拦截：宿主允许根可能是符号链接，/host/v1/storage/list
	// 会解析真实路径并做白名单/符号链接逃逸校验；越界或非法路径由宿主拒绝后回退根视图。
	entries, err := h.ListStorageFiles(ctx, "local", clean)
	if err != nil {
		notice := "无法读取该目录（不在宿主白名单或不可访问），已返回可用根目录"
		if isStoragePathGone(err) {
			notice = "目录不存在或已被移除，已返回可用根目录"
		}
		pluginsdk.LogWarn("HardDiskGuard 读取本地目录失败", map[string]any{"error": err.Error()})
		return rootView(notice), nil
	}
	folders := make([]browsePathEntry, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		entryPath := portableCleanPath(entry.Path)
		if entryPath == "" {
			entryPath = path.Join(clean, name)
		}
		if name == "" {
			name = path.Base(entryPath)
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			continue
		}
		if entryPath == "" || !isPortableAbsPath(entryPath) || hasDotDotSegment(entryPath) {
			continue
		}
		key := pathKey(entryPath)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		folders = append(folders, browsePathEntry{Name: name, Path: entryPath})
	}
	sort.Slice(folders, func(i, j int) bool {
		li, lj := strings.ToLower(folders[i].Name), strings.ToLower(folders[j].Name)
		if li == lj {
			return folders[i].Name < folders[j].Name
		}
		return li < lj
	})
	truncated := false
	if len(folders) > browseDirEntryLimit {
		folders = folders[:browseDirEntryLimit]
		truncated = true
	}
	parent := ""
	atRoot := false
	for _, root := range rootPaths {
		if pathEqualPortable(clean, root) {
			atRoot = true
			break
		}
	}
	if !atRoot {
		if candidate := path.Dir(clean); candidate != "." && candidate != "/" && candidate != clean && isPortableAbsPath(candidate) && !isFilesystemRoot(candidate) {
			parent = candidate
		}
	}
	return map[string]any{
		"current":   clean,
		"parent":    parent,
		"home":      false,
		"root_view": false,
		"roots":     roots,
		"folders":   folders,
		"truncated": truncated,
	}, nil
}
