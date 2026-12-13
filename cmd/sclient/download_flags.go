// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// download_flags.go：`download` 的**参数组合校验**（唯一实现，fail-fast）。
//
// 为什么需要（2026-12-11）：`runDownload` 按固定顺序分支（manifest → 递归 → 区间 → 分块/普通），
// 先命中的分支会让后面的 flag **静默失效**：
//   - `download -r --offset/--length …` ⇒ 区间参数被忽略（拉整棵树）；
//   - `download --manifest --offset …` ⇒ 区间参数被忽略；
//   - `download --offset --decrypt` ⇒ 只下了部分密文却尝试解密（必然失败/语义不通）；
//   - `download --manifest -r` ⇒ `-r` 被忽略。
//
// 约定：冲突组合直接报错并给出可行替代，**绝不静默忽略用户显式给的参数**。
func validateDownloadFlagCombos(cmd *cobra.Command) error {
	manifest := flagString(cmd, flagDownloadManifest)
	recursive := flagBool(cmd, "recursive")
	offset := flagInt64(cmd, "offset")
	length := flagInt64(cmd, "length")
	decrypt := flagBool(cmd, "decrypt")
	rangeSet := offset != 0 || length != 0

	if manifest != "" && recursive {
		return fmt.Errorf("--%s 与 --recursive 互斥（清单已逐条指定远端→本地）", flagDownloadManifest)
	}
	if rangeSet && (manifest != "" || recursive) {
		return fmt.Errorf("--offset/--length 只支持单文件下载，不能与 %s 同用", strings.Join(
			nonEmpty([]string{manifestFlagLabel(manifest), recursiveFlagLabel(recursive)}), " / "))
	}
	if !decrypt && flagString(cmd, "e2ee-key") != "" {
		return fmt.Errorf("--e2ee-key 只在 --decrypt 时生效；请补 --decrypt（否则该参数会被忽略）")
	}
	if rangeSet && flagBool(cmd, flagWithMeta) {
		// 片段下载只能拿到文件的一部分，而 meta 侧车描述的是**整个文件** ⇒ 落盘即"不完整内容 + 完整元信息"。
		return fmt.Errorf("--offset/--length（区间下载）不能与 --%s 同用：侧车描述整个文件，与片段内容不一致", flagWithMeta)
	}
	if rangeSet && decrypt {
		return fmt.Errorf("--offset/--length（区间下载）不能与 --decrypt 同用：区间只是文件片段，无法解密")
	}
	// `--skip-existing` 的判据是「远端大小」：只有递归下载能从目录列举结果里拿到（一次请求拿全树）。
	// 单文件/清单没有大小信息 ⇒ 该 flag 会**静默无效**，因此显式拒绝并指路（硬规则：参数不能被静默忽略）。
	if cerr := validateChunkOnlyFlags(cmd); cerr != nil {
		return cerr
	}
	if serr := validateSkipExistingCombos(cmd, recursive); serr != nil {
		return serr
	}
	return nil
}

// manifestFlagLabel / recursiveFlagLabel 返回已启用的模式名（用于拼错误信息）。
func manifestFlagLabel(manifest string) string {
	if manifest == "" {
		return ""
	}
	return "--" + flagDownloadManifest
}

func recursiveFlagLabel(recursive bool) string {
	if !recursive {
		return ""
	}
	return "--recursive"
}

// nonEmpty 过滤空串（错误信息里只列真实冲突项）。
func nonEmpty(items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// flagString / flagBool / flagInt64 是容错读取（flag 未定义时返回零值，单测可直接构造 cmd）。
func flagString(cmd *cobra.Command, name string) string {
	v, err := cmd.Flags().GetString(name)
	if err != nil {
		return ""
	}
	return v
}

func flagBool(cmd *cobra.Command, name string) bool {
	v, err := cmd.Flags().GetBool(name)
	if err != nil {
		return false
	}
	return v
}

func flagInt64(cmd *cobra.Command, name string) int64 {
	v, err := cmd.Flags().GetInt64(name)
	if err != nil {
		return 0
	}
	return v
}

// validateSkipExistingCombos 校验 `--skip-existing` 的组合约束（两条约束都不允许静默失效）。
func validateSkipExistingCombos(cmd *cobra.Command, recursive bool) error {
	if !flagBool(cmd, "skip-existing") {
		return nil
	}
	// `--decrypt` 的落盘是**明文**，而跳过判据比较的是远端**密文**大小 ⇒ 条件永不成立。
	if flagBool(cmd, "decrypt") {
		return fmt.Errorf("--skip-existing 不能与 --decrypt 同用：跳过判据比较的是远端密文大小，" +
			"而本地落盘是明文，条件永不成立")
	}
	// 清单下载逐条都要额外一次远端 `Stat` 才能拿到大小（条目可能很多）⇒ 暂不支持，明确拒绝。
	if flagString(cmd, flagDownloadManifest) != "" {
		return fmt.Errorf("--skip-existing 不支持 --%s（清单没有大小信息，逐条探测代价高）；"+
			"请用 `download -r --skip-existing` 或先删除本地文件", flagDownloadManifest)
	}
	// 区间下载只取片段，而跳过判据是「本地 == 远端**整文件**大小」：
	// - 恰好相等 ⇒ 跳过（用户拿不到区间）；
	// - 不相等 ⇒ 区间结果覆盖成本地片段（用户丢掉原文件），且下次判据错乱。
	// 两种结果都不是用户想要的 ⇒ 显式拒绝。
	if flagInt64(cmd, "offset") != 0 || flagInt64(cmd, "length") != 0 {
		return fmt.Errorf("--skip-existing 不能与 --offset/--length 同用：跳过判据针对**整个文件**，" +
			"与只取片段的区间下载语义冲突")
	}
	_ = recursive
	return nil
}

// validateChunkOnlyFlags 校验「分块专属参数必须配 `--chunked`」（与 `upload` 对称）。
//
// 普通下载不读 `--chunk-size`/`--concurrency` ⇒ 不校验它们会静默无效。
func validateChunkOnlyFlags(cmd *cobra.Command) error {
	if flagBool(cmd, "chunked") {
		return nil
	}
	for _, name := range []string{"chunk-size", "concurrency"} {
		if flagChanged(cmd, name) {
			return fmt.Errorf("--%s 只在 --chunked 下生效；请补 --chunked（否则该参数会被忽略）", name)
		}
	}
	return nil
}
