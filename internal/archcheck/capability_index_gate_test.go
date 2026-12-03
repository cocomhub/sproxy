// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// capability_index_gate_test.go 是「**能力矩阵必须实时准确**」的门禁（R71）。
//
// 触发背景（用户明示 2026-12-03）：
//
//	「后端能力矩阵也要有并且基础能力要实时更新，有变化必须立刻写入，避免过时」
//
// 实测事故：`AGENTS.md` 的能力矩阵漏登记 **13 个带 `Assert*` 查询助手的能力接口**
// （`BatchVerifier` / `RapidRefresher` / `ChecksumProvider` / `ContentLocator` /
// `DirMetaCleaner` / `MD5Lister` / `MetaAuditor` / `MetaPrewarmer` / `NameLister` /
// `OrphanAuditor` / `ReconcileCapable` / `SourceStatter` / `StagingQuotaSettable`）——
// 表里没有 ⇒ 下一个人查表查不到 ⇒ **必然重复实现**（前端已因此出过一次事故：
// 自造 `gen/nextGen/isCurrent` 而无视 `latest.js`）。
//
// 判据（扫描代码 ↔ 比对表格，双向）：
//  1. **正向**：每个「带 `Assert<Name>(` 查询助手的能力接口」都必须出现在 AGENTS.md 的
//     能力矩阵里（`<Name>` 作为词元出现即可）。
//  2. **反向**：矩阵里登记为 `pkg/**.go` / `internal/**.go` 的提供方路径必须真实存在
//     （防「能力已删、表没删」的表漂移）。
//  3. 扫描面下限：扫到的能力接口数不得低于阈值（防「扫描逻辑被改窄 ⇒ 恒绿」）。
//
// 为什么用「Assert 助手」作为能力判据：本仓约定**可选能力接口**一律配 `Assert<X>` 查询
// 助手（`AssertRangeReader` / `AssertWriteIfAbsent` …），它是「这是给消费方用的能力」的
// 机械可识别标志；普通领域接口（无 Assert 助手）不在此门禁范围。

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// capAssertRe 匹配 `func Assert<Name>(`（能力查询助手）。
var capAssertRe = regexp.MustCompile(`func Assert([A-Z]\w*)\(`)

// capTypeRe 匹配 `type <Name> interface {`。
var capTypeRe = regexp.MustCompile(`(?m)^type ([A-Z]\w*) interface \{`)

// capIndexMinCaps 是能力接口数量下限（只增不减；低于它 ⇒ 扫描面被改窄）。
const capIndexMinCaps = 15

// capIndexSkipDirs 不参与扫描的目录（测试数据 / 构建产物 / 前端）。
var capIndexSkipDirs = []string{
	".git", "build", "node_modules", "testdata", "web", ".worktrees", "docs",
}

// scanCapabilityInterfaces 返回 `能力接口名 → 定义所在文件（相对仓库根）`。
func scanCapabilityInterfaces(t *testing.T, root string) map[string]string {
	t.Helper()
	assertNames := map[string]bool{}
	capDefs := map[string]string{}

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			base := d.Name()
			for _, skip := range capIndexSkipDirs {
				if base == skip || rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		src := string(data)
		for _, m := range capAssertRe.FindAllStringSubmatch(src, -1) {
			assertNames[m[1]] = true
		}
		for _, m := range capTypeRe.FindAllStringSubmatch(src, -1) {
			if _, ok := capDefs[m[1]]; !ok {
				capDefs[m[1]] = rel
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描能力接口失败: %v", err)
	}

	out := map[string]string{}
	for name := range assertNames {
		if rel, ok := capDefs[name]; ok {
			out[name] = rel
		}
	}
	return out
}

// TestCapabilityIndex_AllCapabilitiesListed 正向：能力接口必须在能力矩阵里登记。
func TestCapabilityIndex_AllCapabilitiesListed(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	caps := scanCapabilityInterfaces(t, root)
	if len(caps) < capIndexMinCaps {
		t.Fatalf("扫描到的能力接口过少（%d < %d）—— 扫描面被改窄或门禁失效", len(caps), capIndexMinCaps)
	}

	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatalf("读取 AGENTS.md: %v", err)
	}
	text := string(agents)
	// 只看能力矩阵段，避免正文里偶然提到也算登记。
	start := strings.Index(text, "## 能力矩阵与收敛原则")
	end := strings.Index(text, "### 收敛原则")
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("AGENTS.md 里找不到「能力矩阵与收敛原则」段（门禁锚点失效）")
	}
	matrix := text[start:end]

	var missing []string
	for name, rel := range caps {
		if !strings.Contains(matrix, name) {
			missing = append(missing, name+" ("+rel+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("这些「带 Assert* 查询助手的能力接口」未登记到 AGENTS.md 能力矩阵（下一个人查不到 ⇒ 必然重复实现）：\n  %s\n"+
			"修法：在矩阵表加一行（能力 / 提供方 / 关键 API / 约定·用法），并在同一 PR 内提交。",
			strings.Join(missing, "\n  "))
	}
}

// TestCapabilityIndex_RegisteredProvidersExist 反向：矩阵登记的提供方路径必须存在。
func TestCapabilityIndex_RegisteredProvidersExist(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatalf("读取 AGENTS.md: %v", err)
	}
	text := string(agents)
	start := strings.Index(text, "## 能力矩阵与收敛原则")
	end := strings.Index(text, "### 收敛原则")
	if start < 0 || end <= start {
		t.Fatalf("AGENTS.md 里找不到能力矩阵段")
	}
	matrix := text[start:end]

	// 只校验**具体文件路径**（以 `.go` 结尾的登记项）；包目录（`pkg/xxx`）另判。
	refRe := regexp.MustCompile("`((?:pkg|internal|cmd)/[\\w./-]+\\.go)`")
	seen := map[string]bool{}
	var gone []string
	for _, m := range refRe.FindAllStringSubmatch(matrix, -1) {
		rel := m[1]
		if seen[rel] {
			continue
		}
		seen[rel] = true
		if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); serr != nil {
			gone = append(gone, rel)
		}
	}
	if len(gone) > 0 {
		sort.Strings(gone)
		t.Fatalf("能力矩阵登记了不存在的文件（表已漂移）：\n  %s\n修法：更新或删除这些表项。",
			strings.Join(gone, "\n  "))
	}
}
