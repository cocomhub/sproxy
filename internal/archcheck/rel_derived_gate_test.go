// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// rel_derived_gate_test.go 是门禁 **R65**：「按 rel 派生的存储路径」必须登记迁移方式。
//
// 背景（2026-12 一致性核对）：`pkg/files` 里有一批**不在 `user/` 桶内**、按 user rel 派生
// 存储位置的衍生数据（meta sidecar / 用户标签 / 版本目录）。rename 时必须显式迁移，否则
// 改名即丢数据——实测两例：
//   - 版本目录未迁移 ⇒ 改名后历史版本查不到（#1485）；
//   - 标签 `meta/tags/<sha256(rel)>.json` 未迁移 ⇒ 改名后标签丢失（#1489）。
//
// 靠人记必然漏（同 R11 墓碑 / R38 路由分类的腐化模式），因此把它变成机器约束：
//  1. 扫描 `pkg/files/**` 中「参数含 rel、返回 string、名字以 Rel/Path 结尾」的函数，
//     凡未在 `rel_derived_stores.tsv` 登记即红（**新增衍生数据必须显式决策**）；
//  2. 已登记项的「迁移函数」必须真实存在于非测试源码（防「登记了但没实现」）；
//  3. 登记项对应的候选必须仍存在（防陈旧登记静默放宽）；
//  4. 扫描面下限护栏（解析器退化时不得静默通过）。
//
// 变异：在 `pkg/files` 新增一个未登记的 `func fooStoreRel(rel string) string` ⇒ 门禁红。

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// relDerivedFnRe 匹配候选函数声明：`func [recv] Name(rel ...) string...`，名字以 Rel/Path 结尾。
var relDerivedFnRe = regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+(?:Rel|Path))\(([^)]*)\)[^{]*\bstring\b`)

// relDerivedMinCandidates 是扫描面下限（当前 5 个；低于此值说明解析器或目录结构变了）。
const relDerivedMinCandidates = 4

type relDerivedEntry struct {
	file    string
	fn      string
	migrate string
	delete  string
	copy    string
	note    string
}

// 生命周期语义枚举（第 4/5 列）。新增枚举值必须同时改本门禁与 tsv 头注释。
var relDerivedDeleteKinds = map[string]bool{
	"purge-on-hard-delete": true, // 硬删清理、软删保留
	"retained-for-restore": true, // 保留供恢复（由 retention 等机制收敛）
	"NA":                   true, // 非衍生数据
}

var relDerivedCopyKinds = map[string]bool{
	"not-copied": true,
	"copied":     true,
	"NA":         true,
}

func readRelDerivedTable(t *testing.T) (registered map[string]relDerivedEntry, manual []relDerivedEntry) {
	t.Helper()
	f, err := os.Open("rel_derived_stores.tsv")
	if err != nil {
		t.Fatalf("读取 rel_derived_stores.tsv: %v", err)
	}
	defer func() { _ = f.Close() }()
	registered = map[string]relDerivedEntry{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 6 {
			t.Fatalf("rel_derived_stores.tsv 行格式非法（需 6 列 <文件>\\t<函数>\\t<rename>\\t<delete>\\t<copy>\\t<备注>）: %q", line)
		}
		e := relDerivedEntry{
			file:    strings.TrimSpace(parts[0]),
			fn:      strings.TrimSpace(parts[1]),
			migrate: strings.TrimSpace(parts[2]),
			delete:  strings.TrimSpace(parts[3]),
			copy:    strings.TrimSpace(parts[4]),
			note:    strings.TrimSpace(parts[5]),
		}
		if e.migrate == "NOT_DERIVED" && e.note == "" {
			t.Fatalf("NOT_DERIVED 项必须写备注（说明为何不是存储位置派生）: %q", line)
		}
		if !relDerivedDeleteKinds[e.delete] {
			t.Fatalf("第 4 列（delete 语义）非法 %q，允许: purge-on-hard-delete / retained-for-restore / NA", e.delete)
		}
		if !relDerivedCopyKinds[e.copy] {
			t.Fatalf("第 5 列（copy 语义）非法 %q，允许: not-copied / copied / NA", e.copy)
		}
		// 衍生数据（非 NOT_DERIVED）必须显式声明 delete/copy 语义，不得用 NA 蒙混。
		if e.migrate != "NOT_DERIVED" && (e.delete == "NA" || e.copy == "NA") {
			t.Fatalf("衍生数据必须显式声明 delete/copy 语义（不能用 NA）: %q", line)
		}
		key := e.file + "\t" + e.fn
		if _, dup := registered[key]; dup {
			t.Fatalf("rel_derived_stores.tsv 重复登记: %q", line)
		}
		registered[key] = e
		// versionDirLocations 这类返回值非 string 的人工登记项不参与候选比对。
		if e.migrate != "NOT_DERIVED" && (strings.Contains(e.fn, "versionDir") || !strings.HasSuffix(e.fn, "Path") && !strings.HasSuffix(e.fn, "Rel")) {
			manual = append(manual, e)
		}
	}
	if len(registered) == 0 {
		t.Fatal("rel_derived_stores.tsv 为空（门禁失效）")
	}
	return registered, manual
}

// scanRelDerivedCandidates 扫描 pkg/files（含子包）的候选函数，返回 "文件\t函数" 集合。
func scanRelDerivedCandidates(t *testing.T) map[string]bool {
	t.Helper()
	root := moduleRoot(t)
	dir := filepath.Join(root, "pkg", "files")
	out := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		for _, m := range relDerivedFnRe.FindAllStringSubmatch(string(data), -1) {
			if !strings.Contains(strings.ToLower(m[2]), "rel") {
				continue // 只看参数含 rel 的
			}
			out[rel+"\t"+m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历 pkg/files: %v", err)
	}
	return out
}

// TestR65_RelDerivedStoresRegistered 断言「按 rel 派生的存储路径」全部登记且迁移函数真实存在。
func TestR65_RelDerivedStoresRegistered(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	registered, manual := readRelDerivedTable(t)
	candidates := scanRelDerivedCandidates(t)

	if len(candidates) < relDerivedMinCandidates {
		t.Fatalf("R65：扫描到的候选过少（%d < %d）——解析器或目录结构变了，门禁可能假绿",
			len(candidates), relDerivedMinCandidates)
	}

	// 1) 候选必须登记。
	var missing []string
	for key := range candidates {
		if _, ok := registered[key]; !ok {
			missing = append(missing, strings.ReplaceAll(key, "\t", " · "))
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("R65：以下「按 rel 派生存储路径」的函数未在 rel_derived_stores.tsv 登记（deny-by-default）：\n  %s\n"+
			"新增衍生数据必须：① 在 rename 收尾调用迁移函数；② 在 tsv 登记。确非存储位置派生则登记 NOT_DERIVED 并写理由。",
			strings.Join(missing, "\n  "))
	}

	// 2) 非 NOT_DERIVED 项：迁移函数必须真实存在于非测试源码。
	src := readAllNonTestGo(t, root, "pkg", "files")
	var badMigrate []string
	for _, e := range registered {
		if e.migrate == "NOT_DERIVED" {
			continue
		}
		if !strings.Contains(src, "func (s *Service) "+e.migrate+"(") {
			badMigrate = append(badMigrate, e.fn+" → "+e.migrate)
		}
	}
	if len(badMigrate) > 0 {
		sort.Strings(badMigrate)
		t.Fatalf("R65：登记的迁移函数在 pkg/files 非测试源码中不存在（登记了但没实现）：\n  %s",
			strings.Join(badMigrate, "\n  "))
	}

	// 3) 陈旧登记：登记的字符串候选必须仍存在（人工登记项跳过，因为不进候选集）。
	manualKeys := map[string]bool{}
	for _, e := range manual {
		manualKeys[e.file+"\t"+e.fn] = true
	}
	var stale []string
	for key, e := range registered {
		if e.migrate == "NOT_DERIVED" || manualKeys[key] {
			if _, ok := candidates[key]; !ok && e.migrate == "NOT_DERIVED" {
				stale = append(stale, e.file+" · "+e.fn)
			}
			continue
		}
		if _, ok := candidates[key]; !ok {
			stale = append(stale, e.file+" · "+e.fn)
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		t.Fatalf("R65：rel_derived_stores.tsv 中以下登记已无对应函数（函数已删/改名，需同步删表）：\n  %s",
			strings.Join(stale, "\n  "))
	}
}

// readAllNonTestGo 拼接 root 下指定子目录（可多级）全部非测试 .go 文件内容。
func readAllNonTestGo(t *testing.T, root string, elems ...string) string {
	t.Helper()
	dir := filepath.Join(append([]string{root}, elems...)...)
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		b.Write(data)
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	return b.String()
}
