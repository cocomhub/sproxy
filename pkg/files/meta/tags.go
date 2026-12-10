// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meta

import "slices"

// tags.go：用户标签的**单一事实源**（2026-12-10 用户裁定：统一格式避免冗余）。
//
// 存储形态统一为 `FileMeta.Extra["tags"]`（原生 meta 卷 --secretdata/trusted-- 一直是这个形态）。
// `FileMeta.Tags` 是**历史字段**：旧数据可能存在，读路径必须合并（否则旧标签"消失"），
// 写路径不再使用它（两种形态并存是冗余，且会漂移）。
//
// 为什么不能只删 `FileMeta.Tags`：结构字段被既有 sidecar 数据占用，删字段会丢掉旧标签且
// 破坏兼容；保留为只读兼容键 + 统一读写入口是唯一安全路径。
const TagsExtraKey = "tags"

// EffectiveTags 返回文件的**有效标签**：`Tags`（历史）∪ `Extra["tags"]`，去重后排序。
//
// 排序固定（字典序）与既有打标语义一致（自动去重排序）；去重避免历史数据两边都有时重复。
func EffectiveTags(fm *FileMeta) []string {
	if fm == nil {
		return nil
	}
	out := make([]string, 0, len(fm.Tags)+4)
	out = append(out, fm.Tags...)
	out = append(out, extraTagsOf(fm.Extra)...)
	return normalizeTags(out)
}

// SetTags 是标签的**唯一写入口**：写 `Extra["tags"]` 并清空历史字段 `Tags`。
//
// 空标签 ⇒ 删除该键（不保留空数组，避免三态歧义：无标签 vs 空标签）。
func SetTags(fm *FileMeta, tags []string) {
	if fm == nil {
		return
	}
	fm.Tags = nil // 历史字段不再维护（读路径合并，避免两份漂移）
	norm := normalizeTags(tags)
	if len(norm) == 0 {
		if fm.Extra != nil {
			delete(fm.Extra, TagsExtraKey)
		}
		return
	}
	if fm.Extra == nil {
		fm.Extra = make(map[string]any, 1)
	}
	vals := make([]any, len(norm))
	for i, t := range norm {
		vals[i] = t
	}
	fm.Extra[TagsExtraKey] = vals
}

// normalizeTags 去重 + 排序（标签顺序无语义；固定顺序让 meta 字节稳定、便于比对）。
func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// extraTagsOf 从 Extra 读 tags（JSON 反序列化后通常是 []any；容忍 []string / 单字符串）。
func extraTagsOf(extra map[string]any) []string {
	if extra == nil {
		return nil
	}
	switch v := extra[TagsExtraKey].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if v == "" {
			return nil
		}
		return []string{v}
	}
	return nil
}
