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

// TestRemoveStateFilesIfPresent_ReportsWhetherAnythingRemoved 锁定「有无残留」的区分。
//
// 调用方（运行期建池）要区分两种情形：本来就没有残留（静默）与清理了历史残留（必须告警，
// 说明此前删池漏清了侧文件）。若该函数一律返回 true，日志就会被无意义告警淹没。
func TestRemoveStateFilesIfPresent_ReportsWhetherAnythingRemoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "p.json")

	removed, err := RemoveStateFilesIfPresent(statePath)
	if err != nil || removed {
		t.Fatalf("无残留时 = (%v, %v)，want (false, nil)", removed, err)
	}
	// 只放一个侧文件，也应被判为「有残留」并清掉。
	side := filepath.Join(dir, "p.awaiting_upload.json")
	if werr := os.WriteFile(side, []byte("{}"), 0o600); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	removed, err = RemoveStateFilesIfPresent(statePath)
	if err != nil || !removed {
		t.Fatalf("有侧文件时 = (%v, %v)，want (true, nil)", removed, err)
	}
	if _, serr := os.Stat(side); !os.IsNotExist(serr) {
		t.Fatalf("侧文件应已删除：%v", serr)
	}
}

// TestListOrphanStateBases_ReportsUnownedArtifacts 锁定「无主状态产物可见」。
//
// 背景（2026-12-04 生产实测）：`<meta/cache>/` 里长期有 `legacy-mydisk.json` /
// `legacy-mydisk.awaiting_upload.json` / `probe-cli.awaiting_upload.json` —— 都是历史删池
// 漏清的产物。它们完全静默：运维不知道存在，也不知道「重建同名池会继承它们」。
// 本函数只**报告**不删除（删除需人工或经重建自动清理），避免误删正在使用的状态。
func TestListOrphanStateBases_ReportsUnownedArtifacts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 已知池 pool1 的四类产物 + 两个无主池的产物（含只残留侧文件的情形）。
	files := []string{
		"pool1.json", "pool1.awaiting_upload.json", "pool1.access.json",
		"pool1.d/0.json",
		"legacy.json", "legacy.awaiting_upload.json",
		"orphan.awaiting_upload.json",
		"unrelated.txt", // 非状态产物，不得被报为孤儿
	}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if werr := os.WriteFile(p, []byte("{}"), 0o600); werr != nil {
			t.Fatalf("WriteFile(%s): %v", p, werr)
		}
	}
	got, err := ListOrphanStateBases(dir, map[string]struct{}{"pool1": {}})
	if err != nil {
		t.Fatalf("ListOrphanStateBases: %v", err)
	}
	if len(got) != 2 || got[0] != "legacy" || got[1] != "orphan" {
		t.Fatalf("孤儿基名 = %v，want [legacy orphan]", got)
	}
	// 目录不存在 ⇒ 空（首次运行不得报错）。
	empty, err := ListOrphanStateBases(filepath.Join(dir, "nope"), nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("目录不存在 = (%v, %v)，want ([], nil)", empty, err)
	}
}
