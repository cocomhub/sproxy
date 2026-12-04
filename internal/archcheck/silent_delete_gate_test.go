// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// silent_delete_gate_test.go（R76）防止「删除失败被静默吞掉 ⇒ 孤儿永久累积」。
//
// 背景（2026-12-04 用户裁定「彻底杜绝孤儿」）：卷层删除远端 blob 一律是 `best-effort`，
// 而回收依赖 `GCInterval`（**默认 0 = 禁用**，注释自承「可选维护工具」）⇒ 只要没人配
// `gc_interval`，孤儿就永久累积（远程卷直接吃网盘配额）。
//
// 正确姿势：删除失败（且非 `ErrNotExist`）⇒ 上报可重试事项（`blob_cleanup_failed`），
// 由既有 5 分钟周期任务重试删除直到成功。
//
// 判据：`pkg/volume/secretdata` 内**禁止**出现 `_ = <recv>.Delete(`（远端 blob；不含本地临时文件的 `os.Remove`）
// 到 `deleteBlobOrReport`）；其它卷包按登记表给基线（只减不增）。

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// silentDeleteRe 匹配「**远端 blob** 的静默删除」（把错误赋给 `_`）。
//
// 只认 `inner.Delete(...)`（卷的底层存储）：删除失败 = 远端孤儿，必须上报重试。
// **不**匹配 `os.Remove` / `os.RemoveAll`（本地 staging 临时文件）：失败只泄漏本地临时空间，
// 由 `pkg/tempclean` 周期清理兜底，不属于孤儿（实测 write.go:557/580 属此类）。
var silentDeleteRe = regexp.MustCompile(`^\s*_ = \w+(\.\w+)*\.Delete\(`)

// TestSilentDelete_SecretdataHasNone secretdata 包内不得再有静默删除（全部走 deleteBlobOrReport）。
func TestSilentDelete_SecretdataHasNone(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	dir := filepath.Join(root, "pkg", "volume", "secretdata")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读 secretdata 目录: %v", err)
	}
	scanned := 0
	var hits []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		scanned++
		for i, ln := range readSourceLines(t, filepath.Join(dir, e.Name())) {
			// 跳过注释行（文档里会引用该模式）。
			if strings.HasPrefix(strings.TrimSpace(ln), "//") {
				continue
			}
			if silentDeleteRe.MatchString(ln) {
				hits = append(hits, e.Name()+":"+strconv.Itoa(i+1)+"  "+strings.TrimSpace(ln))
			}
		}
	}
	// 覆盖探针：扫描面被改窄（文件数异常少）⇒ 红，防门禁空转。
	if scanned < 20 {
		t.Fatalf("扫描面异常：只扫到 %d 个 secretdata 源文件（应 >= 20）", scanned)
	}
	if len(hits) > 0 {
		t.Fatalf("secretdata 内出现静默删除（孤儿来源）——请改用 deleteBlobOrReport "+
			"（删除失败上报 blob_cleanup_failed 由周期任务重试）:\n%s", strings.Join(hits, "\n"))
	}
}
