// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package errtext

import (
	"errors"
	"testing"
)

// TestString 锁定「可空字段」语义：nil ⇒ 空串。
func TestString(t *testing.T) {
	t.Parallel()
	if got := String(nil); got != "" {
		t.Fatalf("String(nil)=%q want 空串", got)
	}
	if got := String(errors.New("boom")); got != "boom" {
		t.Fatalf("String(err)=%q want boom", got)
	}
}

// TestStringOrUnknown 锁定「必须有内容」语义：nil ⇒ "unknown"。
func TestStringOrUnknown(t *testing.T) {
	t.Parallel()
	if got := StringOrUnknown(nil); got != "unknown" {
		t.Fatalf("StringOrUnknown(nil)=%q want unknown", got)
	}
	if got := StringOrUnknown(errors.New("boom")); got != "boom" {
		t.Fatalf("StringOrUnknown(err)=%q want boom", got)
	}
}

// TestString_WrappedError 锁定包装错误保留链式文案（不丢最外层描述）。
func TestString_WrappedError(t *testing.T) {
	t.Parallel()
	err := errors.New("inner")
	wrapped := errors.Join(errors.New("outer"), err)
	if got := String(wrapped); got == "" {
		t.Fatal("包装错误应有文案")
	}
}
