// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestRoutes_Contract 锁定回收站面的**路由契约**（路径 / 方法 / 写面标记）。
//
// 为什么锁：这 4 条路由此前由装配根 `trashRoutes()` 声明（方法表达式），下放后改为
// 本包 `Routes()` —— 一旦路径或 Mutating 标记写错，R38 分类表会与实际挂载漂移，
// 且「写面」判定错误会让只读副本上的写请求被放行。
func TestRoutes_Contract(t *testing.T) {
	t.Parallel()
	want := map[string]bool{ // "METHOD path" → Mutating
		"GET ":          false,
		"POST /restore": true,
		"DELETE ":       true,
		"POST /empty":   true,
	}
	got := map[string]bool{}
	for _, rt := range New(Deps{}).Routes() {
		got[rt.Method+" "+rt.Path] = rt.Mutating
	}
	if len(got) != len(want) {
		t.Fatalf("路由条数 = %d，期望 %d（got=%v）", len(got), len(want), got)
	}
	for k, v := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("缺少路由 %q", k)
			continue
		}
		if g != v {
			t.Errorf("路由 %q Mutating = %v，期望 %v", k, g, v)
		}
	}
}

// TestRoutePrefix 前缀是对外契约（改它等于改 API）。
func TestRoutePrefix(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api/trash" {
		t.Fatalf("RoutePrefix = %q，期望 /api/trash（对外 API 契约）", RoutePrefix)
	}
}

// TestResponse_JSONFieldNames 回包字段名是对外契约：必须与服务端 `UploadResponse` 一致。
func TestResponse_JSONFieldNames(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(response{Success: true, Message: "ok"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(b) != `{"success":true,"message":"ok"}` {
		t.Fatalf("回包 JSON = %s，期望 {\"success\":true,\"message\":\"ok\"}（客户端按此字段名解析）", b)
	}
}

// TestCollectTrash_PartialWhenVolumeUnreadable 逐卷收集必须**隔离失败并报出卷名**。
//
// 缺陷（2026-12-04）：`WalkDir` 错误被 `_ =` 丢弃、`Abs` 失败直接 `continue` ⇒ 响应仍 200
// 且无任何标记 ⇒ 用户以为「回收站里只有这些」（可能误以为已彻底删干净，或找不到要恢复的文件）。
func TestCollectTrash_PartialWhenVolumeUnreadable(t *testing.T) {
	t.Parallel()
	svc := New(Deps{})

	// 正常卷：含一个软删条目。
	good := t.TempDir()
	goodRoot, gerr := storage.OpenRoot(good)
	if gerr != nil {
		t.Fatalf("OpenRoot(正常卷): %v", gerr)
	}
	t.Cleanup(func() { _ = goodRoot.Close() })
	writeTrashFile(t, goodRoot, "user/dir/a.txt")

	// 坏卷：`trash` 位置被替换成**普通文件** ⇒ WalkDir 在根处报错（模拟权限/IO 失败）。
	bad := t.TempDir()
	if werr := os.WriteFile(filepath.Join(bad, "trash"), []byte("not-a-dir"), 0o644); werr != nil {
		t.Fatalf("写入坏卷 trash: %v", werr)
	}
	badRoot, berr := storage.OpenRoot(bad)
	if berr != nil {
		t.Fatalf("OpenRoot(坏卷): %v", berr)
	}
	t.Cleanup(func() { _ = badRoot.Close() })

	var out []Entry
	roots := []files.TrashVolumeRoot{{Volume: "good", Root: goodRoot}, {Volume: "bad", Root: badRoot}}
	// 注入「坏卷遍历失败」的 walk（真实文件系统上难以确定性制造权限/IO 错误）。
	// **必须按**路径前缀**匹配（不能用 `Base(bad)` 做子串匹配）：`t.TempDir()` 的目录名是
	// `…<随机数字>/<序号>`，而这里的序号只有 `001`/`002` 三位 ⇒ 随机数字里**可能包含 "002"**，
	// 于是正常卷也会被判成坏卷、条目被清空 ⇒ 该测试在 CI 并行负载下偶发红（2026-12-08 实测）。
	walk := func(abs string, fn fs.WalkDirFunc) error {
		if abs == bad || strings.HasPrefix(abs, bad+string(os.PathSeparator)) {
			return os.ErrPermission
		}
		return filepath.WalkDir(abs, fn)
	}
	failed := collectTrashWith(roots, &out, walk, svc.walkEntries)

	if len(out) != 1 || out[0].Volume != "good" {
		t.Fatalf("正常卷的条目必须保留, got %+v", out)
	}
	if len(failed) != 1 || failed[0] != "bad" {
		t.Fatalf("坏卷必须被报出, got %v", failed)
	}

	// 全正常的路径不得报失败（零回归）。
	var out2 []Entry
	if f2 := collectTrashWith([]files.TrashVolumeRoot{{Volume: "good", Root: goodRoot}}, &out2, walk, svc.walkEntries); len(f2) != 0 {
		t.Fatalf("正常路径不得报失败, got %v", f2)
	}
}

// writeTrashFile 在卷根的 trash 桶写一个「软删」条目（名 = 原名 + __deleted__ 后缀）。
func writeTrashFile(t *testing.T, root *storage.Root, origRel string) {
	t.Helper()
	rel := "trash/" + origRel + files.TrashDeletedSuffix()
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("OpenFile(%s): %v", rel, err)
	}
	if _, werr := f.Write([]byte("x")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
}
