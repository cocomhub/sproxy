// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meta

import (
	"strings"
	"testing"
)

// TestValidateExtra_TagsFollowTagRules 锁定 extra.tags 与 /api/tags 同一规则：
// 1-32 字符（Unicode 字母计数）、每文件 ≤20 个、仅允许字母/数字/下划线/中划线/Unicode 字母。
func TestValidateExtra_TagsFollowTagRules(t *testing.T) {
	t.Parallel()
	tooMany := make([]any, 0, 21)
	for range 21 {
		tooMany = append(tooMany, "t")
	}
	cases := []struct {
		name string
		val  any
		ok   bool
	}{
		{"valid_ascii", []any{"a", "hd-1", "x_y"}, true},
		{"valid_unicode_32", []any{strings.Repeat("中", 32)}, true},
		{"empty_array", []any{}, true},
		{"space_in_tag", []any{"bad tag"}, false},
		{"comma_in_tag", []any{"a,b"}, false},
		{"empty_element", []any{""}, false},
		{"too_long_33", []any{strings.Repeat("a", 33)}, false},
		{"too_many_21", tooMany, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateExtra(map[string]any{"tags": tc.val})
			if tc.ok && err != nil {
				t.Fatalf("tags=%v 应通过，得到 %v", tc.val, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("tags=%v 应拒绝，旧/弱校验放行", tc.val)
			}
		})
	}
}
