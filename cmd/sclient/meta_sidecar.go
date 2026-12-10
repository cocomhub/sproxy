// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// meta_sidecar.go：本地 **meta 侧车文件**（`<file>.spxmeta.json`）的读写。
//
// 用途（2026-12-10 分析结论）：让 meta 与本地文件**天然绑定**——移动/复制目录时 meta 跟随，
// 批量上传无需维护中心清单（`--meta-manifest` 仍是「显式批量」的权威来源）。
//
// 硬约定：
//  1. 命名固定 `<file>.spxmeta.json`（与文件同级），`-r` 上传**默认跳过**这些文件
//     （否则 meta 会被当成内容上传，污染卷）；
//  2. 字段语义**复用服务端**（`extra` + `tags`），不另造一套；`source_sha256`/`source_size`
//     用于判断「这份 meta 属于这份内容」（服务端 meta 可能已被他人修改）；
//  3. 写盘原子（tmp → rename），避免中断留下半个 JSON。
const metaSidecarSuffix = ".spxmeta.json"

// sidecarMeta 是侧车文件的磁盘格式（只承载用户可写字段；服务端结构字段如 chunks 不落本地）。
//
// 格式统一（2026-12-10 用户裁定「避免冗余」）：**标签只存 `extra.tags`**，不再有顶层 `tags`。
// 旧版侧车（顶层 tags）读取时合并进 extra（迁移且幂等），写盘始终是新格式。
type sidecarMeta struct {
	Extra map[string]any `json:"extra,omitempty"`
	// LegacyTags 只用于**读取旧侧车**（`{"tags":[...]}`）；从不写出。
	LegacyTags []string `json:"tags,omitempty"`
	// SourceSHA256 / SourceSize 记录写这份 meta 时的内容摘要（不一致 ⇒ meta 可能过期）。
	SourceSHA256 string `json:"source_sha256,omitempty"`
	SourceSize   int64  `json:"source_size,omitempty"`
}

// normalize 把旧格式的顶层 tags 合并进 extra.tags（统一形态），并清空 LegacyTags。
func (m *sidecarMeta) normalize() {
	if len(m.LegacyTags) == 0 {
		return
	}
	if m.Extra == nil {
		m.Extra = map[string]any{}
	}
	vals := make([]any, 0, len(m.LegacyTags)+4)
	seen := map[string]struct{}{}
	add := func(t string) {
		if t == "" {
			return
		}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		vals = append(vals, t)
	}
	if cur, ok := m.Extra["tags"].([]any); ok {
		for _, x := range cur {
			if s, ok := x.(string); ok {
				add(s)
			}
		}
	}
	for _, t := range m.LegacyTags {
		add(t)
	}
	m.Extra["tags"] = vals
	m.LegacyTags = nil
}

// sidecarTags 返回侧车标签（统一从 extra.tags 取）。
func (m *sidecarMeta) sidecarTags() []string {
	if m == nil || m.Extra == nil {
		return nil
	}
	switch tv := m.Extra["tags"].(type) {
	case []any:
		out := make([]string, 0, len(tv))
		for _, x := range tv {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return tv
	}
	return nil
}

// isMetaSidecarPath 判断路径是否为 meta 侧车文件（上传时必须排除）。
func isMetaSidecarPath(p string) bool {
	return len(p) > len(metaSidecarSuffix) && p[len(p)-len(metaSidecarSuffix):] == metaSidecarSuffix
}

// sidecarPathFor 返回某个本地文件对应的侧车路径。
func sidecarPathFor(local string) string { return local + metaSidecarSuffix }

// loadSidecarMeta 读取侧车（不存在 ⇒ nil, nil；存在但非法 ⇒ 报错，绝不静默忽略用户数据）。
func loadSidecarMeta(local string) (*sidecarMeta, error) {
	p := sidecarPathFor(local)
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读 meta 侧车 %s: %w", p, err)
	}
	var m sidecarMeta
	if jerr := json.Unmarshal(b, &m); jerr != nil {
		return nil, fmt.Errorf("meta 侧车 %s JSON 无效: %w", p, jerr)
	}
	m.normalize() // 旧顶层 tags ⇒ extra.tags（统一形态）
	if len(m.Extra) == 0 {
		return nil, fmt.Errorf("meta 侧车 %s 既无 extra 也无 tags（空侧车请删除）", p)
	}
	return &m, nil
}

// writeSidecarMeta 原子写侧车（tmp → rename；中断不会留下半个 JSON）。
func writeSidecarMeta(local string, m sidecarMeta) error {
	p := sidecarPathFor(local)
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 meta 侧车: %w", err)
	}
	tmp := p + ".tmp"
	if werr := os.WriteFile(tmp, append(b, '\n'), 0o644); werr != nil {
		return fmt.Errorf("写 meta 侧车 %s: %w", tmp, werr)
	}
	if rerr := os.Rename(tmp, p); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("提交 meta 侧车 %s: %w", p, rerr)
	}
	return nil
}
