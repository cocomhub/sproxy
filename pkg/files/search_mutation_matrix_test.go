// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// search_mutation_matrix_test.go 是「**增删改查后搜索结果依旧准确**」的矩阵用例
// （2026-12 用户要求「确保功能真实可用，增删查改后依旧准确无误」）。
//
// 背景：既有用例只覆盖单点（Upload / Delete / Rename / Rmdir 各一条），而「复制 / 软删 /
// 嵌套改名 / 目录树操作」与搜索的组合**从未验证**。本文件把常见操作串成一条链，每步都断言
// 搜索结果与磁盘真值一致（含**路径**，不只条数）。

import (
	"context"
	"net/http"
	"testing"
)

// TestSearch_ConsistentAcrossMutationChain 链条：上传 → 复制到子目录 → 改名 → 软删 →
// 建目录 → 删目录树；每步断言搜索命中的**路径**与真值一致。
func TestSearch_ConsistentAcrossMutationChain(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	// 预热索引（空库先构建一次，后续依赖增量维护）。
	if rr := env.serve(env.svc.SearchFiles, "alice", "GET", "/api/files/search?q=seed"); rr.Code != http.StatusOK {
		t.Fatalf("预热搜索应 200, got %d", rr.Code)
	}

	searchNames := func(q string) []string {
		t.Helper()
		rr := env.serve(env.svc.SearchFiles, "alice", "GET", "/api/files/search?q="+q)
		if rr.Code != http.StatusOK {
			t.Fatalf("搜索 %q 应 200, got %d: %s", q, rr.Code, rr.Body.String())
		}
		var out []string
		for _, f := range decodeList(t, rr).Files {
			out = append(out, f.Name)
		}
		return out
	}
	assertNames := func(q string, want ...string) {
		t.Helper()
		got := searchNames(q)
		if len(got) != len(want) {
			t.Fatalf("搜索 %q 命中 %v，期望 %v", q, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("搜索 %q 命中 %v，期望 %v", q, got, want)
			}
		}
	}

	// 1) 上传。
	body := []byte("matrix-chain")
	cs := sha256Hex(body)
	env.upload(t, "alice", "matrix.txt", body, cs, 0)
	assertNames("matrix", "matrix.txt")

	// 2) 复制到子目录：目标可搜到（且路径是**新路径**）。
	if _, err := env.svc.CopyFile(context.Background(), CopyFileInput{
		Owner: "alice", From: "matrix.txt", To: "sub/copy.txt",
	}); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	assertNames("copy", "sub/copy.txt")

	// 3) 改名：新路径命中、旧路径不命中。
	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "sub/copy.txt", To: "moved.txt", ExpectedChecksum: cs,
	}); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}
	assertNames("moved", "moved.txt")
	assertNames("copy") // 旧名不应再命中

	// 4) 软删（回收站）：软删后不应命中；源 matrix.txt 仍在。
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "moved.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile(soft): %v", err)
	}
	assertNames("moved")
	assertNames("matrix", "matrix.txt")

	// 5) 建嵌套目录：目录条目可搜到。
	if _, err := env.svc.MakeDir(context.Background(), "alice", "tree/inner", ""); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	assertNames("inner", "tree/inner")

	// 6) 删目录树：子树条目不再命中（removePrefix 语义）。
	if _, err := env.svc.RemoveDir(context.Background(), "alice", "tree", "", true); err != nil {
		t.Fatalf("RemoveDir: %v", err)
	}
	assertNames("inner")
}
