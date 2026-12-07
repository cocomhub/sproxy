// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// status_test.go 钉住域错误 → 状态码的判据（2026-12-05 收敛为唯一实现）：
// 命中哨兵 ⇒ 404、其余 ⇒ 400、**按 sentinel 而非文案**。

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

var (
	errNotFoundSentinel = errors.New("not found")
	errOtherSentinel    = errors.New("other")
)

func TestStatusForError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"命中哨兵", errNotFoundSentinel, http.StatusNotFound},
		{"包装后的哨兵（%w）", fmt.Errorf("get task: %w", errNotFoundSentinel), http.StatusNotFound},
		{"多哨兵之一", errOtherSentinel, http.StatusNotFound},
		{"非哨兵错误", errors.New("not resumable"), http.StatusBadRequest},
		{"文案含 not found 但非哨兵", errors.New("not found"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := StatusForError(tc.err, errNotFoundSentinel, errOtherSentinel); got != tc.want {
				t.Fatalf("StatusForError(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

// TestStatusForError_NoSentinels 锁「无哨兵 ⇒ 恒 400」：避免调用方误以为能得 404。
func TestStatusForError_NoSentinels(t *testing.T) {
	t.Parallel()
	if got := StatusForError(errNotFoundSentinel); got != http.StatusBadRequest {
		t.Fatalf("无哨兵时必须 400, got %d", got)
	}
	// nil 哨兵必须被忽略（防「传了 nil 就恒 404」这种静默退化）。
	if got := StatusForError(errNotFoundSentinel, nil); got != http.StatusBadRequest {
		t.Fatalf("nil 哨兵必须忽略, got %d", got)
	}
}
