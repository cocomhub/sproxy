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
	"io"
	"log/slog"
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

// AccountLink 是「**账号区**直链」的解析结果（2026-12-07）。
//
// 为什么需要：pikpak 对**未转存的匿名分享**只开放部分数据（实测 56.9%，越界 416）⇒ 匿名直链
// 无法覆盖整块；账号区（把分享转存到自己网盘后取直链）没有该限制。pikget 正是走这条路。
type AccountLink struct {
	// URL 是账号区下载直链。
	URL string
	// Cleanup 在修复结束后调用（删除本次转存副本；**自己网盘已有的源文件不得删** ⇒ 由实现方决定，
	// 返回 nil 表示无需清理）。失败只记日志，不影响修复结论。
	Cleanup func() error
}

// ResolveAccountLink 由装配层注入：把 `meta.source_url`（分享地址）转成**账号区**直链。
// 返回 AccountLink 或错误；未注入 ⇒ 只能走匿名直链（受 56.9% 限制）。
type ResolveAccountLink func(ctx context.Context, sourceURL, name string, size int64) (AccountLink, error)

// RepairChunksFromMetaSource 解析 meta.SourceURL 为直链后修复缺失分块。
//
// 流程：读 meta → resolve(来源, size, name) → 校验直链 https/主机取自该直链 →
// 复用 `RepairChunksFromURL`（区间读 + 长度必须与 meta 一致 + 先备份 + 复核）。
func (s *SecretdataFS) RepairChunksFromMetaSource(ctx context.Context, rel string, backupDir string, dryRun bool,
	resolve ResolveDirect) (RepairReport, error) {
	return s.RepairChunksFromMetaSourceWith(ctx, rel, backupDir, dryRun, resolve, nil)
}

// RepairChunksFromMetaSourceWith 同 RepairChunksFromMetaSource，但可**回落到账号区直链**。
//
// 优先级（2026-12-07 用户口径「不冗余下载」）：
//  1. **匿名直链**先试（零转存、零额外占用）；多数缺失块落在这条直链可读区间内；
//  2. 仅当直链**不可用**（越界 416 / 中途 EOF / 状态异常 ⇒ `ErrRemoteSourceUnusable`）时，
//     才走账号区（转存后直链，覆盖整块）；dry-run 永不转存。
//
// 反例（本函数曾经的行为）：只要注入账号区就一律转存 1.6 GB 副本去读 150 MB 的一块。
func (s *SecretdataFS) RepairChunksFromMetaSourceWith(ctx context.Context, rel string, backupDir string,
	dryRun bool, resolve ResolveDirect, account ResolveAccountLink) (RepairReport, error) {
	rep := RepairReport{Rel: rel, DryRun: dryRun}
	if resolve == nil {
		return rep, fmt.Errorf("secretdata: 未注入来源解析器，无法按 meta.source_url 修复")
	}
	m, _, _, _, _, merr := s.repairContext(ctx, rel) // 复用「能不能修」的全部判据
	if merr != nil {
		return rep, merr
	}
	// 档位判据必须在**解析/读源之前**（v1 档无解 ⇒ 不浪费一次转存与 151 MB 读取）。
	if aerr := assertRepairAlgoSupported(m); aerr != nil {
		return rep, aerr
	}
	src := metaSourceURL(m)
	if src == "" {
		return rep, ErrMetaSourceMissing
	}
	drep, derr := s.repairFromDirectSource(ctx, rel, src, backupDir, dryRun, resolve, m, rep)
	if derr == nil || dryRun || account == nil || !sourceUnusable(derr) {
		return drep, derr
	}
	slog.Info("匿名直链不可用（截断/状态异常）⇒ 改用账号区直链（转存一次）",
		"rel", rel, "error", derr.Error())
	return s.repairFromAccountLink(ctx, rel, src, backupDir, rep, account, m)
}

// sourceUnusable 判定「该源根本取不到所需区间」⇒ 值得换账号区再试一次。
//
// 只认**链接级**问题（截断/提前 EOF/非 206 状态）；参数错误、摘要不符等数据问题不回落
// （换个通道也还是同样的数据，只会白转存一次）。
func sourceUnusable(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, ErrRemoteSourceUnusable)
}

// repairFromDirectSource 用**匿名直链**修复（零转存：解析直链 → 区间读 → 后备换链）。
func (s *SecretdataFS) repairFromDirectSource(ctx context.Context, rel, src, backupDir string, dryRun bool,
	resolve ResolveDirect, m *shardseal.Meta, rep RepairReport) (RepairReport, error) {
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

// repairFromAccountLink 用**账号区直链**修复（先转存到自有网盘 → 取直链 → 区间读 → 修复 → 清理副本）。
func (s *SecretdataFS) repairFromAccountLink(ctx context.Context, rel, src, backupDir string, rep RepairReport,
	account ResolveAccountLink, m *shardseal.Meta) (RepairReport, error) {
	link, aerr := account(ctx, src, m.Original.Name, m.Original.Size)
	if aerr != nil {
		return rep, fmt.Errorf("secretdata: 取账号区直链失败（%s）: %w", src, aerr)
	}
	if link.Cleanup != nil {
		defer func() {
			if cerr := link.Cleanup(); cerr != nil {
				slog.Warn("secretdata: 清理转存副本失败（不影响修复结论）", "rel", rel, "error", cerr)
			}
		}()
	}
	host, herr := hostOfURL(link.URL)
	if herr != nil {
		return rep, herr
	}
	rep.SourcePath = "account-area"
	// 账号区直链同样可能中途失效（签名/时效）⇒ 重新解析同一条来源（account 回调内部会复用/重建转存）。
	return s.repairFromURLWithHostsRefresh(ctx, rel, link.URL, []string{host}, backupDir, false, rep,
		func(ctx context.Context) (string, error) {
			next, nerr := account(ctx, src, m.Original.Name, m.Original.Size)
			if nerr != nil {
				return "", nerr
			}
			return next.URL, nil
		})
}

// metaSourceURL 取「该文件的来源地址」，按优先级：
//
//  1. `Meta.SourceURL`（顶层字段，写入方显式设置时）；
//  2. `Meta.Extra["source_url"]` —— **实际数据最常见的位置**：应用层把来源写进自定义 meta
//     （真机实测：顶层为空，`extra.source_url` 是 keepshare 分享页）；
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
