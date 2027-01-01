// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// ensure_parent_mkdir_err_test.go 补 `ensureExternalDirParent` 的「建目录失败」分支
// （`MakeDir` 报错时必须返回首个错误，不得被 `EnsureParentDirs` 的 continue 语义吞掉）。
//
// 与 `ops_meta_test.go` 的父路径冲突用例互补：那条走 Stat 冲突分支，本用例走 MakeDir 失败分支。

import (
	"context"
	"errors"
	"testing"
)

// mkdirFailFS 让 MakeDir 恒失败（其余操作走 memFS）。
type mkdirFailFS struct {
	*memFS
	err error
}

func (m *mkdirFailFS) MakeDir(context.Context, string) error { return m.err }

// TestEnsureExternalDirParent_MakeDirErrorPropagates：MakeDir 失败必须上抛（firstErr）。
func TestEnsureExternalDirParent_MakeDirErrorPropagates(t *testing.T) {
	t.Parallel()
	o := Service{}
	mkErr := errors.New("建目录失败")
	f := &mkdirFailFS{memFS: newMemFS(), err: mkErr}
	if err := o.ensureExternalDirParent(t.Context(), f, "alice/user/x/b.txt"); !errors.Is(err, mkErr) {
		t.Fatalf("MakeDir 失败应返回该错误，got %v", err)
	}
	// 目录已存在时不报错（Stat 命中 IsDir 分支）。
	m := newMemFS()
	m.dirs["alice/user/exists"] = true
	if err := o.ensureExternalDirParent(t.Context(), m, "alice/user/exists/b.txt"); err != nil {
		t.Fatalf("父目录已存在应 nil，got %v", err)
	}
}
