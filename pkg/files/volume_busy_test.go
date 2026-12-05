// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// volume_busy_test.go 钉住「卷暂时不可写 ⇒ 503 + Retry-After」（2026-12-05 真机）：
// 索引重建期间 mkdir 曾回 `500 {"message":"创建目录失败: … 卷索引重建中 …"}` ——
// 这是**可重试**状态，500 会被监控当故障、也会让客户端放弃重试。

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestAsVolumeBusyHTTPError 危机制映射：busy ⇒ 503 + RetryAfter；其余原样。
func TestAsVolumeBusyHTTPError(t *testing.T) {
	t.Parallel()
	busy := fmt.Errorf("mkdir: %w", fmt.Errorf("secretdata: 卷索引重建中: %w", syncpkg.ErrVolumeBusy))
	got, ok := asVolumeBusyHTTPError(busy).(*HTTPError)
	if !ok || got.Status != http.StatusServiceUnavailable || got.RetryAfter <= 0 {
		t.Fatalf("busy 应映射 503 + RetryAfter，实际 %#v", asVolumeBusyHTTPError(busy))
	}
	other := errors.New("disk on fire")
	if asVolumeBusyHTTPError(other) != other {
		t.Fatal("非 busy 错误必须原样返回（不得被吞）")
	}
	if asVolumeBusyHTTPError(nil) != nil {
		t.Fatal("nil 必须保持 nil")
	}
	// 已有 HTTPError 不被改写（它自带更具体的状态码）。
	he := &HTTPError{Status: http.StatusConflict, Message: "conflict"}
	if asVolumeBusyHTTPError(he) != he {
		t.Fatal("既有 HTTPError 不应被 busy 覆盖")
	}
}

// TestWriteHTTPErrorSetsRetryAfter 503 时写 `Retry-After` 头；其它状态不写。
func TestWriteHTTPErrorSetsRetryAfter(t *testing.T) {
	t.Parallel()
	s := &Service{}
	rec := httptest.NewRecorder()
	s.writeHTTPError(rec, &HTTPError{Status: http.StatusServiceUnavailable, Message: "busy", RetryAfter: 30})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态应为 503，实际 %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After 应为 30，实际 %q", got)
	}

	rec2 := httptest.NewRecorder()
	s.writeHTTPError(rec2, &HTTPError{Status: http.StatusConflict, Message: "conflict"})
	if rec2.Header().Get("Retry-After") != "" {
		t.Fatal("非 503 不应带 Retry-After")
	}
}
