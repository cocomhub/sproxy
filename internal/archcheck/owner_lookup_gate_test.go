// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// owner_lookup_gate_test.go 是用户维度卷命名空间的**扫描门禁**（R85）：
// 禁止在服务端装配/业务代码中新增「无 owner 的按名查卷」调用点
// （任意 `*.ByName(...)` / `*.External(...)` 调用；注释行不计）。
//
// 为什么：用户维度命名空间下不同 owner 可拥有同名用户卷，无 owner 的按名查询在重名时
// 必须 fail-closed（返回不存在），新增调用点会静默让对应功能在重名场景不可用或误判。
// 迁移期存量登记为棘轮基线（只减不增）；新代码必须使用 `ByNameFor(owner, name)` /
// `ExternalFor(owner, name)` / `VolumeViewFor(owner, name, use)` / `HasLocalRootFor` / `PoolFor`。

package archcheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ownerLookupBudget 是存量非 owner-scoped 查询点上限（只减不增）。
const ownerLookupBudget = 0

var ownerLookupPattern = regexp.MustCompile(`\.(ByName|External)\(`)

func TestOwnerScopedVolumeLookupRatchet(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	var violations []string
	scanned := 0
	for _, dir := range []string{"pkg/server", "cmd/sproxy"} {
		base := filepath.Join(root, filepath.FromSlash(dir))
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") || d.Name() == "build" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			scanned++
			rel, _ := filepath.Rel(root, path)
			for i, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				if ownerLookupPattern.MatchString(line) {
					violations = append(violations, rel+":"+itoa(i+1))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("扫描 %s: %v", dir, err)
		}
	}
	if scanned < 100 {
		t.Fatalf("扫描面过窄：只扫到 %d 个非测试 .go 文件（下限 100，防门禁空转）", scanned)
	}
	if len(violations) > ownerLookupBudget {
		t.Fatalf("非 owner-scoped 的按名查卷调用点 %d 处超过棘轮上限 %d（用户维度卷命名空间下重名会 fail-closed）：\n%s\n"+
			"请改用 ByNameFor(owner,name) / ExternalFor(owner,name) / VolumeViewFor(owner,name,use) / HasLocalRootFor / PoolFor。",
			len(violations), ownerLookupBudget, strings.Join(violations, "\n"))
	}
	if len(violations) < ownerLookupBudget {
		t.Logf("提示：非 owner-scoped 查询点 %d 处低于棘轮上限 %d，可同步下调 ownerLookupBudget", len(violations), ownerLookupBudget)
	}
}
