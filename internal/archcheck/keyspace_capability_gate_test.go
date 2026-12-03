// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// keyspace_capability_gate_test.go 是门禁 R66：**键空间映射装饰器里「携带 key 的可选能力」
// 必须做 key 映射**（2026-12-02，实测导致 254 条 `blob_pending_verify` 永不收敛）。
//
// 背景（真实事故）：`PrefixFS` 的键语义是「相对 Prefix 的视图键」，`OpenRead` 走 `Key()`
// （所以读得到），但 `VerifyMany` / `RapidRefresh` / `Trace` / `Explain` / `TraceTree` 全部
// **裸透传** ⇒ 底层按缺 prefix 的 key 查 ⇒ 全部 not found ⇒ 上层读成「对象不可见」⇒
// `ErrStillInvisible` 只退避不计失败 ⇒ `attempts` 永远停在 2。同一缺陷在
// `ownerFS`（`<owner>/<bucket>/<sub>/` 映射）再现。
//
// 更隐蔽的后果：`volume trace` 显示的容器链因此是错的（真实 8 层只显示 2 层），把排查引向
// 「索引与云端不一致」的错误方向 —— **诊断工具自己也被这个缺陷污染**。
//
// 判据（deny-by-default）：
//  1. 登记文件里的每个「携带 key 的能力」方法必须真实存在；
//  2. 方法体内必须出现映射表达式（`Key(` / `.key(`）**或**在例外表登记原因；
//  3. 例外表每条必须对应真实存在的方法（防陈旧登记）；
//  4. 扫描面下限（文件数 ≥2、方法数 ≥10）—— 防止正则/路径改窄后静默变绿。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// keyspaceDecorators 是「键空间映射装饰器」清单（新增同类装饰器必须登记在此）。
var keyspaceDecorators = []string{
	"pkg/sync/prefixfs.go",
	"pkg/volume/enclosure/ownerfs.go",
}

// keyCarryingCaps 是**入参/出参携带对象 key** 的可选能力方法名。
var keyCarryingCaps = []string{
	"VerifyMany",
	"RapidRefresh",
	"Trace",
	"Explain",
	"TraceTree",
	"CleanupStaleDirMeta",
	// InvalidateCachedObject 携带**视图键**（缓存条目按桶键索引）⇒ 必须映射，
	// 否则「日志显示已失效但重试仍读坏数据」（2026-12-03 真机实证）。
	"InvalidateCachedObject",
}

const keyspaceExceptionsPath = "internal/archcheck/keyspace_capability_raw.tsv"

// keyspaceException 是「故意不做映射」的登记项（物理路径等，非视图键）。
type keyspaceException struct {
	file, method, reason string
}

// loadKeyspaceExceptions 读取例外表（`file<TAB>method<TAB>reason`，"#" 起头为注释）。
func loadKeyspaceExceptions(t *testing.T, root string) map[string]keyspaceException {
	t.Helper()
	out := map[string]keyspaceException{}
	path := filepath.Join(root, keyspaceExceptionsPath)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取例外表失败（%s）：%v", keyspaceExceptionsPath, err)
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
		out[parts[0]+"\x00"+parts[1]] = keyspaceException{
			file: strings.TrimSpace(parts[0]), method: strings.TrimSpace(parts[1]),
			reason: strings.TrimSpace(parts[2]),
		}
	}
	return out
}

// ksFuncBody 返回指定方法的方法体（简化：从 "func (x *T) Name(" 到下一个顶层 "}"）。
func ksFuncBody(src, method string) (string, bool) {
	re := regexp.MustCompile(`(?m)^func \([a-zA-Z] \*\w+\) ` + regexp.QuoteMeta(method) + `\(`)
	loc := re.FindStringIndex(src)
	if loc == nil {
		return "", false
	}
	start := loc[1]
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		return src[start:], true
	}
	return src[start : start+end], true
}

// TestKeyspaceDecoratorsMapKeys 门禁 R66 主体。
func TestKeyspaceDecoratorsMapKeys(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	exceptions := loadKeyspaceExceptions(t, root)

	checked := 0
	for _, rel := range keyspaceDecorators {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("读取 %s 失败：%v", rel, err)
		}
		src := string(data)
		for _, m := range keyCarryingCaps {
			body, ok := ksFuncBody(src, m)
			if !ok {
				t.Fatalf("%s 缺方法 %s（键空间装饰器必须无条件实现该能力，否则上层断言恒 false 静默降级）", rel, m)
			}
			checked++
			key := rel + "\x00" + m
			if _, excepted := exceptions[key]; excepted {
				continue // 例外项：原因已在表里登记（表自身由下面的循环校验非陈旧）
			}
			mapped := strings.Contains(body, "Key(") || strings.Contains(body, ".key(")
			if !mapped {
				t.Errorf("门禁 R66：%s 的 %s 未做键空间映射（无 Key(/.key( 且未登记例外）\n"+
					"  后果：底层按缺 prefix 的 key 查 ⇒ 全部 not found ⇒ 上层读成「不可见」⇒ 永不收敛\n"+
					"  修法：进 key 用 Key()/.key()，出 key 用 strip()（成对）；确属物理路径（非视图键）"+
					"则登记 %s", rel, m, keyspaceExceptionsPath)
			}
		}
	}

	// 扫描面下限（防正则/路径改窄后静默变绿）。
	if checked < 2*len(keyCarryingCaps) {
		t.Fatalf("扫描面异常：只检查了 %d 个方法（预期 ≥%d）", checked, 2*len(keyCarryingCaps))
	}

	// 例外项不得陈旧（方法必须仍存在）。
	for key, ex := range exceptions {
		data, err := os.ReadFile(filepath.Join(root, ex.file))
		if err != nil {
			t.Fatalf("例外表登记的文件不存在：%s", ex.file)
		}
		if _, ok := ksFuncBody(string(data), ex.method); !ok {
			t.Fatalf("例外表陈旧：%s 里已没有方法 %s（请删除该登记）", ex.file, ex.method)
		}
		_ = key
	}
}
