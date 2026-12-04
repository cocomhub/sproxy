// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_remove_test.go 锁定「删池必须带走该池的**全部**状态文件」。
//
// 真实缺陷（2026-12-04 生产实测）：`teardownPool` 只删 `<pool>.json`，漏了
//   - `<pool>.d/`（分片目录）
//   - `<pool>.awaiting_upload.json`（唯一副本清单）
//   - `<pool>.access.json`（LRU 时间）
// 生产取证：删除 `probe-cli` 池后 `<meta/cache>/probe-cli.awaiting_upload.json` 仍在。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRemoveStateFiles_CoversAllArtifacts 锁定四类产物全部删除 + 幂等 + 不误删兄弟池。
func TestRemoveStateFiles_CoversAllArtifacts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "p")
	own := []string{
		base + ".json",
		filepath.Join(dir, "p"+shardDirSuffix, "0.json"),
		filepath.Join(dir, "p"+shardDirSuffix, "1.json"),
		base + ".awaiting_upload.json",
		base + ".access.json",
	}
	for _, p := range own {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", p, err)
		}
	}
	// 兄弟池（名字前缀相同）与历史平铺分片必须完好。
	sibling := []string{
		filepath.Join(dir, "p2.json"),
		filepath.Join(dir, "p2"+shardDirSuffix, "0.json"),
		base + ".s0.json",
	}
	for _, p := range sibling {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", p, err)
		}
	}

	if err := RemoveStateFiles(base + ".json"); err != nil {
		t.Fatalf("RemoveStateFiles: %v", err)
	}
	for _, p := range own {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("应已删除：%s（err=%v）", p, err)
		}
	}
	for _, p := range sibling {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("兄弟池文件不得被删：%s（err=%v）", p, err)
		}
	}
	// 幂等：文件都不在了也不报错（删除池可重复调用）。
	if err := RemoveStateFiles(base + ".json"); err != nil {
		t.Fatalf("第二次调用应幂等：%v", err)
	}
}
