// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends

// internal_paths_test.go 覆盖包内未导出面：nil 安全访问器、`presignStatusWriter` 记账、
// `presignRegisterError` 错误映射、`cacheInvalidatePresignTarget` 注入回调。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
)

// TestService_NilDepsAccessors：未注入任何 Deps 时访问器全部 nil 安全（判据 16）。
func TestService_NilDepsAccessors(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.owner(nil) != "" { //nolint:staticcheck // 明确验证 nil 请求安全
		t.Fatal("nil 请求 owner 应为空串")
	}
	if s.fileService() != nil {
		t.Fatal("未注入 FileService 应返回 nil")
	}
	if err := s.enclosureSealedAt("alice", "v", "x"); err != nil {
		t.Fatalf("未注入 EnclosureSealedAt 应返回 nil，got %v", err)
	}
	// nil 回调不得 panic。
	s.cacheInvalidatePresignTarget("v", "alice", "path")
	s.audit(context.Background(), "a", "b", "c", "d", "e")
	// nil 接收者访问器也要安全。
	var nilSvc *Service
	if nilSvc.owner(nil) != "" { //nolint:staticcheck // 明确验证 nil 请求安全
		t.Fatal("nil 服务 owner 应为空串")
	}
}

// TestService_CacheInvalidatePresignTarget：注入回调后按参数透传（卷名/owner/路径）。
func TestService_CacheInvalidatePresignTarget(t *testing.T) {
	t.Parallel()
	type call struct{ name, owner, path string }
	var calls []call
	s := New(Deps{CacheInvalidatePresignTarget: func(name, owner, path string) {
		calls = append(calls, call{name, owner, path})
	}})
	s.cacheInvalidatePresignTarget("vol", "alice", "alice/user/a.txt")
	if len(calls) != 1 || calls[0] != (call{"vol", "alice", "alice/user/a.txt"}) {
		t.Fatalf("回调参数不符: %+v", calls)
	}
}

// TestPresignStatusWriter_RecordsFirstStatus：WriteHeader 只记首个状态码；仅 Write 时按 200 记账。
func TestPresignStatusWriter_RecordsFirstStatus(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	w := &presignStatusWriter{ResponseWriter: rec}
	w.WriteHeader(http.StatusForbidden)
	w.WriteHeader(http.StatusInternalServerError) // 后续忽略
	if w.status != http.StatusForbidden {
		t.Fatalf("status 应记首个状态码 403，got %d", w.status)
	}

	rec2 := httptest.NewRecorder()
	w2 := &presignStatusWriter{ResponseWriter: rec2}
	if _, err := w2.Write([]byte("ok")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if w2.status != http.StatusOK {
		t.Fatalf("未显式 WriteHeader 时 Write 应记 200，got %d", w2.status)
	}
}

// TestPresignRegisterError_Mapping：域 HTTPError 透传状态码/文案；其余 500 带前缀。
func TestPresignRegisterError_Mapping(t *testing.T) {
	t.Parallel()
	s := New(Deps{})

	rec := httptest.NewRecorder()
	s.presignRegisterError(rec, &files.HTTPError{Status: http.StatusConflict, Message: "对象大小不符"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "对象大小不符") {
		t.Fatalf("HTTPError 应透传 409 + 文案，got %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.presignRegisterError(rec, errors.New("校验和落盘失败"))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "直传登记失败: 校验和落盘失败") {
		t.Fatalf("普通错误应 500 + 前缀，got %d %s", rec.Code, rec.Body.String())
	}
}
