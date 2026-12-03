// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// write_verify_gate_test.go 是门禁 R67：**「写到目标卷」的每个调用点都必须有写后校验**。
//
// 背景（2026-12-03 用户要求「保证写文件收敛，都一定有检查流程」）：审计发现页面上传的
// 校验链在**外部卷**处断开——
//   - `writeTargetExternalSettle`（单次上传）：只比**源流哈希**（#1583 已修）；
//   - `attemptExternalTransfer`（分块上传 → 外部卷）：只比**大小**（同一 PR 已修）。
//
// 这类缺口靠「记得加」必然复发（本次已出现两处、且是同一能力的不同路径）。门禁化：
// 扫描 `pkg/files/**`（非测试）里所有「向目标写」的调用点，要求同一函数体内出现
// `verifyWrittenTarget`，或在例外表登记理由。
//
// 例外（必须写理由）：写入路径本身**不是用户内容最终落点**（如临时/staging 写入、
// 内部备份桶写入），或校验由下游更强判据覆盖（如分块 staging 上传前的整文件校验）。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writeCallRe 匹配「向目标卷写」的调用形态。
//
// 覆盖：`sink.WriteFile(`、`Sink.WriteFile(`、`sink.WriteFromStagedPath(`、
// `route.Sink.WriteFile(`、`sp.WriteFromStagedPath(`。
var writeCallRe = regexp.MustCompile(`(?m)^.*\b(?:sink|Sink|sp)\.(?:WriteFile|WriteFromStagedPath)\(`)

// writeVerifyCallRe 是「写后校验」的唯一实现调用。
// 两个入口都算：直接校验（本地/已知键）与经写入面映射键的校验（外部卷）。
var writeVerifyCallRe = regexp.MustCompile(`verifyWrittenTarget(?:BySink)?\(`)

// writeVerifyExceptions 是**允许无写后校验**的调用点（file<TAB>函数名<TAB>理由）。
const writeVerifyExceptionsFile = "internal/archcheck/write_verify_exceptions.tsv"

// TestWritePathsHaveVerification R67 主体。
func TestWritePathsHaveVerification(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	exceptions := loadWriteVerifyExceptions(t, root)

	funcRe := regexp.MustCompile(`(?m)^func \([a-zA-Z] \*?\w+\) (\w+)\(`)

	checked := 0
	offenders := 0
	base := filepath.Join(root, "pkg", "files")
	err := filepath.WalkDir(base, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		src := string(data)
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, m := range writeCallRe.FindAllStringIndex(src, -1) {
			checked++
			// 定位所属函数（向前找最近的 func 声明）。
			head := src[:m[0]]
			names := funcRe.FindAllStringSubmatch(head, -1)
			fn := "(init)"
			if len(names) > 0 {
				fn = names[len(names)-1][1]
			}
			// 取该函数体（到下一个顶层 func 或文件尾）。
			bodyStart := max(strings.LastIndex(head, "func "), 0)
			rest := src[bodyStart:]
			if n := strings.Index(rest[1:], "\nfunc "); n > 0 {
				rest = rest[:n+1]
			}
			if writeVerifyCallRe.MatchString(rest) {
				continue
			}
			if _, ok := exceptions[rel+"\x00"+fn]; ok {
				continue
			}
			offenders++
			t.Errorf("门禁 R67：%s 的 %s 向目标卷写入但**没有写后校验**\n"+
				"  要求：写入成功后调用 verifyWrittenTarget（或登记 %s 说明为何不需要）\n"+
				"  理由：只比源流哈希/大小 = 目标静默损坏不可见（页面上传曾因此在外部卷断链）",
				rel, fn, writeVerifyExceptionsFile)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描 pkg/files 失败：%v", err)
	}
	// 扫描面下限（防正则/路径改窄后静默变绿）。
	if checked < 4 {
		t.Fatalf("扫描面异常：只匹配到 %d 个写入调用点（预期 ≥4）", checked)
	}
	// 例外表不得陈旧。
	for key := range exceptions {
		parts := strings.SplitN(key, "\x00", 2)
		data, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(parts[0])))
		if rerr != nil {
			t.Fatalf("例外表登记的文件不存在：%s", parts[0])
		}
		if !regexp.MustCompile(`func \([a-zA-Z] \*?\w+\) ` + regexp.QuoteMeta(parts[1]) + `\(`).
			MatchString(string(data)) {
			t.Fatalf("例外表陈旧：%s 里已没有函数 %s", parts[0], parts[1])
		}
	}
	_ = offenders
}

// loadWriteVerifyExceptions 读取例外表（`file<TAB>func<TAB>reason`，"#" 起头为注释）。
func loadWriteVerifyExceptions(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	data, err := os.ReadFile(filepath.Join(root, writeVerifyExceptionsFile))
	if err != nil {
		t.Fatalf("读取例外表失败（%s）：%v", writeVerifyExceptionsFile, err)
	}
	for ln := range strings.SplitSeq(string(data), "\n") {
		s := strings.TrimSpace(ln)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		parts := strings.Split(s, "\t")
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			t.Fatalf("例外表行格式错误（须 3 列且 reason 非空）：%q", ln)
		}
		out[strings.TrimSpace(parts[0])+"\x00"+strings.TrimSpace(parts[1])] = strings.TrimSpace(parts[2])
	}
	return out
}
