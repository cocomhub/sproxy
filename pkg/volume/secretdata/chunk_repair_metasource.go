// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_metasource.go：按 meta 里记录的 `source_url` **自动解析直链**后修复（2026-12-06）。
//
// 背景：缺块文件的源头信息已经写在 meta（`Meta.SourceURL`，上传/转存时记录）。若能把它解析成
// 直链（分享页 → 直链），修复就**完全不需要人工介入**——这是缺块自动恢复的最后一块拼图。
//
// 信任边界（关键）：`source_url` 由**本卷写入路径**记录（不是用户请求参数），解析又由服务端
// 注册的解析器完成 ⇒ 解析出的直链主机**无需**走 `repair_source_allow_hosts` 白名单；
// 但仍强制 https + 支持 Range + 长度必须与 meta 一致（与远端源修复同一套 fail-closed 校验）。
//
// 解析器经参数注入（`ResolveDirect`）：领域层不依赖 `pkg/downloader`/业务解析器（R6）。

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// ErrMetaSourceMissing 表示 meta 未记录 `source_url`（无自动来源可用）。
var ErrMetaSourceMissing = errors.New("secretdata: meta 未记录 source_url，无法自动解析来源")

// ResolveDirect 把 meta 记录的来源地址解析成**直链**。
//
// size/name 来自 meta，供实现方在「一个分享含多个文件」时精确挑选（必须唯一命中，否则报错）。
type ResolveDirect func(ctx context.Context, sourceURL string, size int64, name string) (string, error)

// RepairChunksFromMetaSource 解析 meta.SourceURL 为直链后修复缺失分块。
//
// 流程：读 meta → resolve(来源, size, name) → 校验直链 https/主机取自该直链 →
// 复用 `RepairChunksFromURL`（区间读 + 长度必须与 meta 一致 + 先备份 + 复核）。
func (s *SecretdataFS) RepairChunksFromMetaSource(ctx context.Context, rel string, backupDir string, dryRun bool,
	resolve ResolveDirect) (RepairReport, error) {
	rep := RepairReport{Rel: rel, DryRun: dryRun}
	if resolve == nil {
		return rep, fmt.Errorf("secretdata: 未注入来源解析器，无法按 meta.source_url 修复")
	}
	m, _, _, _, _, merr := s.repairContext(ctx, rel) // 复用「能不能修」的全部判据
	if merr != nil {
		return rep, merr
	}
	src := metaSourceURL(m)
	if src == "" {
		return rep, ErrMetaSourceMissing
	}
	direct, rerr := resolve(ctx, src, m.Original.Size, m.Original.Name)
	if rerr != nil {
		return rep, fmt.Errorf("secretdata: 解析来源失败（%s）: %w", src, rerr)
	}
	host, herr := hostOfURL(direct)
	if herr != nil {
		return rep, herr
	}
	rep.SourcePath = "meta-source"
	// 直链来自服务端解析（可信）⇒ 白名单只放行这一个主机；**块级续读**时允许换链
	// （真机：单链接约 140 MiB 后被掐断，151 MB 的块必须中途换新链接）。
	return s.repairFromURLWithHostsRefresh(ctx, rel, direct, []string{host}, backupDir, dryRun, rep,
		func(ctx context.Context) (string, error) {
			next, nerr := resolve(ctx, src, m.Original.Size, m.Original.Name)
			if nerr != nil {
				return "", nerr
			}
			// 主机由解析器决定（同一来源 ⇒ 同一提供方），首读时已校验过形态。
			return next, nil
		})
}

// metaSourceURL 取「该文件的来源地址」，按优先级：
//
//  1. `Meta.SourceURL`（顶层字段，写入方显式设置时）；
//  2. `Meta.Extra["source_url"]` —— **实际数据最常见的位置**：应用层把来源写进自定义 meta
//     （真机实测 NHDTB-035：顶层为空，`extra.source_url` 是 keepshare 分享页）；
//  3. `Meta.Extra["share_url"]`（转存场景的来源分享）。
//
// 只读不猜：三个都空 ⇒ 返回空串，由调用方报 `ErrMetaSourceMissing`。
func metaSourceURL(m *shardseal.Meta) string {
	if m == nil {
		return ""
	}
	if v := strings.TrimSpace(m.SourceURL); v != "" {
		return v
	}
	for _, key := range []string{"source_url", "share_url"} {
		if raw, ok := m.Extra[key]; ok {
			if v, isStr := raw.(string); isStr && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// hostOfURL 取 https URL 的主机（非 https/非法 ⇒ 错误）。
func hostOfURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("secretdata: 解析器返回的直链非法: %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("%w: 解析器返回的直链必须是 https（当前 %q）", ErrRepairSourceInvalid, u.Scheme)
	}
	return u.Hostname(), nil
}
