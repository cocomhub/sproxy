// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meta

import (
	"reflect"
	"testing"
)

// TestEffectiveTags_MergesBothForms 锁定标签的**单一事实源**语义：
// 历史 `FileMeta.Tags` 与统一形态 `Extra["tags"]` 都必须被读到（否则旧数据标签"消失"），
// 合并后去重排序（顺序稳定）。
func TestEffectiveTags_MergesBothForms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fm   *FileMeta
		want []string
	}{
		{"nil", nil, nil},
		{"都为空", &FileMeta{}, nil},
		{"仅历史字段", &FileMeta{Tags: []string{"b", "a"}}, []string{"a", "b"}},
		{"仅统一形态 []any", &FileMeta{Extra: map[string]any{"tags": []any{"z", "y"}}}, []string{"y", "z"}},
		{"仅统一形态 []string", &FileMeta{Extra: map[string]any{"tags": []string{"m"}}}, []string{"m"}},
		{"单字符串容忍", &FileMeta{Extra: map[string]any{"tags": "solo"}}, []string{"solo"}},
		{"两形态去重合并", &FileMeta{Tags: []string{"a", "b"}, Extra: map[string]any{"tags": []any{"b", "c"}}}, []string{"a", "b", "c"}},
		{"非法类型忽略", &FileMeta{Extra: map[string]any{"tags": 123}}, nil},
	}
	for _, c := range cases {
		if got := EffectiveTags(c.fm); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s：got %v, want %v", c.name, got, c.want)
		}
	}
}

// TestSetTags_WritesExtraOnly 锁定写路径：只写 `Extra["tags"]`，并清空历史字段（消除冗余）；
// 空标签 ⇒ 删除该键（不留空数组的第三态）。
func TestSetTags_WritesExtraOnly(t *testing.T) {
	t.Parallel()
	fm := &FileMeta{Tags: []string{"legacy"}, Extra: map[string]any{"code": "X", "tags": []any{"old"}}}
	SetTags(fm, []string{"b", "a", "a"})
	if fm.Tags != nil {
		t.Fatalf("历史字段必须清空：%v", fm.Tags)
	}
	if got := EffectiveTags(fm); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("写后有效标签错：%v", got)
	}
	if fm.Extra["code"] != "X" {
		t.Fatalf("其它 extra 键被破坏：%v", fm.Extra)
	}
	// 空标签 ⇒ 键被删除（无标签 = 无该键）。
	SetTags(fm, nil)
	if _, ok := fm.Extra["tags"]; ok {
		t.Fatalf("空标签应删除键：%v", fm.Extra)
	}
	if len(EffectiveTags(fm)) != 0 {
		t.Fatalf("空标签后不应有有效标签")
	}
}

// TestValidateExtra_AcceptsTags 锁定 tags 已登记白名单（否则统一写入会被 fail-closed 拒绝）。
func TestValidateExtra_AcceptsTags(t *testing.T) {
	t.Parallel()
	if err := ValidateExtra(map[string]any{"tags": []any{"a", "b"}}); err != nil {
		t.Fatalf("tags 应通过校验：%v", err)
	}
	// 元素超长（>32）必须拒绝（与打标接口规则一致）。
	if err := ValidateExtra(map[string]any{"tags": []any{"0123456789012345678901234567890123"}}); err == nil {
		t.Fatal("超长标签应被拒绝")
	}
}
