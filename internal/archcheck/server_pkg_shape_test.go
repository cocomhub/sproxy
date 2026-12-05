// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// server_pkg_shape_test.go（R79）锁定 `pkg/server` 子包的**命名形态**，防「拆完再改名」。
//
// 背景（2026-12-05 用户明示）：装配根瘦身期间每个域都要起包名，若命名随机，
// 拆完还得反复调整（实测已发生：`clusterapi` 与 `pkg/volume/ext/cluster` 撞名、
// `meshapi` 与 `pkg/tunnel/mesh` 撞名、`issuesapi` 与既有 `pkg/server/issues` 语义重叠）。
//
// 规则（三条，全部可执行）：
//  1. **包名全仓唯一**：Go 在同一文件引用两个同名包必须起别名，是长期摩擦源
//     ⇒ `pkg/server/<x>` 的包名不得与任何其它目录的包名相同。
//  2. **禁止 `api` 后缀**：HTTP 面是域的一部分（先例 `ai`/`share`/`verify`/`cloudtasks`），
//     不是独立层；`issuesapi`/`opsapi` 这类命名会诱使「领域包 + api 包」双份状态。
//  3. **有既有领域包时必须并入**：`pkg/server/<x>` 已存在时，其 HTTP 面放同包，
//     不得新建 `pkg/server/<x>api`。

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pkgNameCollisionBaseline 是**既有**包名冲突的白名单（棘轮：只减不增）。
//
// 这两条早于本规则存在，改名会牵动大量引用且无行为收益 ⇒ 冻结现状；
// **新增** 包必须满足唯一性，不得往本表追加（要追加必须先证明「改名不可行且冲突有害」）。
var pkgNameCollisionBaseline = map[string]string{
	"enclosure": "pkg/server/enclosure 与 pkg/volume/enclosure（既有；同文件同时引用需别名）",
	"s3":        "pkg/server/s3 与 pkg/volume/ext/s3（既有；同文件同时引用需别名）",
}

// TestServerSubpackageShape 校验 pkg/server 子包命名形态（R79）。
func TestServerSubpackageShape(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	serverDir := filepath.Join(root, "pkg", "server")

	// 1) 收集全仓「包名 → 目录」映射（stdlib 之外的仓内包）。
	pkgDirs := map[string][]string{}
	for _, top := range []string{"pkg", "internal", "cmd"} {
		walkErr := filepath.WalkDir(filepath.Join(root, top), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				if d != nil && d.IsDir() && (d.Name() == "testdata" || d.Name() == ".git") {
					return filepath.SkipDir
				}
				return err
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			name, nerr := packageNameOf(path)
			if nerr != nil || name == "" || name == "main" {
				return nil
			}
			dir := filepath.ToSlash(filepath.Dir(path))
			if rel, rerr := filepath.Rel(root, filepath.Dir(path)); rerr == nil {
				dir = filepath.ToSlash(rel)
			}
			if slices.Contains(pkgDirs[name], dir) {
				return nil
			}
			pkgDirs[name] = append(pkgDirs[name], dir)
			return nil
		})
		if walkErr != nil {
			t.Fatalf("walk %s: %v", top, walkErr)
		}
	}
	if len(pkgDirs) < 50 {
		t.Fatalf("扫描面异常：只解析到 %d 个包名（应 >= 50）", len(pkgDirs))
	}

	// 2) 逐个校验 pkg/server 子包。
	entries, err := os.ReadDir(serverDir)
	if err != nil {
		t.Fatalf("读取 pkg/server: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		dir := "pkg/server/" + name
		checked++
		// 规则 2：禁止 api 后缀。
		if strings.HasSuffix(name, "api") {
			t.Errorf("%s：包名不得带 `api` 后缀 —— HTTP 面是域的一部分（先例 ai/share/verify/cloudtasks），不是独立层；有既有领域包时必须并入（R79）", dir)
		}
		// 规则 1：包名全仓唯一（既有冲突走白名单棘轮）。
		if dirs := pkgDirs[name]; len(dirs) > 1 {
			if _, baseline := pkgNameCollisionBaseline[name]; baseline {
				continue
			}
			t.Errorf("包名 %q 被多个目录使用：%v —— 同一文件引用两包须起别名，是长期摩擦源；请用职责后缀区分（如 clustercoord vs cluster、meshview vs mesh）（R79）", name, dirs)
		}
		// 白名单不得指向已不再冲突的包（防陈旧登记）。
		if _, baseline := pkgNameCollisionBaseline[name]; baseline && len(pkgDirs[name]) <= 1 {
			t.Errorf("白名单项 %q 已不再冲突，请从 pkgNameCollisionBaseline 移除（棘轮只减不增）", name)
		}
	}
	if checked < 15 {
		t.Fatalf("校验面异常：只检查了 %d 个 pkg/server 子包（应 >= 15）", checked)
	}
}

// packageNameOf 读取单文件的 package 声明。
func packageNameOf(path string) (string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "package "); ok {
			return strings.TrimSpace(after), nil
		}
	}
	return "", nil
}
