// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"path"
	"strings"
)

// EnsureParentDirs 逐级确保 `relPath` 的父目录存在（从最浅到最深），用于「写文件前补目录」。
//
// 语义：
//   - 前导 `/` 视为相对根的写法，会被剥掉；父目录为 `.` / `/` / 空 ⇒ 无事可做；
//   - 空段（连续 `/`）跳过；
//   - 单级 `mkdir` 失败**不中断**后续级别：目标目录可能已存在（各协议的「已存在」错误形态
//     不同：FTP 550 / SFTP failure / WebDAV 405），真正的写入失败会由随后的写操作报错——
//     这里只负责尽力铺路，不吞掉调用方对写结果的判断。
//
// mkdir 以参数注入：三种远程后端（ftp / sftp / webdav）的「建目录」协议各不相同，
// 但**逐级铺路的循环**必须只有一份（否则三家会各自漂移：漏跳过空段、漏剥前导 `/`、
// 或把「已存在」当致命错误）。
func EnsureParentDirs(ctx context.Context, relPath string, mkdir func(context.Context, string) error) error {
	parent := path.Dir(strings.TrimPrefix(relPath, "/"))
	if parent == "." || parent == "/" || parent == "" {
		return nil
	}
	segs := make([]string, 0, 4)
	for s := range strings.SplitSeq(parent, "/") {
		if s == "" {
			continue
		}
		segs = append(segs, s)
		if err := mkdir(ctx, strings.Join(segs, "/")); err != nil {
			continue // 目录已存在或建目录失败（写文件本身会再报错）
		}
	}
	return nil
}
