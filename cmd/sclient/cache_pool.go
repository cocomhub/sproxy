// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_pool.go 实现 `sclient cache pools|pool-create|pool-delete`（隐藏运维命令）。
//
// 为什么需要：Web UI 控制台能创建/删除缓存池（`POST|DELETE /api/cache/pools`），但 CLI 只有
// `files/entries/grid/purge/doctor`（只读 + 清空）—— 运维在没有浏览器的机器上无法完成
// 「建池 → 挂卷 → 验活」闭环，只能手写签名 curl。补齐后 CLI 与管理面**能力对等**（本仓惯例：
// 同一能力在 UI/CLI/API 三处都要可达）。
//
// 语义与服务端完全一致（**不新增任何放行**）：
//   - UI 创建的池持久化到 `<storage_root>/meta/cache-pools.ui.yaml`，**重启自动恢复**；
//   - YAML 声明的池不允许经 API 删除（服务端 403），必须改配置文件；
//   - 仍被卷引用（409）、含 awaiting_upload 唯一副本（409，需 --force）都拒绝。

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/spf13/cobra"
)

// cachePoolPolicyReq 是一条策略规则（与服务端 `cachePolicyRequest` 同构）。
type cachePoolPolicyReq struct {
	Match    string `json:"match"`
	MinBytes int64  `json:"min_bytes,omitempty"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
	Action   string `json:"action,omitempty"`
	Part     string `json:"part,omitempty"`
	TTLSec   int64  `json:"ttl_seconds,omitempty"`
}

// cachePoolCreateReq 是创建池的请求体（字段名与服务端一致，便于与 YAML 对照）。
type cachePoolCreateReq struct {
	Name          string               `json:"name"`
	Storages      []cachePoolStorage   `json:"storages"`
	DefaultAction string               `json:"default_action,omitempty"`
	Policy        []cachePoolPolicyReq `json:"policy,omitempty"`
	MaxEntryBytes int64                `json:"max_entry_bytes,omitempty"`
	Watermark     float64              `json:"watermark,omitempty"`
}

// cachePoolStorage 是一块本地缓存盘。
type cachePoolStorage struct {
	Path     string `json:"path"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

type cachePoolCreateResp struct {
	Success bool   `json:"success"`
	Name    string `json:"name"`
	Overlay string `json:"overlay_file,omitempty"`
	Message string `json:"message,omitempty"`
}

type cachePoolDeleteResp struct {
	Success bool   `json:"success"`
	Name    string `json:"name"`
	Message string `json:"message,omitempty"`
}

// cachePoolListConfig 是池的声明配置回显（与服务端 `cachePoolConfigView` 同构）。
type cachePoolListConfig struct {
	DefaultAction string   `json:"default_action"`
	Watermark     float64  `json:"watermark"`
	MaxEntryBytes int64    `json:"max_entry_bytes"`
	PolicyRules   int      `json:"policy_rules"`
	PolicyMatch   []string `json:"policy_match,omitempty"`
	Persisted     string   `json:"persisted"`
}

type cachePoolListStorage struct {
	Index     int    `json:"index"`
	Root      string `json:"root"`
	Used      int64  `json:"used"`
	MaxBytes  int64  `json:"max_bytes"`
	Available int64  `json:"available"`
	Unavail   bool   `json:"unavailable"`
}

type cachePoolListItem struct {
	Name string `json:"name"`
	// Volumes 是引用该池的卷（声明 ∪ 已装饰），与删除守卫同源。
	Volumes        []string               `json:"volumes"`
	Used           int64                  `json:"used"`
	Capacity       int64                  `json:"capacity"`
	Entries        int                    `json:"entries"`
	AwaitingUpload int                    `json:"awaiting_upload"`
	Hits           int64                  `json:"hits"`
	Misses         int64                  `json:"misses"`
	UIOwned        bool                   `json:"ui_owned"`
	Config         cachePoolListConfig    `json:"config"`
	Storages       []cachePoolListStorage `json:"storages"`
}

type cachePoolDisabled struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type cachePoolListResp struct {
	Pools    []cachePoolListItem `json:"pools"`
	Disabled []cachePoolDisabled `json:"disabled"`
}

// newCmdCachePools 创建 `cache pools`（列出池 + 配置回显）。
func newCmdCachePools(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "pools",
		Short:         "列出缓存池（含声明配置与「重启后是否自动恢复」）",
		Long: `列出全部缓存池：用量/条目/命中率/盘明细，以及**声明配置回显**。

persisted 回答「重启后这个池还在不在」：
  ui     由 sclient/Web UI 创建，写在 <storage_root>/meta/cache-pools.ui.yaml，重启自动恢复
  yaml   配置文件 cache_pools 声明，改配置文件才生效（不允许经 API/CLI 删除）
  unknown 未找到声明`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			var resp cachePoolListResp
			if der := svc.DoJSON(cmd.Context(), "GET", "/api/cache/pools", nil, &resp); der != nil {
				ios.WriteErrLine("读取缓存池失败: %v", der)
				return der
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			for _, line := range renderCachePools(resp) {
				ios.WriteOutLine("%s", line)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// renderCachePools 渲染池列表（纯函数，便于单测）。
func renderCachePools(resp cachePoolListResp) []string {
	out := make([]string, 0, len(resp.Pools)*3+len(resp.Disabled))
	// 被禁用的池先报：它们**不在 pools 里**（没有运行时实例），但配置存在 ⇒ 必须先看见。
	for _, d := range resp.Disabled {
		out = append(out, fmt.Sprintf("%s：（已禁用，未生效）%s", d.Name, d.Reason))
	}
	if len(resp.Pools) == 0 {
		if len(resp.Disabled) > 0 {
			return out
		}
		return []string{"没有缓存池（用 `sclient cache pool-create` 或在配置文件的 cache_pools 中声明）"}
	}
	for _, p := range resp.Pools {
		out = append(out, renderPoolHead(p))
		out = append(out, renderPoolBody(p)...)
	}
	return out
}

// renderPoolHead 渲染池首行：`name：used / cap · 条目 N · 待补传 M · 命中率 X%`。
func renderPoolHead(p cachePoolListItem) string {
	capText := "不限"
	if p.Capacity > 0 {
		capText = sizex.FormatHuman(p.Capacity)
	}
	return fmt.Sprintf("%s：%s / %s · 条目 %d · 待补传 %d · 命中率 %s",
		p.Name, sizex.FormatHuman(p.Used), capText, p.Entries, p.AwaitingUpload, formatPoolHitRate(p.Hits, p.Misses))
}

// formatPoolHitRate 由累计 hits/misses 算命中率；无样本 ⇒ `—`（不伪造 0%）。
func formatPoolHitRate(hits, misses int64) string {
	if total := hits + misses; total > 0 {
		return strconv.FormatFloat(float64(hits)*100/float64(total), 'f', 1, 64) + "%"
	}
	return "—"
}

// renderPoolBody 渲染池的持久化来源、配置摘要与各盘明细。
func renderPoolBody(p cachePoolListItem) []string {
	out := []string{"  " + renderPoolPersisted(p.Config), "  " + renderPoolVolumes(p.Volumes)}
	if line := renderPoolConfigLine(p.Config); line != "" {
		out = append(out, "  "+line)
	}
	for _, st := range p.Storages {
		out = append(out, renderPoolStorageLine(st))
	}
	return out
}

// renderPoolStorageLine 渲染单盘明细（不可用显式标注，不伪装 0）。
func renderPoolStorageLine(st cachePoolListStorage) string {
	maxText := "不限"
	if st.MaxBytes > 0 {
		maxText = sizex.FormatHuman(st.MaxBytes)
	}
	line := fmt.Sprintf("  #%d %s：%s / %s", st.Index, st.Root, sizex.FormatHuman(st.Used), maxText)
	if st.Unavail {
		line += "（不可用）"
	}
	return line
}

// renderPoolVolumes 说明「谁在用这个池 / 能不能删」（与 UI 同一措辞口径）。
func renderPoolVolumes(vols []string) string {
	if len(vols) == 0 {
		return "未被任何卷引用（可安全删除）"
	}
	return fmt.Sprintf("被 %d 个卷使用：%s", len(vols), strings.Join(vols, ", "))
}

// renderPoolPersisted 把持久化来源翻成可操作结论（与 UI 同一措辞口径）。
func renderPoolPersisted(c cachePoolListConfig) string {
	switch c.Persisted {
	case "ui":
		return "UI/CLI 创建 · 已持久化（重启自动恢复；可经 pool-delete 删除）"
	case "yaml":
		return "配置文件声明（改 cache_pools；不可经 API/CLI 删除）"
	default:
		return "来源未知"
	}
}

// renderPoolConfigLine 渲染声明配置摘要（技术名，便于与 YAML 键对照）。
func renderPoolConfigLine(c cachePoolListConfig) string {
	parts := make([]string, 0, 4)
	if c.DefaultAction != "" {
		parts = append(parts, c.DefaultAction)
	}
	if c.PolicyRules > 0 || len(c.PolicyMatch) > 0 {
		rule := fmt.Sprintf("%d rules", c.PolicyRules)
		if len(c.PolicyMatch) > 0 {
			rule += " " + strings.Join(c.PolicyMatch, " / ")
		}
		parts = append(parts, rule)
	}
	if c.Watermark > 0 {
		parts = append(parts, fmt.Sprintf("wm %g", c.Watermark))
	}
	if c.MaxEntryBytes > 0 {
		parts = append(parts, "entry≤"+sizex.FormatHuman(c.MaxEntryBytes))
	}
	return strings.Join(parts, " · ")
}

// newCmdCachePoolCreate 创建 `cache pool-create <name>`。
func newCmdCachePoolCreate(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		paths      []string
		maxMiB     int64
		action     string
		match      string
		part       string
		watermark  float64
		entryMaxMi int64
		jsonOut    bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "pool-create <name> --path <dir> [--path <dir2>...]",
		Short:         "创建缓存池（立即生效；已持久化，重启自动恢复）",
		Long: `创建缓存池（等价于 Web UI 控制台「新建缓存池」）。

立即生效（Open → Rebuild → 淘汰 worker），并持久化到
<storage_root>/meta/cache-pools.ui.yaml ⇒ **重启自动恢复**。

盘路径必须是绝对路径，且不得与 storage_root 或任何卷根重叠（防缓存文件落进卷命名空间）。

使用示例:
  sclient cache pool-create mydisk-cipher --path /var/cache/sproxy --max-mib 512 \
    --action nocache --match '^s/' --part window`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			req, err := buildCachePoolCreateReq(name, paths, maxMiB, action, match, part, watermark, entryMaxMi)
			if err != nil {
				ios.WriteErrLine("%v", err)
				return err
			}
			svc, cerr := factory.NewClient(cmd)
			if cerr != nil {
				ios.WriteErrLine(errFmtInitClientPrint, cerr)
				return fmt.Errorf(errFmtInitClient, cerr)
			}
			var resp cachePoolCreateResp
			if der := svc.DoJSON(cmd.Context(), "POST", "/api/cache/pools", req, &resp); der != nil {
				ios.WriteErrLine("创建缓存池失败: %v", der)
				return der
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			ios.WriteOutLine("已创建缓存池 %s（立即生效；已持久化到 %s，重启后自动恢复）",
				resp.Name, resp.Overlay)
			for _, line := range renderPoolCreateNextStep(resp.Name) {
				ios.WriteOutLine("%s", line)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&paths, "path", nil, "缓存目录绝对路径（可重复给出多块盘）")
	cmd.Flags().Int64Var(&maxMiB, "max-mib", 0, "每块盘容量上限 MiB（0=按物理可用，动态盘）")
	cmd.Flags().StringVar(&action, "action", "", "未命中默认动作 cache|nocache（空=服务端默认 cache）")
	cmd.Flags().StringVar(&match, "match", "", "策略规则匹配串（RE2 子串；空=不加规则）")
	cmd.Flags().StringVar(&part, "part", "", "规则缓存粒度 window|whole（仅 --match 非空时生效）")
	cmd.Flags().Float64Var(&watermark, "watermark", 0, "固定盘水位比例 (0,1)（0=服务端默认 0.9）")
	cmd.Flags().Int64Var(&entryMaxMi, "max-entry-mib", 0, "单条目上限 MiB（0=池容量 1/4）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// buildCachePoolCreateReq 校验并构造创建请求（纯函数，便于单测）。
//
// 前端（Web UI）与服务端都各自校验；CLI 在这里做同样的**前置**校验，避免往返一次 400
// 才看到错误（且服务端错误文案在没有 banner 的终端里更容易被忽略）。
func buildCachePoolCreateReq(name string, paths []string, maxMiB int64, action, match, part string, watermark float64, entryMaxMiB int64) (cachePoolCreateReq, error) {
	if err := validatePoolCreateArgs(name, paths, maxMiB, action, part, watermark, entryMaxMiB); err != nil {
		return cachePoolCreateReq{}, err
	}
	storages, err := buildPoolStorages(paths, maxMiB)
	if err != nil {
		return cachePoolCreateReq{}, err
	}
	req := cachePoolCreateReq{Name: name, Storages: storages, DefaultAction: action, Watermark: watermark}
	if entryMaxMiB > 0 {
		req.MaxEntryBytes = entryMaxMiB << 20
	}
	if match != "" {
		req.Policy = []cachePoolPolicyReq{{Match: match, Action: "cache", Part: part}}
	}
	return req, nil
}

// validatePoolCreateArgs 校验标量与枚举参数（与 buildPoolStorages 拆开以控制认知复杂度）。
func validatePoolCreateArgs(name string, paths []string, maxMiB int64, action, part string, watermark float64, entryMaxMiB int64) error {
	if name == "" {
		return fmt.Errorf("必须给出池名")
	}
	if !cachePoolNameOK(name) {
		return fmt.Errorf("池名只能包含字母/数字/._-，且不能以符号开头")
	}
	if len(paths) == 0 {
		return fmt.Errorf("至少给出一块缓存盘（--path）")
	}
	if maxMiB < 0 || entryMaxMiB < 0 {
		return fmt.Errorf("容量不能为负（0 = 按物理可用）")
	}
	if watermark < 0 || watermark >= 1 {
		return fmt.Errorf("--watermark 必须在 (0,1) 之间（0 = 服务端默认）")
	}
	if action != "" && action != "cache" && action != "nocache" {
		return fmt.Errorf("--action 只能是 cache 或 nocache")
	}
	if part != "" && part != "window" && part != "whole" {
		return fmt.Errorf("--part 只能是 window 或 whole")
	}
	return nil
}

// buildPoolStorages 把 `--path` 列表转成 storages（绝对路径校验 + MiB→bytes）。
func buildPoolStorages(paths []string, maxMiB int64) ([]cachePoolStorage, error) {
	storages := make([]cachePoolStorage, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("--path 不能为空")
		}
		if !isAbsPath(p) {
			return nil, fmt.Errorf("缓存目录必须是绝对路径：%s", p)
		}
		storages = append(storages, cachePoolStorage{Path: p, MaxBytes: maxMiB << 20})
	}
	return storages, nil
}

// cachePoolNameOK 与服务端同一规则（字母/数字/._-，不能以符号开头）。
func cachePoolNameOK(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// isAbsPath 判断绝对路径（Unix `/x`、Windows `C:\x` / `C:/x`、UNC `\\srv\share`）。
func isAbsPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

// newCmdCachePoolDelete 删除 `cache pool-delete <name>`。
func newCmdCachePoolDelete(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		yes     bool
		jsonOut bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "pool-delete <name>",
		Short:         "删除 UI/CLI 创建的缓存池（YAML 声明的池会被拒绝）",
		Long: `删除缓存池（等价于 Web UI 的「删除」）。

守卫（服务端 fail-closed，本命令不新增放行）:
  - 池仍被卷的 extra.cache.pool 引用 ⇒ 409（先改卷配置）
  - 池内含 awaiting_upload（唯一本地副本）⇒ 409（先补传或显式 force 清空）
  - 池由配置文件 cache_pools 声明 ⇒ 403（改配置文件后重启）

删除只摘除「池声明 + 本地缓存文件」，**远端数据不受影响**。必须显式 --yes。`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return fmt.Errorf("必须给出池名")
			}
			if !yes {
				ios.WriteErrLine("未执行：会用 --yes 确认删除缓存池 %s（只删本地缓存，远端不受影响）", name)
				return fmt.Errorf("缺少 --yes")
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			var resp cachePoolDeleteResp
			der := svc.DoJSON(cmd.Context(), "DELETE", "/api/cache/pools/"+name, nil, &resp)
			if jsonOut {
				_ = json.NewEncoder(ios.Out).Encode(resp)
			}
			if der != nil {
				ios.WriteErrLine("删除缓存池失败: %v", der)
				return der
			}
			ios.WriteOutLine("已删除缓存池 %s（覆盖文件已同步；重启后不再恢复）", resp.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "确认删除（必须显式给出）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// renderPoolCreateNextStep 返回建池后的「下一步」提示（纯函数，便于单测）。
//
// 为什么必须给出 YAML 片段（2026-12-04）：旧提示说「或用 Web UI 的卷设置启用缓存」—— 但卷设置
// 只能**开关**缓存，不能选/换池（运行期覆盖只有 `enabled`；池是 `extra.cache.pool` 静态声明）。
// 照提示去 UI 的运维会找不到入口，最后仍要改配置文件重启。
func renderPoolCreateNextStep(poolName string) []string {
	return []string{
		"下一步（卷要**重启**才生效：池是 extra.cache.pool 静态声明）：",
		"  volumes:",
		"    - name: <目标卷名>",
		"      extra:",
		"        cache:",
		"          pool: " + poolName,
		"说明：Web UI 的卷详情只能开关缓存，**不能改池**；改池请改上面的 YAML 后重启。",
	}
}
