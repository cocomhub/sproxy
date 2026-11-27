// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

// cache_symlink_unix_test.go 锁定缓存盘路径**本身**是符号链接时被拒绝（Windows 建链接
// 需特权，故本用例只在非 Windows 生效）。防止缓存被指向池外目录（可能是某卷根）。
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCachePools_SymlinkStorageRejected_Unix(t *testing.T) {
	t.Parallel()
	cfg := cacheTestCfg(t)
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "cache-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("建符号链接: %v", err)
	}
	cfg.CachePools = []CachePoolConfig{{
		Name:       "p1",
		Storages:   []CacheStorageConfig{{Path: link, MaxBytes: 1 << 30}},
		Watermark:  0.9,
		ReserveMin: 1 << 20,
	}}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("符号链接盘应被拒绝, got %v", err)
	}
}
