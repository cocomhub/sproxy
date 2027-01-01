// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// discoverUICachePools 读取 storage/meta/cache-pools.ui.yaml 中的动态缓存池声明。
// 同名池以 sproxy.yaml 的 cache_pools 优先（与启动 ApplyCachePoolsOverlay 语义一致）。
func discoverUICachePools(cfg *config.Config) ([]config.CachePoolConfig, error) {
	pools, err := config.LoadCachePoolsOverlay(config.CachePoolsOverlayPath(cfg.StorageRoot))
	if err != nil {
		return nil, fmt.Errorf("databackup: 读取动态缓存池覆盖文件失败: %w", err)
	}
	if len(pools) == 0 {
		return nil, nil
	}
	yamlNames := make(map[string]struct{}, len(cfg.CachePools))
	for i := range cfg.CachePools {
		yamlNames[cfg.CachePools[i].Name] = struct{}{}
	}
	out := make([]config.CachePoolConfig, 0, len(pools))
	for i := range pools {
		p := pools[i]
		if strings.TrimSpace(p.Name) == "" {
			continue
		}
		if _, exists := yamlNames[p.Name]; exists {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// discoverUICacheRoots 把 UI 动态缓存池的外部盘路径纳入 full 备份 root 图。
// 位于既有 root 内的路径会由 root 图自动标记 covered_by；同路径重复只保留首个 root。
func discoverUICacheRoots(cfg *config.Config, uiPools []config.CachePoolConfig) ([]RootSpec, []string) {
	var roots []RootSpec
	var warnings []string
	seenPaths := make(map[string]struct{})
	for i := range cfg.CachePools {
		for j := range cfg.CachePools[i].Storages {
			if canon := canonicalRootPath(cfg.CachePools[i].Storages[j].Path); canon != "" {
				seenPaths[canon] = struct{}{}
			}
		}
	}
	for _, pool := range uiPools {
		roots, warnings = appendUICachePoolRoots(pool, seenPaths, roots, warnings)
	}
	return roots, warnings
}

func appendUICachePoolRoots(pool config.CachePoolConfig, seenPaths map[string]struct{}, roots []RootSpec, warnings []string) ([]RootSpec, []string) {
	for j := range pool.Storages {
		canon := canonicalRootPath(strings.TrimSpace(pool.Storages[j].Path))
		if canon == "" {
			continue
		}
		if _, dup := seenPaths[canon]; dup {
			continue
		}
		seenPaths[canon] = struct{}{}
		if !rootExists(canon) {
			warnings = append(warnings, fmt.Sprintf("动态缓存池 %s 盘路径不存在或不是目录（跳过）：%s", pool.Name, canon))
			continue
		}
		roots = append(roots, RootSpec{ID: fmt.Sprintf("cache:%s:%d", pool.Name, j), Kind: RootCache, OriginalPath: canon})
	}
	return roots, warnings
}
