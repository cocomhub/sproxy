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
	"fmt"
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

// registeredSilentDeleteRe 匹配「远端/持久化对象的静默删除」——用于**全仓**登记式检查。
// 只认 root/sink/dest/inner/storage 等**存储句柄**；不匹配 os.*（本地临时）与内存容器。
var registeredSilentDeleteRe = regexp.MustCompile(
	`^\s*_ = (root|sink|dest|fs|fsys|inner|rootFS|storage|st)\.(Delete|Remove)\(`)

// TestSilentDelete_RegistryCoversRepo 全仓「远端静默删除」必须登记（只减不增）。
//
// 这是 R76 从 secretdata 推广到全仓的登记式门禁：新增未登记即红；登记项必须仍存在（防陈旧）。
func TestSilentDelete_RegistryCoversRepo(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	registered := loadSilentDeleteRegistry(t, filepath.Join(root, "internal", "archcheck", "silent_delete_scope.tsv"))

	scanned := 0
	var unregistered []string
	for _, dir := range []string{"pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			// secretdata 已全量收敛（由 TestSilentDelete_SecretdataHasNone 守）；此处跳过避免重复。
			if strings.Contains(filepath.ToSlash(path), "/volume/secretdata/") {
				return nil
			}
			scanned++
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			rel = filepath.ToSlash(rel)
			n := 0
			for _, ln := range readSourceLines(t, path) {
				if strings.HasPrefix(strings.TrimSpace(ln), "//") {
					continue
				}
				if registeredSilentDeleteRe.MatchString(ln) {
					n++
				}
			}
			if n == 0 {
				return nil
			}
			limit, ok := registered[rel]
			if !ok {
				unregistered = append(unregistered, fmt.Sprintf("%s  新增 %d 处（未登记）", rel, n))
			} else if n > limit {
				unregistered = append(unregistered, fmt.Sprintf("%s  现有 %d 处 > 登记上限 %d（只减不增）", rel, n, limit))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	// 覆盖探针：扫描面被改窄 ⇒ 红。
	if scanned < 400 {
		t.Fatalf("扫描面异常：只扫到 %d 个 pkg 源文件（应 >= 400）", scanned)
	}
	for f := range registered {
		if _, serr := os.Stat(filepath.Join(root, f)); serr != nil {
			unregistered = append(unregistered, f+"  已不存在（陈旧登记须删除）")
		}
	}
	if len(unregistered) > 0 {
		t.Fatalf("发现未登记的「远端静默删除」（须登记 silent_delete_scope.tsv 并写明理由，"+
			"或改为失败上报事项）:\n%s", strings.Join(unregistered, "\n"))
	}
}

// loadSilentDeleteRegistry 解析登记表（`#` 注释/空行跳过；列：<文件> <次数> <理由>）。
//
// **次数是棘轮**（只减不增）：按文件登记上限，同文件新增一个远端删除即超限 ⇒ 红灯。
// 为什么不用行号：行号会随无关改动漂移（维护噩梦）；计数棘轮同样能抓"新增"。
func loadSilentDeleteRegistry(t *testing.T, path string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, ln := range readSourceLines(t, path) {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		f := strings.SplitN(ln, "	", 3)
		if len(f) < 3 || strings.TrimSpace(f[2]) == "" {
			t.Fatalf("silent_delete_scope.tsv 行格式应为 `<文件>\t<次数>\t<理由>`: %q", ln)
		}
		n, cerr := strconv.Atoi(strings.TrimSpace(f[1]))
		if cerr != nil {
			t.Fatalf("silent_delete_scope.tsv 次数非法: %q", ln)
		}
		out[strings.TrimSpace(f[0])] = n
	}
	return out
}
