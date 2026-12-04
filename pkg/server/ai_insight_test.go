// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAIInsight_TagNormalization(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_ = newInsightCache(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// 乱格式 → ≤10 标签、每 ≤20 字符（变异：原样返回 → 红）
	raw := "标签1, 非常长的标签超过二十个字符的标签名称,  标签3\n标签4,标签5，标签6"
	got := normalizeTags(raw)
	if len(got) > 10 {
		t.Fatalf("标签超 10 个: %d", len(got))
	}
	for _, g := range got {
		if len([]rune(g)) > 20 {
			t.Fatalf("标签超 20 字: %q", g)
		}
	}
	if len(got) == 0 {
		t.Fatal("不应为空")
	}
}

func TestAIInsight_PromptStructure(t *testing.T) {
	t.Parallel()
	sys, user := insightPrompts("file.txt", "sample content")
	if !strings.Contains(user, "file.txt") {
		t.Fatalf("user 应含文件名: %q", user)
	}
	if !strings.Contains(user, "sample content") {
		t.Fatalf("user 应含抽样文本: %q", user)
	}
	if !strings.Contains(sys, "摘要") && !strings.Contains(sys, "标签") {
		t.Fatalf("system 应含角色约束: %q", sys)
	}
}

// TestWriteAISampleError_MapsByCauseNotByFileNotFound 钉住「抽样读失败的状态码按**原因**映射」。
//
// 背景（2026-12-04 审计）：两个 AI handler 此前写
//
//	if err == ErrNotTextFile { 400 } else { 404 "文件不存在" }
//
// ⇒ ① 哨兵用 `==`（任何 `%w` 包装后静默失效）；② 权限/IO/后端不可达**全被说成「文件不存在」**，
// 用户会去刷新列表找文件，而真实原因是读不了。
func TestWriteAISampleError_MapsByCauseNotByFileNotFound(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"非文本（裸哨兵）", ErrNotTextFile, http.StatusBadRequest},
		{"非文本（被包装）", fmt.Errorf("抽样: %w", ErrNotTextFile), http.StatusBadRequest},
		{"不存在", fmt.Errorf("读: %w", fs.ErrNotExist), http.StatusNotFound},
		{"权限（不得说成不存在）", fmt.Errorf("读: %w", fs.ErrPermission), http.StatusInternalServerError},
		{"普通 IO 失败", errors.New("磁盘错误"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeAISampleError(rec, c.err)
		if rec.Code != c.want {
			t.Fatalf("%s: status = %d，want %d（body=%s）", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}
