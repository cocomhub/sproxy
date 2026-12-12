// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ai_insight_test.go —— **只保留装配层自有**的 `writeAISampleError`（HTTP 状态码映射）。
//
// `NormalizeTags` / `InsightPrompts` 的用例已归位 `pkg/server/ai`（`insight_test.go`），
// 且那两份**更强**（覆盖分隔符族、去重、maxTags 上限、maxTagRunes 上限）；本文件原有两个
// 弱冗余用例已删除（判据 27 + 场景完整性：不在装配根留"影子测试"）。

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
