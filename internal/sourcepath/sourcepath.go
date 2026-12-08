// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sourcepath 收敛「从 reader 取**本地可重读路径**」的唯一实现。
//
// 语义（调用方据此判断能否「重读源」）：返回 "": 该 reader 是一次性源（管道/内存/设备），
// 本次调用后无法按路径重新打开同一内容；返回非空: 可按该路径重新打开。
//
// 为什么需要（2026-12-08 收敛）：同一判定在 `pkg/files`（限速包装）、`pkg/volume/capacity`
// （记账包装）、`pkg/volume/secretdata`（块级交错回退链）三处各写一份，且**严格程度不同**：
// 包装器两份只认 `*os.File.Name()`，secretdata 那份还校验「必须是普通文件」（管道/设备也算
// 不可重读）。口径不一致会让「限速开关」悄悄改变回退能力（真机已踩：限速开启时降级链失效）。
//
// 判定顺序：
//  1. 结构化约定 `SourcePath() string`（装饰器透传内层结论，最有权威）；
//  2. `*os.File` ⇒ **stat 校验是否为普通文件**（管道/设备/| 前缀一律 ""，fail-closed）。
package sourcepath

import (
	"os"
	"strings"
)

// Provider 是「包装了本地可重读源」的 reader 暴露路径的**结构化约定**。
//
// 双方各自声明同名接口（不共享类型），以允许 `pkg/volume` 与 `pkg/files` 互不依赖。
type Provider interface{ SourcePath() string }

// PathFrom 返回 r 的本地可重读路径（"" = 不可重读）。
//
// 非普通文件（管道/字符设备/关闭后失联的 fd）一律返回 ""：按路径重开这类 fd 拿不到同一
// 内容，静默返回假路径会让上层「重试」变成读空。
func PathFrom(r any) string {
	if r == nil {
		return ""
	}
	if sp, ok := r.(Provider); ok {
		if p := sp.SourcePath(); p != "" {
			return p
		}
	}
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return ""
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "" // 管道/设备/未知：不可按路径重读
	}
	name := f.Name()
	if name == "" || strings.HasPrefix(name, "|") {
		return ""
	}
	return name
}
