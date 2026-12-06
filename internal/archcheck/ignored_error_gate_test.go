// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// ignored_error_gate_test.go：「**静默忽略错误**必须写明理由」（R68）。
//
// 触发背景（2026-12-01 后端错误审计，用户要求「分析并优化处理所有」）：
// 扫描 `_ = f()` 形式的错误丢弃，共 **750 处无理由**（`pkg/`+`internal/`+`cmd/`）。
// 逐项分类后：
//
//	· 绝大多数是**清理类 best-effort**（`os.Remove(tmp)` / `Close()`）—— 合理，但
//	  代码里**没写为什么可以忽略** ⇒ 下一个人无法判断「这是刻意的，还是漏了检查」。
//	· 少数是**真缺陷**：`pkg/volume/ext/baidupcs/download.go` 在 `rename(.part→最终)`
//	  之前 `_ = writer.Sync()` —— 刷盘失败被忽略 ⇒ 崩溃/掉电后文件内容缺失，而上层
//	  已当成下载成功（数据完整性）。已修为「Sync 失败上抛」+ 单测锁定。
//
// 本门禁只管**高危三类**（数据可能没落盘却当成功）：
//
//	① `_ = os.WriteFile(...)`      —— 写过就算成功（调用方会以为文件已存在）
//	② `_ = os.Rename(...)`         —— 原子替换失败会让状态与预期不一致
//	③ `_ = x.Sync()`               —— 刷盘失败 = rename 可能提升未落盘文件
//
// 判据：这三类必须**同行**带 `//` 理由注释；否则失败并列出位置。
// 基线为 0（审计后已补齐全部理由），因此**只减不增**——新增一处无理由即红灯。

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// ignoredHighRiskRe 匹配高危「错误被显式丢弃」。
//
// 前三类（2026-12-01）：写文件 / 原子替换 / 刷盘 —— 决定「数据是否真的落盘」。
// 第四类（2026-12-04）：**目录遍历** `_ = filepath.WalkDir(...)` / `_ = fs.WalkDir(...)` ——
// walk 返回 error 意味着「没读完」，把它丢掉等于把**部分结果**当**全部结果**
// （实测缺陷：`GET /api/trash` 某卷遍历失败时静默少给条目，用户会以为已彻底删干净）。
// 允许忽略，但必须同行写明「为什么这里的部分结果是可接受的」。
var ignoredHighRiskRe = regexp.MustCompile(
	`^\s*_\s*=\s*(os\.(WriteFile|Rename)\(|[\w.]+\.[Ss]ync\(|(filepath|fs)\.WalkDir\()`)

// ignoredErrorSkipDirs 不参与扫描（测试数据 / 构建产物 / 前端）。
var ignoredErrorSkipDirs = []string{
	".git", "build", "node_modules", "testdata", "web", ".worktrees", "docs", "tools",
}

// TestIgnoredHighRiskErrorsHaveReason 锁「高危错误丢弃必写理由」。
func TestIgnoredHighRiskErrorsHaveReason(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	var bad []string
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, skip := range ignoredErrorSkipDirs {
				if d.Name() == skip || rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		scanned++
		for i, line := range strings.Split(string(data), "\n") {
			if !ignoredHighRiskRe.MatchString(line) {
				continue
			}
			if strings.Contains(line, "//") {
				continue // 已写理由
			}
			bad = append(bad, rel+":"+strconv.Itoa(i+1)+"  "+strings.TrimSpace(line))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	// 扫描面下限：防目录/后缀过滤被改窄后恒绿。
	if scanned < 400 {
		t.Fatalf("扫描面过窄（只扫到 %d 个 .go 文件，下限 400）—— 门禁失效", scanned)
	}
	if len(bad) > 0 {
		t.Fatalf("以下高危错误被静默忽略且**没有写明理由**（基线 0，只减不增）：\n  %s\n"+
			"修法：① 真该处理 ⇒ 检查错误并上抛/记日志；② 确实可以忽略 ⇒ 同行写 `// <理由>`。\n"+
			"高危三类：`os.WriteFile` / `os.Rename` / `Sync()` —— 它们决定「数据是否真的落盘」。",
			strings.Join(bad, "\n  "))
	}
}
