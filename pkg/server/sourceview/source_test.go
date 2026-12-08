// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sourceview

import (
	"context"
	"testing"
)

// TestSource_NilSafe 锁定 nil Source 的 OpenRead 返回错误而非 panic。
func TestSource_NilSafe(t *testing.T) {
	t.Parallel()
	var s *Source
	if _, err := s.OpenRead(context.Background()); err == nil {
		t.Fatal("nil Source 的 OpenRead 必须报错")
	}
}

// TestSource_NoFSIsError 锁定「既无 Local 也无 FS」时**明确报错**（不静默返回空 reader）。
//
// 判据：静默返回空 reader 会让调用方写出 0 字节文件并当作成功 —— 数据损坏且无信号。
func TestSource_NoFSIsError(t *testing.T) {
	t.Parallel()
	s := &Source{Volume: "vol-x", Rel: "user/a.txt"}
	rc, err := s.OpenRead(context.Background())
	if err == nil {
		t.Fatal("缺少 FS 时必须报错")
	}
	if rc != nil {
		t.Fatalf("报错时不得返回 reader, got %v", rc)
	}
}
