// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

// meta_update_mode_test.go 覆盖 meta extra 的**更新模式语义**与写失败后的配额处置
// （`applyMetaUpdateMode` / `removeMetaAfterWriteFailure` 此前 0%，`writeMetaBlob` 60.9%）。
//
// 三条都是「错了不报错」的语义契约：
//   - **merge / replace / delete 三模式**（由 ctx 携带）决定 extra 是「增量」「整表替换」
//     还是「删指定键」；其中 **值为 nil = 删除**（JSON 直觉）。写错会把用户标签整体抹掉
//     或让删除变成「写回 null」。
//   - **写失败后只有在 sidecar 真的被删掉时才释放旧配额**：删除失败仍释放 ⇒ 账本少算
//     （磁盘上还有文件，账本说没有）。
//   - **写入前必须 Validate**：非法 meta 绝不能落盘（保留旧 sidecar）。

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestApplyMetaUpdateMode_Merge：默认 merge —— 新增/同名更新，其它键保留；nil 值 = 删除。
func TestApplyMetaUpdateMode_Merge(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"keep": "v1", "drop": "x"}}
	applyMetaUpdateMode(t.Context(), fm, map[string]any{"keep": "v2", "new": "n", "drop": nil})
	if fm.Extra["keep"] != "v2" {
		t.Fatalf("同名键应更新，got %v", fm.Extra["keep"])
	}
	if fm.Extra["new"] != "n" {
		t.Fatalf("新键应写入，got %v", fm.Extra["new"])
	}
	if _, still := fm.Extra["drop"]; still {
		t.Fatal("值为 nil 的键必须被删除（JSON 直觉）")
	}
}

// TestApplyMetaUpdateMode_Replace：整表替换（未给出的旧键必须消失）。
func TestApplyMetaUpdateMode_Replace(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"old": "x", "old2": "y"}}
	ctx := syncpkg.WithMetaUpdateMode(t.Context(), syncpkg.MetaUpdateReplace)
	applyMetaUpdateMode(ctx, fm, map[string]any{"new": "n"})
	if len(fm.Extra) != 1 || fm.Extra["new"] != "n" {
		t.Fatalf("replace 必须整表替换，got %v", fm.Extra)
	}
}

// TestApplyMetaUpdateMode_Delete：只删给出的键，其余保留。
func TestApplyMetaUpdateMode_Delete(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{Extra: map[string]any{"a": 1, "b": 2}}
	ctx := syncpkg.WithMetaUpdateMode(t.Context(), syncpkg.MetaUpdateDelete)
	applyMetaUpdateMode(ctx, fm, map[string]any{"a": nil})
	if _, gone := fm.Extra["a"]; gone {
		t.Fatal("delete 模式应删除指定键")
	}
	if fm.Extra["b"] != 2 {
		t.Fatalf("delete 模式不得影响其它键，got %v", fm.Extra)
	}
}

// TestApplyMetaUpdateMode_NilExtraInitialized：fm.Extra 为 nil 时也要能写入（不得 panic）。
func TestApplyMetaUpdateMode_NilExtraInitialized(t *testing.T) {
	t.Parallel()
	fm := &meta.FileMeta{}
	applyMetaUpdateMode(t.Context(), fm, map[string]any{"k": "v"})
	if fm.Extra["k"] != "v" {
		t.Fatalf("nil Extra 应被初始化后写入，got %v", fm.Extra)
	}
}

// TestWriteMetaBlob_RejectsInvalidMetaAndKeepsOldSidecar：非法 meta ⇒ 拒绝写入、旧 sidecar 保留。
func TestWriteMetaBlob_RejectsInvalidMetaAndKeepsOldSidecar(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	const mrel = "meta/sidecar.json"
	f.writeFile(mrel, []byte(`{"old":true}`))

	// 非法：Version=0（校验器 fail-closed）。
	bad := &meta.FileMeta{TotalSHA256: "abc", Size: 3, ChunkSize: 3}
	err := f.p.writeMetaBlob(context.Background(), "alice", f.root, mrel, bad)
	if err == nil {
		t.Fatal("非法 meta 必须被拒绝")
	}
	raw, rerr := f.p.ReadMetaRaw(context.Background(), f.root, mrel)
	if rerr != nil {
		t.Fatalf("读旧 sidecar: %v", rerr)
	}
	if string(raw) != `{"old":true}` {
		t.Fatalf("拒绝写入时必须保留旧 sidecar，got %s", raw)
	}
}

// TestRemoveMetaAfterWriteFailure_ReleasesOnlyWhenRemoved：删除成功才释放配额；
// 删除失败（非 NotExist）⇒ 不释放（账本不得少算磁盘上的文件）。
func TestRemoveMetaAfterWriteFailure_ReleasesOnlyWhenRemoved(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	const mrel = "meta/sidecar.json"
	f.writeFile(mrel, []byte(`{"k":1}`))

	// ① 删除成功 ⇒ 释放 prev。
	scope := quota.NewPool(1000).Scope("t", 0)
	scope.Pool().Adjust(0, 100)
	if err := f.p.removeMetaAfterWriteFailure(f.root, scope, mrel, 100); err != nil {
		t.Fatalf("删除成功应返回 nil: %v", err)
	}
	if got := scope.Usage(); got != 0 {
		t.Fatalf("删除成功后应释放旧配额，Usage=%d", got)
	}

	// ② 目标不存在（NotExist）⇒ 视为「本来就没有」⇒ 同样释放（幂等）。
	if err := f.p.removeMetaAfterWriteFailure(f.root, scope, "meta/none.json", 50); err != nil {
		t.Fatalf("NotExist 应视为成功: %v", err)
	}

	// ③ 删除失败（非 NotExist）⇒ 不释放。用「非空目录」冒充不可删除的 sidecar 路径。
	// 用「非空目录」冒充不可删除的 sidecar 路径（os.Remove 对非空目录必然失败）。
	f.writeFile("meta/locked.json/child", []byte("x"))
	scope2 := quota.NewPool(1000).Scope("t", 0)
	scope2.Pool().Adjust(0, 70)
	err := f.p.removeMetaAfterWriteFailure(f.root, scope2, "meta/locked.json", 70)
	if err == nil {
		t.Fatal("删除失败应返回错误")
	}
	if got := scope2.Usage(); got != 70 {
		t.Fatalf("删除失败时不得释放配额（否则账本少算），Usage=%d", got)
	}
}
