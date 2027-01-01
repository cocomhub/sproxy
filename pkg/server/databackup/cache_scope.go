// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func normalizeCacheScope(scope CacheScope) (CacheScope, error) {
	s := CacheScope(strings.ToLower(strings.TrimSpace(string(scope))))
	if s == "" {
		return CacheScopeFull, nil
	}
	switch s {
	case CacheScopeFull, CacheScopePending, CacheScopeConfig:
		return s, nil
	default:
		return "", fmt.Errorf("databackup: 不支持的 cache-scope %q（仅 full|pending|config）", scope)
	}
}

func cacheScopeWarnings(scope CacheScope, pending []CachePendingSummary) []string {
	switch scope {
	case CacheScopePending:
		return []string{"cache-scope=pending：仅归档 awaiting_upload 唯一副本物理文件，clean/派生缓存不归档"}
	case CacheScopeConfig:
		if len(pending) > 0 {
			return []string{"cache-scope=config：不归档缓存物理内容，但存在 awaiting_upload（create 将拒绝，请改用 pending/full）"}
		}
		return []string{"cache-scope=config：不归档缓存物理内容（仅迁移缓存配置/状态）"}
	default:
		return nil
	}
}

func (aw *archiveWriter) prepareCacheScope(plan *Plan) error {
	aw.pendingCacheFile = map[string]map[string]struct{}{}
	if aw.cacheScope == CacheScopeFull {
		return nil
	}
	for _, root := range plan.Roots {
		if root.CoveredBy != "" || root.Kind != RootCache {
			continue
		}
		if aw.cacheScope == CacheScopeConfig {
			continue
		}
		files, warnings, err := pendingCacheFilesForRoot(plan.StorageRoot, root)
		if err != nil {
			return err
		}
		aw.pendingCacheFile[root.ID] = files
		aw.manifest.Warnings = append(aw.manifest.Warnings, warnings...)
	}
	return nil
}

func pendingCacheFilesForRoot(storageRoot string, root RootSpec) (map[string]struct{}, []string, error) {
	pool, idx, ok := parseCacheRootID(root.ID)
	if !ok {
		return nil, []string{fmt.Sprintf("无法解析缓存 root ID %q，pending scope 跳过该 root", root.ID)}, nil
	}
	statePath := filepath.Join(storageRoot, "meta", "cache", pool+".json")
	if _, err := os.Stat(statePath); err != nil {
		if os.IsNotExist(err) {
			return map[string]struct{}{}, nil, nil
		}
		return nil, nil, fmt.Errorf("databackup: 检查缓存池状态库 %q 失败: %w", statePath, err)
	}
	store, err := cache.OpenStore(statePath)
	if err != nil {
		return nil, nil, fmt.Errorf("databackup: 打开缓存池状态库 %q 失败: %w", statePath, err)
	}
	files := map[string]struct{}{}
	store.Range(func(e cache.Entry) bool {
		if e.State != cache.StateAwaitingUpload || e.Storage != idx {
			return true
		}
		for _, rel := range e.LocalPaths() {
			files[rel] = struct{}{}
		}
		return true
	})
	return files, nil, nil
}

func parseCacheRootID(id string) (pool string, idx int, ok bool) {
	if !strings.HasPrefix(id, "cache:") {
		return "", 0, false
	}
	rest := strings.TrimPrefix(id, "cache:")
	i := strings.LastIndex(rest, ":")
	if i <= 0 || i+1 >= len(rest) {
		return "", 0, false
	}
	n, err := strconv.Atoi(rest[i+1:])
	if err != nil {
		return "", 0, false
	}
	return rest[:i], n, true
}

func (aw *archiveWriter) walkScopedCacheRoot(ctx context.Context, root RootSpec) error {
	if aw.cacheScope == CacheScopeConfig {
		return nil
	}
	if !rootExists(root.OriginalPath) {
		aw.manifest.Warnings = append(aw.manifest.Warnings, fmt.Sprintf("缓存池 root %s 不存在或不是目录（pending scope 跳过）: %s", root.ID, root.OriginalPath))
		return nil
	}
	files := aw.pendingCacheFile[root.ID]
	if len(files) == 0 {
		return nil
	}
	aw.hardLinks[root.ID] = map[string]string{}
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err := aw.walkScopedCacheFile(root, rel); err != nil {
			return err
		}
	}
	return nil
}

func (aw *archiveWriter) walkScopedCacheFile(root RootSpec, rel string) error {
	fullPath := filepath.Join(root.OriginalPath, filepath.FromSlash(rel))
	info, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			aw.manifest.Warnings = append(aw.manifest.Warnings, fmt.Sprintf("缓存池 root %s 的 awaiting_upload 文件缺失（已跳过）: %s", root.ID, rel))
			return nil
		}
		return fmt.Errorf("databackup: 检查等待上传缓存文件 %s/%s 失败: %w", root.ID, rel, err)
	}
	if !info.Mode().IsRegular() {
		aw.manifest.Warnings = append(aw.manifest.Warnings, fmt.Sprintf("缓存池 root %s 的 awaiting_upload 路径不是普通文件（已跳过）: %s", root.ID, rel))
		return nil
	}
	return aw.addEntry(root, fullPath, rel)
}
